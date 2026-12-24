package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/web"
)

const (
	accountsRoute       = "/plugins/" + PluginID + "/accounts"
	keysRoute           = "/plugins/" + PluginID + "/keys"
	loginRoute          = "/plugins/" + PluginID + "/accounts/login"
	loginStatusRoute    = "/plugins/" + PluginID + "/accounts/login/status"
	loginCancelRoute    = "/plugins/" + PluginID + "/accounts/login/cancel"
	refreshModelsRoute  = "/plugins/" + PluginID + "/accounts/refresh-models"
	signoutRoute        = "/plugins/" + PluginID + "/accounts/signout"
	quotaRoute          = "/plugins/" + PluginID + "/accounts/quota"
	managementPath      = "/v0/management"
	resourcePath        = "/v0/resource/plugins/" + PluginID
	maxImportKeys       = 100
	maxImportBody       = 64 << 10
	maxManagementBody   = 64 << 10
	loginStatusQueryKey = "id"
)

type managementRegistrationResponse struct {
	Routes    []pluginapi.ManagementRoute `json:"routes"`
	Resources []pluginapi.ResourceRoute   `json:"resources"`
}

func managementRegistration() managementRegistrationResponse {
	return managementRegistrationResponse{
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodGet, Path: accountsRoute, Description: "List OpenDesign accounts."},
			{Method: http.MethodPatch, Path: accountsRoute, Description: "Change the mode of one OpenDesign account."},
			{Method: http.MethodPost, Path: keysRoute, Description: "Import OpenDesign API keys."},
			{Method: http.MethodPost, Path: loginRoute, Description: "Start an OpenDesign device sign-in."},
			{Method: http.MethodGet, Path: loginStatusRoute, Description: "Poll an OpenDesign device sign-in."},
			{Method: http.MethodPost, Path: loginCancelRoute, Description: "Cancel an OpenDesign device sign-in."},
			{Method: http.MethodPost, Path: refreshModelsRoute, Description: "Refresh the model list of one OpenDesign account."},
			{Method: http.MethodPost, Path: signoutRoute, Description: "Revoke the OpenDesign control key of one account."},
			{Method: http.MethodPost, Path: quotaRoute, Description: "Read normalized quota for one OpenDesign account."},
		},
		Resources: []pluginapi.ResourceRoute{
			{Path: "/ui", Menu: PluginName, Description: PluginName + " account management."},
			{Path: "/ui.js", Description: PluginName + " account management script."},
			{Path: "/ui.css", Description: PluginName + " account management styles."},
		},
	}
}

type managementRequest struct {
	pluginapi.ManagementRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (m *Manager) handleManagement(request []byte) ([]byte, error) {
	var req managementRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "malformed management request"})
	}
	path := strings.TrimSpace(req.Path)
	method := strings.ToUpper(strings.TrimSpace(req.Method))
	switch {
	case method == http.MethodGet && path == managementPath+accountsRoute:
		return m.listAccounts()
	case method == http.MethodPatch && path == managementPath+accountsRoute:
		return m.patchAccountMode(req.Body)
	case method == http.MethodPost && path == managementPath+keysRoute:
		return m.importKeys(req.Body)
	case method == http.MethodPost && path == managementPath+loginRoute:
		return m.managementLoginStart(req.HostCallbackID, req.Body)
	case method == http.MethodGet && path == managementPath+loginStatusRoute:
		return m.managementLoginStatus(req.HostCallbackID, req.Query)
	case method == http.MethodPost && path == managementPath+loginCancelRoute:
		return m.managementLoginCancel(req.HostCallbackID, req.Body)
	case method == http.MethodPost && path == managementPath+refreshModelsRoute:
		return m.managementRefreshModels(req.HostCallbackID, req.Body)
	case method == http.MethodPost && path == managementPath+signoutRoute:
		return m.managementSignout(req.HostCallbackID, req.Body)
	case method == http.MethodPost && path == managementPath+quotaRoute:
		return m.managementQuota(req.HostCallbackID, req.Body)
	case method == http.MethodGet && path == resourcePath+"/ui":
		return resourceResponse("ui.html")
	case method == http.MethodGet && path == resourcePath+"/ui.js":
		return resourceResponse("ui.js")
	case method == http.MethodGet && path == resourcePath+"/ui.css":
		return resourceResponse("ui.css")
	default:
		return managementJSON(http.StatusNotFound, map[string]string{"error": "not found"})
	}
}

