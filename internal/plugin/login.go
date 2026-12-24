package plugin

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	loginKeep    = 10 * time.Minute
	loginMaxWait = 15 * time.Minute
	loginTimeout = 15 * time.Second
	maxLogins    = 64
)

const (
	loginStatePending   = "pending"
	loginStateApproved  = "approved"
	loginStateFailed    = "failed"
	loginStateCancelled = "cancelled"
	loginStateExpired   = "expired"
)

type loginSession struct {
	id            string
	mode          string
	accountOrigin string
	deviceID      string
	deviceSecret  string
	userCode      string
	activationURL string
	interval      time.Duration
	expiresAt     time.Time
	nextPoll      time.Time

	pollMu sync.Mutex
	mu     sync.Mutex

	state      string
	message    string
	email      string
	userName   string
	saving     bool
	finishedAt time.Time
	authData   *pluginapi.AuthData
}

type loginView struct {
	ID              string `json:"id"`
	State           string `json:"state"`
	Message         string `json:"message,omitempty"`
	Email           string `json:"email,omitempty"`
	UserName        string `json:"user_name,omitempty"`
	ActivationURL   string `json:"activation_url,omitempty"`
	UserCode        string `json:"user_code,omitempty"`
	ExpiresAt       string `json:"expires_at,omitempty"`
	IntervalSeconds int    `json:"interval_seconds,omitempty"`
}

func (s *loginSession) view() loginView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.viewLocked()
}

func (s *loginSession) viewLocked() loginView {
	v := loginView{
		ID:       s.id,
		State:    s.state,
		Message:  s.message,
		Email:    s.email,
		UserName: s.userName,
	}
	if s.state == loginStatePending {
		v.ActivationURL = s.activationURL
		v.UserCode = s.userCode
		v.ExpiresAt = s.expiresAt.UTC().Format(time.RFC3339)
		v.IntervalSeconds = int(s.interval / time.Second)
		if v.IntervalSeconds < 1 {
			v.IntervalSeconds = 1
		}
	}
	return v
}

type loginPollResult struct {
	View loginView
	Auth *pluginapi.AuthData
}

type rpcAuthLoginStartRequest struct {
	pluginapi.AuthLoginStartRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthLoginPollRequest struct {
	pluginapi.AuthLoginPollRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func newLoginID() string {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		now := time.Now().UnixNano()
		return hex.EncodeToString([]byte{byte(now), byte(now >> 8), byte(now >> 16), byte(now >> 24), byte(now >> 32), byte(now >> 40), byte(now >> 48), byte(now >> 56)})
	}
	return hex.EncodeToString(raw[:])
}

func loginHostName() string {
	host, err := os.Hostname()
	host = strings.TrimSpace(host)
	if err != nil || host == "" {
		host = "unknown"
	}
	if len(host) > 128 {
		host = host[:128]
	}
	return host + " (CLIProxyAPI)"
}

func (m *Manager) doLoginHTTP(callbackID string, timeout time.Duration) velaDoer {
	return func(method, targetURL string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error) {
		return m.doHTTP(callbackID, method, targetURL, headers, body, timeout)
	}
}

func (m *Manager) startLogin(callbackID, mode string) (loginView, error) {
	if !validMode(mode) {
		return loginView{}, pluginError("invalid_request", "invalid OpenDesign account mode", http.StatusBadRequest)
	}
	cfg := m.config()
	client := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), cfg.AccountAPIURL)
	device, err := client.startDeviceAuthorization(loginHostName())
	if err != nil {
		m.log("warn", "opendesign: device authorization start failed", map[string]any{"error": safeLogError(err)})
		return loginView{}, pluginError("login_start_failed", "无法开始 OpenDesign 登录，请稍后重试", http.StatusBadGateway)
	}
	now := m.now()
	expires := device.ExpiresAt
	if expires.IsZero() || !expires.After(now) || expires.After(now.Add(loginMaxWait)) {
		expires = now.Add(loginMaxWait)
	}
	interval := time.Duration(device.PollIntervalSeconds) * time.Second
	if interval <= 0 {
		interval = time.Second
	}
	if interval > 30*time.Second {
		interval = 30 * time.Second
	}
	session := &loginSession{
		id:            newLoginID(),
		mode:          mode,
		accountOrigin: cfg.AccountAPIURL,
		deviceID:      device.DeviceID,
		deviceSecret:  device.DeviceSecret,
		userCode:      device.UserCode,
		activationURL: device.ActivationURL,
		interval:      interval,
		expiresAt:     expires,
		nextPoll:      now,
		state:         loginStatePending,
	}

	m.loginMu.Lock()
	if m.logins == nil {
		m.logins = map[string]*loginSession{}
	}
	m.pruneLoginsLocked(now)
	if len(m.logins) >= maxLogins {
		m.loginMu.Unlock()
		return loginView{}, pluginError("login_busy", "当前登录会话过多，请稍后再试", http.StatusTooManyRequests)
	}
	m.logins[session.id] = session
	m.loginMu.Unlock()
	return session.view(), nil
}

