package plugin

import (
	"crypto/rand"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/opendesign"
)

const (
	loginHTTPTimeout = 15 * time.Second
	loginMaxAge      = 15 * time.Minute
	loginMaxPollWait = 30 * time.Second
	maxLogins        = 64
)

// loginSession is one device sign-in. mu serializes polls, so an approved
// token, which OpenDesign hands out once, is processed exactly once.
type loginSession struct {
	client       opendesign.Client
	deviceID     string
	deviceSecret string
	interval     time.Duration
	expiresAt    time.Time

	mu       sync.Mutex
	nextPoll time.Time
	result   *pluginapi.AuthLoginPollResponse
}

type rpcAuthLoginStartRequest struct {
	pluginapi.AuthLoginStartRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

type rpcAuthLoginPollRequest struct {
	pluginapi.AuthLoginPollRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (m *Manager) handleLoginStart(request []byte) ([]byte, error) {
	var req rpcAuthLoginStartRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed login start request", 0))
	}
	response, err := m.startLogin(req.HostCallbackID)
	if err != nil {
		return mustEnvelope(resultError(err))
	}
	return okEnvelope(response)
}

func (m *Manager) handleLoginPoll(request []byte) ([]byte, error) {
	var req rpcAuthLoginPollRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed login poll request", 0))
	}
	return okEnvelope(m.pollLogin(req.HostCallbackID, req.State))
}

func (m *Manager) startLogin(callbackID string) (pluginapi.AuthLoginStartResponse, error) {
	accountURL := m.config().AccountAPIURL
	device, err := opendesign.NewClient(m.httpDoer(callbackID, loginHTTPTimeout), accountURL).StartDeviceAuthorization(deviceName())
	if err != nil {
		m.log("warn", "opendesign: cannot start sign-in", map[string]any{"error": safeLogError(err)})
		return pluginapi.AuthLoginStartResponse{}, pluginError("login_start_failed", "无法开始 OpenDesign 登录，请稍后重试", http.StatusBadGateway)
	}
	now := m.now()
	expiresAt := now.Add(loginMaxAge)
	if device.ExpiresAt.After(now) && device.ExpiresAt.Before(expiresAt) {
		expiresAt = device.ExpiresAt
	}
	session := &loginSession{
		// Polls carry their own callback ID, so the session keeps no transport.
		client:       opendesign.NewClient(nil, accountURL),
		deviceID:     device.DeviceID,
		deviceSecret: device.DeviceSecret,
		interval:     min(time.Duration(device.PollIntervalSeconds)*time.Second, loginMaxPollWait),
		expiresAt:    expiresAt,
	}
	state := rand.Text()
	if !m.addLogin(state, session) {
		return pluginapi.AuthLoginStartResponse{}, pluginError("login_busy", "当前登录会话过多，请稍后再试", http.StatusTooManyRequests)
	}
	return pluginapi.AuthLoginStartResponse{
		Provider:  AuthIdentifier,
		URL:       device.ActivationURL,
		State:     state,
		ExpiresAt: expiresAt.UTC(),
		Metadata:  map[string]any{"user_code": device.UserCode},
	}, nil
}

// deviceName is how this sign-in appears in the OpenDesign console.
func deviceName() string {
	host, err := os.Hostname()
	if err != nil || strings.TrimSpace(host) == "" {
		host = "unknown"
	}
	if len(host) > 128 {
		host = host[:128]
	}
	return host + " (CLIProxyAPI)"
}

func (m *Manager) addLogin(state string, session *loginSession) bool {
	m.loginMu.Lock()
	defer m.loginMu.Unlock()
	now := m.now()
	for id, existing := range m.logins {
		if !now.Before(existing.expiresAt) {
			delete(m.logins, id)
		}
	}
	if len(m.logins) >= maxLogins {
		return false
	}
	m.logins[state] = session
	return true
}

func (m *Manager) pollLogin(callbackID, state string) pluginapi.AuthLoginPollResponse {
	m.loginMu.Lock()
	session := m.logins[state]
	m.loginMu.Unlock()
	if session == nil {
		return loginFailed("登录会话不存在或已过期，请重新登录")
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	if session.result != nil {
		return *session.result
	}
	now := m.now()
	if !now.Before(session.expiresAt) {
		return loginFailed("OpenDesign 登录已过期，请重新登录")
	}
	if now.Before(session.nextPoll) {
		return loginPending()
	}
	session.nextPoll = now.Add(session.interval)
	result := m.pollDevice(session, session.client.WithTransport(m.httpDoer(callbackID, loginHTTPTimeout)))
	if result.Status != pluginapi.AuthLoginStatusPending {
		session.result = &result
	}
	return result
}

func (m *Manager) pollDevice(session *loginSession, client opendesign.Client) pluginapi.AuthLoginPollResponse {
	token, err := client.PollToken(session.deviceID, session.deviceSecret)
	if opendesign.IsPermanent(err) {
		m.log("warn", "opendesign: sign-in was refused", map[string]any{"error": safeLogError(err)})
		return loginFailed("OpenDesign 登录请求被拒绝，请重新登录")
	}
	if err != nil {
		return loginPending()
	}
	switch token.Status {
	case opendesign.StatusPending:
		return loginPending()
	case opendesign.StatusApproved:
		return m.acceptLogin(session, client, token)
	case opendesign.StatusDenied:
		return loginFailed("OpenDesign 登录被拒绝")
	case opendesign.StatusCancelled:
		return loginFailed("OpenDesign 登录已取消")
	case opendesign.StatusExpired:
		return loginFailed("OpenDesign 登录已过期，请重新登录")
	case opendesign.StatusConsumed:
		return loginFailed("OpenDesign 登录已被使用，请重新登录")
	default:
		return loginFailed("OpenDesign 登录返回未知状态")
	}
}

func loginPending() pluginapi.AuthLoginPollResponse {
	return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending}
}

func loginFailed(message string) pluginapi.AuthLoginPollResponse {
	return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: message}
}