func resourceResponse(name string) ([]byte, error) {
	body, contentType, ok := web.Asset(name)
	if !ok {
		return managementRaw(http.StatusNotFound, "text/plain; charset=utf-8", []byte("not found"))
	}
	headers := http.Header{}
	headers.Set("Content-Type", contentType)
	headers.Set("Content-Security-Policy", "default-src 'self'; script-src 'self'; style-src 'self'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'")
	headers.Set("X-Content-Type-Options", "nosniff")
	headers.Set("Cache-Control", "no-store")
	headers.Set("Referrer-Policy", "no-referrer")
	return okEnvelope(pluginapi.ManagementResponse{StatusCode: http.StatusOK, Headers: headers, Body: body})
}

func managementRaw(status int, contentType string, body []byte) ([]byte, error) {
	headers := http.Header{}
	headers.Set("Content-Type", contentType)
	headers.Set("Cache-Control", "no-store")
	headers.Set("X-Content-Type-Options", "nosniff")
	return okEnvelope(pluginapi.ManagementResponse{StatusCode: status, Headers: headers, Body: body})
}

func managementJSON(status int, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return managementRaw(http.StatusInternalServerError, "text/plain; charset=utf-8", []byte("internal error"))
	}
	return managementRaw(status, "application/json; charset=utf-8", body)
}

func decodeStrictObject(body []byte, out any) error {
	if len(bytes.TrimSpace(body)) > maxManagementBody {
		return fmt.Errorf("request body too large")
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing data")
	}
	return nil
}

func findOursAccount(bridge *Bridge, authIndex string) (pluginapi.HostAuthFileEntry, []byte, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return pluginapi.HostAuthFileEntry{}, nil, pluginError("invalid_request", "auth_index is required", http.StatusBadRequest)
	}
	if bridge == nil {
		return pluginapi.HostAuthFileEntry{}, nil, pluginError("host_unavailable", "无法读取 CPA 凭据", http.StatusBadGateway)
	}
	entries, err := bridge.AuthList()
	if err != nil {
		return pluginapi.HostAuthFileEntry{}, nil, pluginError("host_unavailable", "无法读取 CPA 凭据", http.StatusBadGateway)
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.AuthIndex) != authIndex {
			continue
		}
		if !safeAuthFileName(entry.Name) {
			return pluginapi.HostAuthFileEntry{}, nil, pluginError("not_found", "OpenDesign 账号不存在", http.StatusNotFound)
		}
		got, errGet := bridge.AuthGet(authIndex)
		if errGet != nil || len(got.JSON) == 0 {
			return pluginapi.HostAuthFileEntry{}, nil, pluginError("host_unavailable", "无法读取 OpenDesign 账号", http.StatusBadGateway)
		}
		fields, errDecode := decodeRawObject(got.JSON)
		if errDecode != nil || !rawOurs(fields) {
			return pluginapi.HostAuthFileEntry{}, nil, pluginError("not_found", "OpenDesign 账号不存在", http.StatusNotFound)
		}
		return entry, append([]byte(nil), got.JSON...), nil
	}
	return pluginapi.HostAuthFileEntry{}, nil, pluginError("not_found", "OpenDesign 账号不存在", http.StatusNotFound)
}

type accountView struct {
	AuthIndex     string `json:"auth_index"`
	Name          string `json:"name"`
	ID            string `json:"id,omitempty"`
	Label         string `json:"label"`
	Mode          string `json:"mode"`
	ModeValid     bool   `json:"mode_valid"`
	Provider      string `json:"provider"`
	Disabled      bool   `json:"disabled"`
	Status        string `json:"status,omitempty"`
	SignedIn      bool   `json:"signed_in"`
	Email         string `json:"email,omitempty"`
	UserName      string `json:"user_name,omitempty"`
	WorkspaceID   string `json:"workspace_id,omitempty"`
	WorkspaceName string `json:"workspace_name,omitempty"`
	ModelCount    int    `json:"model_count"`
	ModelRevision int64  `json:"model_revision,omitempty"`
}