func (m *Manager) pruneLoginsLocked(now time.Time) {
	for id, existing := range m.logins {
		existing.mu.Lock()
		finished := existing.state != loginStatePending && now.Sub(existing.finishedAt) > loginKeep
		abandoned := existing.state == loginStatePending && !existing.saving && !now.Before(existing.expiresAt)
		if abandoned {
			existing.state = loginStateExpired
		}
		existing.mu.Unlock()
		if finished || abandoned {
			delete(m.logins, id)
		}
	}
}

func (m *Manager) lookupLogin(id string) (*loginSession, bool) {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	session, ok := m.logins[strings.TrimSpace(id)]
	return session, ok
}

func (m *Manager) pollLogin(callbackID, id string) loginPollResult {
	session, ok := m.lookupLogin(id)
	if !ok {
		return loginPollResult{View: loginView{ID: strings.TrimSpace(id), State: loginStateFailed, Message: "登录会话不存在或已过期，请重新发起登录"}}
	}
	session.pollMu.Lock()
	defer session.pollMu.Unlock()

	now := m.now()
	session.mu.Lock()
	if session.state != loginStatePending {
		view := session.viewLocked()
		auth := session.authData
		session.mu.Unlock()
		return loginPollResult{View: view, Auth: auth}
	}
	if !now.Before(session.expiresAt) {
		session.state = loginStateExpired
		session.message = "OpenDesign 登录已过期"
		session.finishedAt = now
		view := session.viewLocked()
		session.mu.Unlock()
		return loginPollResult{View: view}
	}
	if now.Before(session.nextPoll) {
		view := session.viewLocked()
		session.mu.Unlock()
		return loginPollResult{View: view}
	}
	session.nextPoll = now.Add(session.interval)
	deviceID, deviceSecret := session.deviceID, session.deviceSecret
	session.mu.Unlock()

	cfg := m.config()
	if cfg.AccountAPIURL != session.accountOrigin {
		return m.finishLogin(session, loginStateFailed, "登录地址已变更，请重新登录")
	}
	client := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), session.accountOrigin)
	token, expiries, err := client.pollToken(deviceID, deviceSecret)
	if err != nil {
		if status, okStatus := velaStatusOf(err); okStatus && status >= 400 && status < 500 && status != http.StatusTooManyRequests {
			session.mu.Lock()
			if session.state == loginStatePending {
				session.state = loginStateFailed
				session.message = "OpenDesign 登录请求被拒绝，请重新发起登录"
				session.finishedAt = m.now()
			}
			view := session.viewLocked()
			session.mu.Unlock()
			return loginPollResult{View: view}
		}
		// Network hiccup or 5xx: keep waiting until the session expires.
		return loginPollResult{View: session.view()}
	}

	switch token.Status {
	case velaStatusPending:
		return loginPollResult{View: session.view()}
	case velaStatusDenied:
		return m.finishLogin(session, loginStateFailed, "OpenDesign 登录被拒绝")
	case velaStatusCancelled:
		return m.finishLogin(session, loginStateCancelled, "OpenDesign 登录已取消")
	case velaStatusExpired:
		return m.finishLogin(session, loginStateExpired, "OpenDesign 登录已过期")
	case velaStatusConsumed:
		return m.finishLogin(session, loginStateFailed, "OpenDesign 登录已被使用，请重新发起")
	case velaStatusApproved:
		session.mu.Lock()
		if session.state != loginStatePending {
			view := session.viewLocked()
			session.mu.Unlock()
			m.revokeLoginToken(callbackID, cfg, token)
			return loginPollResult{View: view}
		}
		session.saving = true
		session.mu.Unlock()
		auth, errSave := m.saveApprovedLogin(callbackID, cfg, session, client, token, expiries)
		session.mu.Lock()
		session.saving = false
		if errSave != nil {
			session.state = loginStateFailed
			session.message = errSave.Error()
			session.finishedAt = m.now()
			view := session.viewLocked()
			session.mu.Unlock()
			return loginPollResult{View: view}
		}
		session.state = loginStateApproved
		session.message = ""
		if token.User != nil {
			session.email = strings.TrimSpace(token.User.Email)
			session.userName = strings.TrimSpace(token.User.Name)
		}
		session.authData = &auth
		session.finishedAt = m.now()
		view := session.viewLocked()
		session.mu.Unlock()
		return loginPollResult{View: view, Auth: &auth}
	default:
		return m.finishLogin(session, loginStateFailed, "OpenDesign 登录返回未知状态")
	}
}