func (m *Manager) listAccounts() ([]byte, error) {
	if m.bridge == nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to list accounts"})
	}
	entries, err := m.bridge.AuthList()
	if err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to list accounts"})
	}
	registered := map[string]int{}
	if models, errModels := m.bridge.AuthModels(); errModels == nil {
		for _, item := range models {
			registered[strings.TrimSpace(item.AuthIndex)] = len(item.Models)
		}
	}
	accounts := make([]accountView, 0)
	for _, entry := range entries {
		if !safeAuthFileName(entry.Name) || strings.TrimSpace(entry.AuthIndex) == "" {
			continue
		}
		if !strings.HasPrefix(entry.Name, "opendesign-") &&
			entry.Provider != ProviderID && entry.Type != ProviderID && entry.Type != AuthIdentifier {
			continue
		}
		got, errGet := m.bridge.AuthGet(entry.AuthIndex)
		if errGet != nil || len(got.JSON) == 0 {
			continue
		}
		fields, errDecode := decodeRawObject(got.JSON)
		if errDecode != nil || !rawOurs(fields) {
			continue
		}
		mode, modeErr := parseModeFromRaw(fields)
		view := accountView{
			AuthIndex:     entry.AuthIndex,
			Name:          entry.Name,
			ID:            entry.ID,
			Label:         firstNonEmptyString(entry.Label, rawStringValue(fields, labelField)),
			Provider:      entry.Provider,
			Disabled:      entry.Disabled || rawBoolValue(fields, disabledField),
			Status:        entry.Status,
			SignedIn:      controlKeyFromRaw(fields) != "",
			Email:         rawStringValue(fields, emailField),
			UserName:      rawStringValue(fields, userNameField),
			WorkspaceID:   rawStringValue(fields, workspaceIDField),
			WorkspaceName: rawStringValue(fields, workspaceNameField),
			ModelRevision: rawIntField(fields, modelRevisionField),
		}
		if modeErr == nil {
			view.Mode = mode
			view.ModeValid = true
		}
		if count, ok := registered[entry.AuthIndex]; ok {
			view.ModelCount = count
		} else if models, okModels := m.catalogSnapshot(authIDForEntry(entry)); okModels {
			view.ModelCount = len(models)
		}
		accounts = append(accounts, view)
	}
	sort.Slice(accounts, func(i, j int) bool { return accounts[i].Name < accounts[j].Name })
	return managementJSON(http.StatusOK, map[string]any{"accounts": accounts})
}

func authIDForEntry(entry pluginapi.HostAuthFileEntry) string {
	if id := strings.TrimSpace(entry.ID); id != "" {
		return id
	}
	return strings.TrimSpace(entry.Name)
}

func firstNonEmptyString(values ...string) string {
	for _, value := range values {
		if trimmed := strings.TrimSpace(value); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

type patchModeRequest struct {
	AuthIndex string `json:"auth_index"`
	Mode      string `json:"mode"`
}

// Generic field patches mutate metadata without necessarily rebinding the executor.
// host.auth.save parses the file and upserts the new provider before returning.
func (m *Manager) patchAccountMode(body []byte) ([]byte, error) {
	var req patchModeRequest
	if err := decodeStrictObject(body, &req); err != nil {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid mode request"})
	}
	req.AuthIndex = strings.TrimSpace(req.AuthIndex)
	if req.AuthIndex == "" || !validMode(req.Mode) {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid mode request"})
	}
	m.importMu.Lock()
	defer m.importMu.Unlock()
	entry, raw, err := findOursAccount(m.bridge, req.AuthIndex)
	if err != nil {
		return managementError(err)
	}
	fields, err := decodeRawObject(raw)
	if err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to update account"})
	}
	if err := setRawField(fields, modeField, req.Mode); err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to update account"})
	}
	updated, err := marshalRawObject(fields)
	if err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to update account"})
	}
	if err := m.bridge.AuthSave(entry.Name, updated); err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to update account"})
	}
	return managementJSON(http.StatusOK, map[string]any{"ok": true, "mode": req.Mode})
}

type importKeysRequest struct {
	Keys  []string `json:"keys"`
	Label string   `json:"label"`
	Mode  string   `json:"mode"`
}