func (m *Manager) finishLogin(session *loginSession, state, message string) loginPollResult {
	session.mu.Lock()
	if session.state == loginStatePending {
		session.state = state
		session.message = message
		session.finishedAt = m.now()
	}
	view := session.viewLocked()
	session.mu.Unlock()
	return loginPollResult{View: view}
}

func (m *Manager) cancelLogin(callbackID, id string) loginView {
	session, ok := m.lookupLogin(id)
	if !ok {
		return loginView{ID: strings.TrimSpace(id), State: loginStateFailed, Message: "登录会话不存在或已过期"}
	}
	session.mu.Lock()
	if session.state != loginStatePending || session.saving {
		view := session.viewLocked()
		session.mu.Unlock()
		return view
	}
	session.state = loginStateCancelled
	session.message = "OpenDesign 登录已取消"
	session.finishedAt = m.now()
	deviceID, deviceSecret := session.deviceID, session.deviceSecret
	view := session.viewLocked()
	session.mu.Unlock()
	client := newVelaClient(m.doLoginHTTP(callbackID, 5*time.Second), session.accountOrigin)
	_ = client.cancelDeviceAuthorization(deviceID, deviceSecret)
	return view
}

func (m *Manager) revokeLoginToken(callbackID string, cfg Config, token velaToken) {
	controlKey := strings.TrimSpace(token.ControlKey)
	if !isSafeAPIKey(controlKey) || token.User == nil || strings.TrimSpace(token.User.ID) == "" {
		return
	}
	apiURL := accountAPIURL(cfg, sanitizeAccountURL(cfg, token.APIURL))
	client := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), apiURL)
	if err := client.logout(controlKey, token.ControlKeyID, token.User.ID); err != nil && !velaAuthRejected(err) {
		m.log("warn", "opendesign: cannot revoke issued account keys", map[string]any{"error": safeLogError(err)})
	}
}

func sanitizeAccountURL(cfg Config, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	normalized, err := validateOriginURL(raw, "url")
	if err != nil {
		return ""
	}
	parsed, err := urlParse(normalized)
	if err != nil {
		return ""
	}
	host := strings.ToLower(parsed.Hostname())
	if parsed.Scheme == "https" && (host == "open-design.ai" || strings.HasSuffix(host, ".open-design.ai")) {
		return normalized
	}
	origin := originString(parsed)
	if origin == "" {
		return ""
	}
	for _, configured := range []string{cfg.AccountAPIURL, cfg.BaseURL} {
		if configured == "" {
			continue
		}
		if parsedConfigured, err := urlParse(configured); err == nil && originString(parsedConfigured) == origin {
			return normalized
		}
	}
	return ""
}

// saveApprovedLogin stores the account before confirming the device
// authorization, preserving user fields on re-login. A failed save revokes the
// issued keys. The completion receipt is sent only after the file is stored.
func (m *Manager) saveApprovedLogin(callbackID string, cfg Config, session *loginSession, pollClient velaClient, token velaToken, expiries map[string]string) (pluginapi.AuthData, error) {
	if strings.TrimSpace(token.Status) != velaStatusApproved ||
		!isSafeAPIKey(strings.TrimSpace(token.ControlKey)) ||
		!isSafeAPIKey(strings.TrimSpace(token.RuntimeKey)) ||
		token.User == nil || strings.TrimSpace(token.User.ID) == "" {
		return pluginapi.AuthData{}, errors.New("OpenDesign 登录返回的凭据无效")
	}
	accountAPI := accountAPIURL(cfg, sanitizeAccountURL(cfg, token.APIURL))
	client := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), accountAPI)
	revoke := func() {
		if err := client.logout(token.ControlKey, token.ControlKeyID, token.User.ID); err != nil && !velaAuthRejected(err) {
			m.log("warn", "opendesign: cannot revoke unsaved account keys", map[string]any{"error": safeLogError(err)})
		}
	}

	// Finish network discovery before reading settings: a slow workspace lookup
	// must not cause a stale file to overwrite a concurrent edit.
	items, _ := client.workspaces(token.ControlKey)
	fileName := stableUserFileName(token.User.ID)
	m.importMu.Lock()
	unlock := sync.OnceFunc(m.importMu.Unlock)
	defer unlock()
	fields := map[string]json.RawMessage{}
	existingRaw, _, found, errRead := m.authRecord(fileName)
	if errRead == nil && found {
		fields, errRead = decodeRawObject(existingRaw)
	}
	if errRead != nil {
		revoke()
		return pluginapi.AuthData{}, errors.New("无法读取 CPA 凭据，请重试")
	}
	previousKey, previousKeyID := controlKeyFromRaw(fields), rawStringValue(fields, controlKeyIDField)
	previousAPI := accountAPIURL(cfg, storedAccountAPIURL(fields))
	existingMode := session.mode
	if found {
		if savedMode, err := parseModeFromRaw(fields); err == nil {
			existingMode = savedMode
		}
	}
	workspace, _ := pickWorkspace(items, storedWorkspaceID(fields))

	if err := setRawField(fields, authTypeField, AuthIdentifier); err != nil {
		revoke()
		return pluginapi.AuthData{}, errors.New("无法保存 OpenDesign 账号")
	}
	_ = setRawField(fields, oauthProviderField, AuthIdentifier)
	_ = setRawField(fields, modeField, existingMode)
	_ = setRawField(fields, apiKeyField, token.RuntimeKey)
	_ = setRawField(fields, controlKeyField, token.ControlKey)
	deleteRawField(fields, controlKeyIDField)
	if id := strings.TrimSpace(token.ControlKeyID); id != "" && isSafeAPIKey(id) {
		_ = setRawField(fields, controlKeyIDField, id)
	}
	_ = setRawField(fields, userIDField, token.User.ID)
	if email := strings.TrimSpace(token.User.Email); email != "" {
		_ = setRawField(fields, emailField, email)
	}
	if name := strings.TrimSpace(token.User.Name); name != "" {
		_ = setRawField(fields, userNameField, name)
	}
	if apiURL := sanitizeAccountURL(cfg, token.APIURL); apiURL != "" {
		_ = setRawField(fields, apiURLField, apiURL)
	} else {
		deleteRawField(fields, apiURLField)
	}
	if linkURL := sanitizeAccountURL(cfg, token.LinkURL); linkURL != "" {
		_ = setRawField(fields, linkURLField, linkURL)
	} else {
		deleteRawField(fields, linkURLField)
	}
	if workspace.WorkspaceID != "" {
		_ = setRawField(fields, workspaceIDField, workspace.WorkspaceID)
		_ = setRawField(fields, workspaceNameField, workspace.WorkspaceName)
	}
	_ = setRawField(fields, loggedInAtField, m.now().UTC().Format(time.RFC3339))
	deleteRawField(fields, expiresAtField)
	if len(expiries) > 0 {
		_ = setRawField(fields, tokenExpiriesField, expiries)
		if value := expiries["expiresAt"]; value != "" {
			_ = setRawField(fields, expiresAtField, value)
		} else if value := expiries["expires_at"]; value != "" {
			_ = setRawField(fields, expiresAtField, value)
		}
	} else {
		deleteRawField(fields, tokenExpiriesField)
	}

	updated, err := marshalRawObject(fields)
	if err != nil {
		revoke()
		return pluginapi.AuthData{}, errors.New("无法保存 OpenDesign 账号")
	}
	// Saving re-registers the account at once: make that fetch its models anew.
	m.catalogMu.Lock()
	delete(m.catalogs, fileName)
	m.catalogMu.Unlock()
	if err := m.bridge.AuthSave(fileName, updated); err != nil {
		revoke()
		m.log("warn", "opendesign: cannot save signed-in account", map[string]any{"error": safeLogError(err)})
		return pluginapi.AuthData{}, errors.New("无法保存 OpenDesign 账号")
	}
	m.quotaMu.Lock()
	delete(m.quotaCache, fileName)
	m.quotaMu.Unlock()

	unlock()

	if err := client.completeDeviceAuthorization(session.deviceID, session.deviceSecret); err != nil {
		// The account is already stored and usable; a failed completion receipt
		// does not invalidate the issued keys, so keep the account and warn.
		m.log("warn", "opendesign: device completion receipt failed", map[string]any{"error": safeLogError(err)})
	}
	if previousKey != "" && previousKey != token.ControlKey {
		old := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), previousAPI)
		if err := old.logout(previousKey, previousKeyID, token.User.ID); err != nil && !velaAuthRejected(err) {
			m.log("warn", "opendesign: cannot revoke the replaced sign-in", map[string]any{"error": safeLogError(err)})
		}
	}
	auth, err := buildAuthData(fileName, updated, cfg)
	if err != nil {
		return pluginapi.AuthData{}, errors.New("无法保存 OpenDesign 账号")
	}
	m.log("info", "opendesign: account signed in", map[string]any{"signed_in": true})
	return auth, nil
}