func (m *Manager) importKeys(body []byte) ([]byte, error) {
	var req importKeysRequest
	if err := decodeStrictObject(body, &req); err != nil {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid import request"})
	}
	mode := modeChat
	if req.Mode != "" {
		if !validMode(req.Mode) {
			return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid mode"})
		}
		mode = req.Mode
	}
	label := ""
	if strings.TrimSpace(req.Label) != "" {
		label = sanitizeLabel(req.Label)
		if label == "" {
			return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid label"})
		}
	}
	if len(req.Keys) > maxImportKeys {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "too many keys"})
	}

	m.importMu.Lock()
	defer m.importMu.Unlock()
	if m.bridge == nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to list accounts"})
	}
	entries, err := m.bridge.AuthList()
	if err != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to list accounts"})
	}
	existingKeys := map[string]bool{}
	existingNames := map[string]bool{}
	for _, entry := range entries {
		if !safeAuthFileName(entry.Name) {
			continue
		}
		existingNames[entry.Name] = true
		if !strings.HasPrefix(entry.Name, "opendesign-") && entry.Provider != ProviderID && entry.Type != ProviderID && entry.Type != AuthIdentifier {
			continue
		}
		if strings.TrimSpace(entry.AuthIndex) == "" {
			continue
		}
		got, errGet := m.bridge.AuthGet(entry.AuthIndex)
		if errGet != nil || len(got.JSON) == 0 {
			continue
		}
		fields, errDecode := decodeRawObject(got.JSON)
		if errDecode != nil || !rawOurs(fields) {
			continue
		}
		if key, errKey := apiKeyFromRaw(fields); errKey == nil {
			existingKeys[key] = true
		}
	}
	imported, duplicates, invalid, failed := 0, 0, 0, 0
	seen := map[string]bool{}
	for _, candidate := range req.Keys {
		key := strings.TrimSpace(candidate)
		if key == "" {
			continue
		}
		if !strings.HasPrefix(key, importedKeyPrefix) || !isSafeAPIKey(key) {
			invalid++
			continue
		}
		if seen[key] || existingKeys[key] {
			duplicates++
			continue
		}
		seen[key] = true
		name := keyFileName(key)
		if existingNames[name] {
			duplicates++
			continue
		}
		fields := map[string]json.RawMessage{}
		_ = setRawField(fields, authTypeField, AuthIdentifier)
		_ = setRawField(fields, oauthProviderField, AuthIdentifier)
		_ = setRawField(fields, modeField, mode)
		_ = setRawField(fields, apiKeyField, key)
		if label != "" {
			_ = setRawField(fields, labelField, label)
		}
		payload, errMarshal := marshalRawObject(fields)
		if errMarshal != nil {
			failed++
			continue
		}
		if errSave := m.bridge.AuthSave(name, payload); errSave != nil {
			failed++
			continue
		}
		existingNames[name] = true
		existingKeys[key] = true
		imported++
	}
	status := http.StatusOK
	if failed > 0 {
		status = http.StatusMultiStatus
	}
	return managementJSON(status, map[string]int{
		"imported":   imported,
		"duplicates": duplicates,
		"invalid":    invalid,
		"failed":     failed,
	})
}

func (m *Manager) managementLoginStart(callbackID string, body []byte) ([]byte, error) {
	mode := modeChat
	if len(bytes.TrimSpace(body)) > 0 {
		var req struct {
			Mode string `json:"mode"`
		}
		if err := decodeStrictObject(body, &req); err != nil {
			return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid login request"})
		}
		if req.Mode != "" {
			if !validMode(req.Mode) {
				return managementJSON(http.StatusBadRequest, map[string]string{"error": "invalid mode"})
			}
			mode = req.Mode
		}
	}
	view, err := m.startLogin(callbackID, mode)
	if err != nil {
		return managementError(err)
	}
	return managementJSON(http.StatusCreated, view)
}

func (m *Manager) managementLoginStatus(callbackID string, query map[string][]string) ([]byte, error) {
	id := ""
	if values := query[loginStatusQueryKey]; len(values) > 0 {
		id = strings.TrimSpace(values[0])
	}
	if id == "" {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "login id is required"})
	}
	result := m.pollLogin(callbackID, id)
	return managementJSON(http.StatusOK, result.View)
}

func (m *Manager) managementLoginCancel(callbackID string, body []byte) ([]byte, error) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeStrictObject(body, &req); err != nil || strings.TrimSpace(req.ID) == "" {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "login id is required"})
	}
	return managementJSON(http.StatusOK, m.cancelLogin(callbackID, req.ID))
}

type authIndexRequest struct {
	AuthIndex string `json:"auth_index"`
}

func (m *Manager) managementRefreshModels(callbackID string, body []byte) ([]byte, error) {
	var req authIndexRequest
	if err := decodeStrictObject(body, &req); err != nil || strings.TrimSpace(req.AuthIndex) == "" {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "auth_index is required"})
	}
	entry, raw, err := findOursAccount(m.bridge, req.AuthIndex)
	if err != nil {
		return managementError(err)
	}
	fields, errDecode := decodeRawObject(raw)
	if errDecode != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to read account"})
	}
	apiKey, errKey := apiKeyFromRaw(fields)
	if errKey != nil {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "account has no valid api key"})
	}
	state := m.catalogEntry(authIDForEntry(entry))
	state.fetchMu.Lock()
	errFetch := m.fetchCatalog(callbackID, state, apiKey)
	state.fetchMu.Unlock()
	if errFetch != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "无法刷新模型列表"})
	}
	changed, errPublish := m.publishCatalog(state, apiKey)
	if errPublish != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to save model revision"})
	}
	m.catalogMu.Lock()
	count := len(state.models)
	m.catalogMu.Unlock()
	return managementJSON(http.StatusOK, map[string]any{"ok": true, "changed": changed, "count": count})
}