func (m *Manager) handleLoginStart(request []byte) ([]byte, error) {
	var req rpcAuthLoginStartRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed login start request", 0))
	}
	if provider := strings.TrimSpace(req.Provider); provider != "" && provider != AuthIdentifier {
		return mustEnvelope(errorResult("unsupported_provider", "login is only available for opendesign", http.StatusBadRequest))
	}
	mode := modeChat
	if req.Metadata != nil {
		if raw, ok := req.Metadata[modeField]; ok && raw != nil {
			if text, okText := raw.(string); okText && text != "" {
				if !validMode(text) {
					return mustEnvelope(errorResult("invalid_request", "invalid OpenDesign account mode", http.StatusBadRequest))
				}
				mode = text
			}
		}
	}
	view, err := m.startLogin(req.HostCallbackID, mode)
	if err != nil {
		return mustEnvelope(resultError(err))
	}
	return okEnvelope(pluginapi.AuthLoginStartResponse{
		Provider:  AuthIdentifier,
		URL:       view.ActivationURL,
		State:     view.ID,
		ExpiresAt: parseLoginExpiry(view.ExpiresAt),
		Metadata:  map[string]any{"user_code": view.UserCode, "activation_url": view.ActivationURL},
	})
}

func parseLoginExpiry(raw string) time.Time {
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func (m *Manager) handleLoginPoll(request []byte) ([]byte, error) {
	var req rpcAuthLoginPollRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed login poll request", 0))
	}
	if provider := strings.TrimSpace(req.Provider); provider != "" && provider != AuthIdentifier {
		return mustEnvelope(errorResult("unsupported_provider", "login is only available for opendesign", http.StatusBadRequest))
	}
	result := m.pollLogin(req.HostCallbackID, req.State)
	switch result.View.State {
	case loginStatePending:
		return okEnvelope(pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending})
	case loginStateApproved:
		if result.Auth == nil {
			return okEnvelope(pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "OpenDesign 登录未返回账号数据"})
		}
		return okEnvelope(pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusSuccess, Auth: *result.Auth})
	default:
		return okEnvelope(pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: result.View.Message})
	}
}