func (m *Manager) managementSignout(callbackID string, body []byte) ([]byte, error) {
	var req authIndexRequest
	if err := decodeStrictObject(body, &req); err != nil || strings.TrimSpace(req.AuthIndex) == "" {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "auth_index is required"})
	}
	_, raw, err := findOursAccount(m.bridge, req.AuthIndex)
	if err != nil {
		return managementError(err)
	}
	fields, errDecode := decodeRawObject(raw)
	if errDecode != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "unable to read account"})
	}
	controlKey := controlKeyFromRaw(fields)
	if controlKey == "" {
		return managementJSON(http.StatusOK, map[string]any{"ok": true, "revoked": false, "message": "该账号未登录，无需撤销"})
	}
	cfg := m.config()
	apiURL := accountAPIURL(cfg, storedAccountAPIURL(fields))
	client := newVelaClient(m.doLoginHTTP(callbackID, loginTimeout), apiURL)
	userID := rawStringValue(fields, userIDField)
	controlKeyID := rawStringValue(fields, controlKeyIDField)
	if errLogout := client.logout(controlKey, controlKeyID, userID); errLogout != nil && !velaUnauthorized(errLogout) {
		m.log("warn", "opendesign: account sign-out revoke failed", map[string]any{"error": safeLogError(errLogout)})
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "无法确认 OpenDesign 已撤销登录，请重试"})
	}
	// Re-read after logout so a concurrent new sign-in is never cleared.
	m.importMu.Lock()
	defer m.importMu.Unlock()
	entry, current, err := findOursAccount(m.bridge, req.AuthIndex)
	if err != nil {
		return managementError(err)
	}
	if controlKeyFromStorage(current) != controlKey {
		return managementJSON(http.StatusConflict, map[string]string{"error": "账号已变更，请刷新账号列表"})
	}
	fields, err = decodeRawObject(current)
	if err != nil {
		return managementError(err)
	}
	for _, key := range []string{controlKeyField, controlKeyIDField, loggedInAtField, expiresAtField, tokenExpiriesField, workspaceIDField, workspaceNameField} {
		delete(fields, key)
	}
	updated, err := marshalRawObject(fields)
	if err != nil || m.bridge.AuthSave(entry.Name, updated) != nil {
		return managementJSON(http.StatusBadGateway, map[string]string{"error": "已撤销登录，但 CPA 未能清除本地登录信息，请重试"})
	}
	m.quotaMu.Lock()
	delete(m.quotaCache, authIDForEntry(entry))
	m.quotaMu.Unlock()
	return managementJSON(http.StatusOK, map[string]any{"ok": true, "revoked": true})
}

type quotaRouteRequest struct {
	AuthIndex string `json:"auth_index"`
	Force     bool   `json:"force"`
}

func (m *Manager) managementQuota(callbackID string, body []byte) ([]byte, error) {
	var req quotaRouteRequest
	if err := decodeStrictObject(body, &req); err != nil || strings.TrimSpace(req.AuthIndex) == "" {
		return managementJSON(http.StatusBadRequest, map[string]string{"error": "auth_index is required"})
	}
	entry, raw, err := findOursAccount(m.bridge, req.AuthIndex)
	if err != nil {
		return managementError(err)
	}
	id, errID := quotaIdentityFromRaw(entry.Name, raw, m.config())
	if errID != nil {
		return managementJSON(http.StatusNotFound, map[string]string{"error": quotaMsgUnsupported})
	}
	id.AuthID = authIDForEntry(entry)
	id.AuthIndex = entry.AuthIndex
	id.Provider = entry.Provider
	result := m.fetchQuotaResult(callbackID, id, req.Force)
	payload := map[string]any{
		"ok":             result.ErrorCode == "",
		"stale":          result.Stale,
		"workspace_id":   result.WorkspaceID,
		"workspace_name": result.WorkspaceName,
		"error_code":     result.ErrorCode,
		"error_message":  result.ErrorMessage,
	}
	if result.HasValue {
		payload["quota"] = result.Response
	}
	if !result.FetchedAt.IsZero() {
		payload["fetched_at"] = result.FetchedAt.UTC().Format(time.RFC3339)
	}
	return managementJSON(http.StatusOK, payload)
}

func managementError(err error) ([]byte, error) {
	if pe, ok := err.(*PluginError); ok {
		return managementJSON(pe.HTTPStatus, map[string]string{"error": pe.Message})
	}
	return managementJSON(http.StatusBadGateway, map[string]string{"error": "request failed"})
}
