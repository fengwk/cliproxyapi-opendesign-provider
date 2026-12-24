package plugin

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type mgmtResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

func callManagement(t *testing.T, m *Manager, method, path string, query map[string][]string, body any) mgmtResponse {
	t.Helper()
	var rawBody []byte
	switch value := body.(type) {
	case nil:
	case []byte:
		rawBody = value
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("marshal management body: %v", err)
		}
		rawBody = encoded
	}
	var values url.Values
	if query != nil {
		values = url.Values{}
		for key, items := range query {
			for _, item := range items {
				values.Add(key, item)
			}
		}
	}
	encoded, err := json.Marshal(managementRequest{
		ManagementRequest: pluginapi.ManagementRequest{
			Method: method,
			Path:   path,
			Query:  values,
			Body:   rawBody,
		},
		HostCallbackID: "cb",
	})
	if err != nil {
		t.Fatalf("marshal management request: %v", err)
	}
	resp, err := m.handleManagement(encoded)
	if err != nil {
		t.Fatalf("handleManagement: %v", err)
	}
	ok, result, code := decodeTestEnvelope(t, resp)
	if !ok {
		return mgmtResponse{StatusCode: http.StatusInternalServerError, Body: []byte(code)}
	}
	var out pluginapi.ManagementResponse
	if err := json.Unmarshal(result, &out); err != nil {
		t.Fatalf("decode management response: %v (raw=%s)", err, result)
	}
	return mgmtResponse{StatusCode: out.StatusCode, Headers: out.Headers, Body: out.Body}
}

func assertNoSecretText(t *testing.T, body []byte, secrets ...string) {
	t.Helper()
	text := string(body)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked in management response: %s", secret, text)
		}
	}
	for _, key := range []string{`"api_key"`, `"control_key"`, `"access_token"`, `"refresh_token"`} {
		if strings.Contains(text, key) {
			t.Fatalf("secret field %s present in management response: %s", key, text)
		}
	}
}

func TestManagementRegistrationAndResources(t *testing.T) {
	reg := managementRegistration()
	if len(reg.Routes) != 9 || len(reg.Resources) != 3 {
		t.Fatalf("registration = %d routes, %d resources", len(reg.Routes), len(reg.Resources))
	}
	seen := map[string]bool{}
	for _, route := range reg.Routes {
		if !strings.HasPrefix(route.Path, "/plugins/"+PluginID+"/") {
			t.Errorf("route outside plugin prefix: %+v", route)
		}
		seen[route.Method+" "+route.Path] = true
	}
	for _, want := range []string{
		"GET /plugins/" + PluginID + "/accounts",
		"PATCH /plugins/" + PluginID + "/accounts",
		"POST /plugins/" + PluginID + "/keys",
		"POST /plugins/" + PluginID + "/accounts/login",
		"GET /plugins/" + PluginID + "/accounts/login/status",
		"POST /plugins/" + PluginID + "/accounts/login/cancel",
		"POST /plugins/" + PluginID + "/accounts/refresh-models",
		"POST /plugins/" + PluginID + "/accounts/signout",
		"POST /plugins/" + PluginID + "/accounts/quota",
	} {
		if !seen[want] {
			t.Errorf("missing management route %q", want)
		}
	}
	for _, resource := range reg.Resources {
		if resource.Path == "/ui" && resource.Menu != PluginName {
			t.Errorf("menu label = %q, want %q", resource.Menu, PluginName)
		}
	}

	m := newTestManager(newFakeHost())
	for _, asset := range []struct {
		path        string
		contentType string
	}{
		{"/ui", "text/html"},
		{"/ui.js", "javascript"},
		{"/ui.css", "text/css"},
	} {
		resp := callManagement(t, m, http.MethodGet, resourcePath+asset.path, nil, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s status = %d", asset.path, resp.StatusCode)
		}
		if ct := resp.Headers.Get("Content-Type"); !strings.Contains(ct, asset.contentType) {
			t.Errorf("%s content type = %q, want %q", asset.path, ct, asset.contentType)
		}
		csp := resp.Headers.Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'self'", "base-uri 'none'", "form-action 'none'"} {
			if !strings.Contains(csp, directive) {
				t.Errorf("%s CSP missing %q: %s", asset.path, directive, csp)
			}
		}
		if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Errorf("%s CSP allows unsafe script/style: %s", asset.path, csp)
		}
		if resp.Headers.Get("X-Content-Type-Options") != "nosniff" || resp.Headers.Get("Cache-Control") != "no-store" {
			t.Errorf("%s headers = %+v", asset.path, resp.Headers)
		}
		if len(resp.Body) == 0 {
			t.Errorf("%s body is empty", asset.path)
		}
	}
	missing := callManagement(t, m, http.MethodGet, resourcePath+"/missing", nil, nil)
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("missing resource status = %d", missing.StatusCode)
	}
	unknown := callManagement(t, m, http.MethodGet, managementPath+"/plugins/"+PluginID+"/nope", nil, nil)
	if unknown.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown route status = %d", unknown.StatusCode)
	}
}

func TestManagementAccountsListModeChangeAndNoSecrets(t *testing.T) {
	host := newFakeHost()
	oursRaw, _ := json.Marshal(map[string]any{
		"type": AuthIdentifier, "oauth_provider": AuthIdentifier, "mode": modeChat,
		"api_key": "sk-amr-secret-1", "control_key": "ck-secret-1", "control_key_id": "ckid-1",
		"label": "Work", "email": "u@example.com", "user_name": "User One",
		"workspace_id": "ws-1", "workspace_name": "WS One", "model_revision": 2,
	})
	keyRaw, _ := json.Marshal(map[string]any{
		"type": "claude", "oauth_provider": AuthIdentifier, "mode": modeResponses,
		"api_key": "sk-amr-secret-2", "label": "Batch",
	})
	foreignRaw := []byte(`{"type":"codex","access_token":"real-codex-token","refresh_token":"real-refresh"}`)
	host.setFiles([]pluginapi.HostAuthFileEntry{
		{AuthIndex: "idx-1", ID: "opendesign-user.json", Name: "opendesign-user.json", Provider: ProviderID, Type: ProviderID, Status: "active"},
		{AuthIndex: "idx-2", ID: "opendesign-key-abc.json", Name: "opendesign-key-abc.json", Provider: "claude", Type: "claude"},
		{AuthIndex: "idx-3", ID: "codex-real.json", Name: "codex-real.json", Provider: "codex", Type: "codex"},
	}, map[string][]byte{"idx-1": oursRaw, "idx-2": keyRaw, "idx-3": foreignRaw})
	host.models = []pluginapi.HostAuthModels{
		{ID: "opendesign-user.json", AuthIndex: "idx-1", Provider: ProviderID, Models: []string{"m1", "m2"}},
		{ID: "opendesign-key-abc.json", AuthIndex: "idx-2", Provider: "claude", Models: []string{"m1"}},
	}
	m := newTestManager(host)

	resp := callManagement(t, m, http.MethodGet, managementPath+accountsRoute, nil, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("list status = %d body=%s", resp.StatusCode, resp.Body)
	}
	assertNoSecretText(t, resp.Body, "sk-amr-secret-1", "ck-secret-1", "sk-amr-secret-2", "real-codex-token", "real-refresh")
	var payload struct {
		Accounts []accountView `json:"accounts"`
	}
	if err := json.Unmarshal(resp.Body, &payload); err != nil {
		t.Fatalf("decode accounts: %v", err)
	}
	if len(payload.Accounts) != 2 {
		t.Fatalf("accounts = %d (%s), want 2", len(payload.Accounts), resp.Body)
	}
	first, second := payload.Accounts[0], payload.Accounts[1]
	if first.Name != "opendesign-key-abc.json" || first.Mode != modeResponses || first.Provider != "claude" ||
		first.SignedIn || first.ModelCount != 1 || first.Label != "Batch" {
		t.Fatalf("first account = %+v", first)
	}
	if second.Name != "opendesign-user.json" || second.Mode != modeChat || !second.SignedIn || !second.ModeValid ||
		second.Email != "u@example.com" || second.WorkspaceName != "WS One" || second.ModelCount != 2 ||
		second.ModelRevision != 2 || second.Label != "Work" || second.Status != "active" {
		t.Fatalf("second account = %+v", second)
	}
	// Mode change persists and preserves secrets and metadata.
	patch := callManagement(t, m, http.MethodPatch, managementPath+accountsRoute, nil, map[string]string{
		"auth_index": "idx-1", "mode": modeMessages,
	})
	if patch.StatusCode != http.StatusOK {
		t.Fatalf("patch status = %d body=%s", patch.StatusCode, patch.Body)
	}
	assertNoSecretText(t, patch.Body, "sk-amr-secret-1", "ck-secret-1")
	saves := host.saveLog()
	if len(saves) != 1 || saves[0].Name != "opendesign-user.json" {
		t.Fatalf("patch saves = %+v", saves)
	}
	var saved map[string]any
	_ = json.Unmarshal(saves[0].JSON, &saved)
	if saved["mode"] != modeMessages || saved["api_key"] != "sk-amr-secret-1" || saved["control_key"] != "ck-secret-1" ||
		saved["label"] != "Work" || saved["email"] != "u@example.com" || saved["workspace_id"] != "ws-1" {
		t.Fatalf("patched file = %+v", saved)
	}

	// Invalid requests and foreign credentials.
	for name, body := range map[string]any{
		"bad mode":      map[string]string{"auth_index": "idx-1", "mode": "bogus"},
		"missing index": map[string]string{"mode": modeChat},
		"unknown field": map[string]string{"auth_index": "idx-1", "mode": modeChat, "extra": "x"},
	} {
		resp := callManagement(t, m, http.MethodPatch, managementPath+accountsRoute, nil, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", name, resp.StatusCode)
		}
	}
	foreign := callManagement(t, m, http.MethodPatch, managementPath+accountsRoute, nil, map[string]string{
		"auth_index": "idx-3", "mode": modeChat,
	})
	if foreign.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign patch status = %d body=%s", foreign.StatusCode, foreign.Body)
	}
	if len(host.saveLog()) != 1 {
		t.Fatalf("invalid requests saved files: %d", len(host.saveLog()))
	}
}

func TestManagementImportKeysBatchDuplicatesAndMode(t *testing.T) {
	host := newFakeHost()
	existingRaw := []byte(`{"type":"opendesign","oauth_provider":"opendesign","mode":"chat","api_key":"sk-amr-existing"}`)
	host.setFiles([]pluginapi.HostAuthFileEntry{
		{AuthIndex: "idx-0", ID: "opendesign-key-existing.json", Name: "opendesign-key-existing.json", Provider: ProviderID, Type: ProviderID},
	}, map[string][]byte{"idx-0": existingRaw})
	m := newTestManager(host)

	resp := callManagement(t, m, http.MethodPost, managementPath+keysRoute, nil, importKeysRequest{
		Keys:  []string{"sk-amr-existing", "sk-amr-new1", "sk-amr-new2", "sk-amr-new1", "bad-key", " "},
		Label: "Batch",
		Mode:  modeMessages,
	})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("import status = %d body=%s", resp.StatusCode, resp.Body)
	}
	assertNoSecretText(t, resp.Body, "sk-amr-existing", "sk-amr-new1", "sk-amr-new2")
	var counts map[string]int
	if err := json.Unmarshal(resp.Body, &counts); err != nil {
		t.Fatalf("decode import counts: %v", err)
	}
	if counts["imported"] != 2 || counts["duplicates"] != 2 || counts["invalid"] != 1 || counts["failed"] != 0 {
		t.Fatalf("import counts = %+v", counts)
	}
	saves := host.saveLog()
	if len(saves) != 2 {
		t.Fatalf("import saves = %d", len(saves))
	}
	for _, save := range saves {
		if !strings.HasPrefix(save.Name, "opendesign-key-") {
			t.Errorf("imported file name = %q", save.Name)
		}
		var fields map[string]any
		_ = json.Unmarshal(save.JSON, &fields)
		if fields["type"] != AuthIdentifier || fields["oauth_provider"] != AuthIdentifier ||
			fields["mode"] != modeMessages || fields["label"] != "Batch" {
			t.Errorf("imported fields = %+v", fields)
		}
		if _, hasControl := fields["control_key"]; hasControl {
			t.Errorf("imported key has control_key: %+v", fields)
		}
		if key, _ := fields["api_key"].(string); !strings.HasPrefix(key, "sk-amr-") {
			t.Errorf("imported api key = %q", key)
		}
	}

	// Duplicate re-import is rejected without saves.
	before := len(host.saveLog())
	again := callManagement(t, m, http.MethodPost, managementPath+keysRoute, nil, importKeysRequest{
		Keys: []string{"sk-amr-new1", "sk-amr-new2"}, Mode: modeChat,
	})
	if again.StatusCode != http.StatusOK {
		t.Fatalf("re-import status = %d", again.StatusCode)
	}
	counts = map[string]int{}
	_ = json.Unmarshal(again.Body, &counts)
	if counts["imported"] != 0 || counts["duplicates"] != 2 {
		t.Fatalf("re-import counts = %+v", counts)
	}
	if len(host.saveLog()) != before {
		t.Fatal("duplicate import saved files")
	}

	// Validation failures.
	tooMany := make([]string, maxImportKeys+1)
	for i := range tooMany {
		tooMany[i] = "sk-amr-many"
	}
	for name, body := range map[string]any{
		"bad mode":    importKeysRequest{Keys: []string{"sk-amr-x"}, Mode: "bogus"},
		"too many":    importKeysRequest{Keys: tooMany},
		"bad label":   importKeysRequest{Keys: []string{"sk-amr-x"}, Label: "bad\x01label"},
		"unknown key": map[string]any{"keys": []string{"sk-amr-x"}, "unknown": true},
	} {
		resp := callManagement(t, m, http.MethodPost, managementPath+keysRoute, nil, body)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s status = %d, want 400", name, resp.StatusCode)
		}
	}
	if len(host.saveLog()) != before {
		t.Fatal("invalid import saved files")
	}
}

func TestManagementQuotaRefreshModelsAndSignout(t *testing.T) {
	quotaMock := &quotaMock{}
	loginMock := newLoginMock()
	var mu sync.Mutex
	modelBody := `{"data":[{"id":"od-model-a"}]}`
	httpFn := func(method, target string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error) {
		if strings.HasSuffix(target, "/v1/models") {
			mu.Lock()
			current := modelBody
			mu.Unlock()
			return pluginapi.HTTPResponse{StatusCode: http.StatusOK, Body: []byte(current)}, nil
		}
		if strings.Contains(target, "/api/v1/cli/logout") {
			return loginMock.handler(method, target, headers, body)
		}
		return quotaMock.handler(method, target, headers, body)
	}
	host := newFakeHost()
	host.httpFn = httpFn
	signedRaw, _ := json.Marshal(map[string]any{
		"type": AuthIdentifier, "oauth_provider": AuthIdentifier, "mode": modeChat,
		"api_key": "sk-amr-runtime-secret", "control_key": "ck-control-secret", "control_key_id": "ckid-1",
		"user_id": "user-1", "workspace_id": "ws-personal",
	})
	keyRaw := []byte(`{"type":"opendesign","oauth_provider":"opendesign","mode":"chat","api_key":"sk-amr-keyonly-secret"}`)
	foreignRaw := []byte(`{"type":"codex","access_token":"real-codex-token"}`)
	host.setFiles([]pluginapi.HostAuthFileEntry{
		{AuthIndex: "idx-1", ID: "opendesign-user.json", Name: "opendesign-user.json", Provider: ProviderID, Type: ProviderID},
		{AuthIndex: "idx-2", ID: "opendesign-key-abc.json", Name: "opendesign-key-abc.json", Provider: ProviderID, Type: ProviderID},
		{AuthIndex: "idx-3", ID: "codex-real.json", Name: "codex-real.json", Provider: "codex", Type: "codex"},
	}, map[string][]byte{"idx-1": signedRaw, "idx-2": keyRaw, "idx-3": foreignRaw})
	m := newTestManager(host)
	m.now = newTestClock().Now

	// Quota success for the signed-in account.
	quotaResp := callManagement(t, m, http.MethodPost, managementPath+quotaRoute, nil, map[string]any{"auth_index": "idx-1", "force": true})
	if quotaResp.StatusCode != http.StatusOK {
		t.Fatalf("quota status = %d body=%s", quotaResp.StatusCode, quotaResp.Body)
	}
	assertNoSecretText(t, quotaResp.Body, "sk-amr-runtime-secret", "ck-control-secret")
	var quotaPayload struct {
		OK            bool                         `json:"ok"`
		ErrorCode     string                       `json:"error_code"`
		WorkspaceID   string                       `json:"workspace_id"`
		WorkspaceName string                       `json:"workspace_name"`
		Quota         pluginapi.QuotaFetchResponse `json:"quota"`
	}
	if err := json.Unmarshal(quotaResp.Body, &quotaPayload); err != nil {
		t.Fatalf("decode quota payload: %v", err)
	}
	if !quotaPayload.OK || quotaPayload.ErrorCode != "" || quotaPayload.WorkspaceID != "ws-personal" ||
		quotaPayload.Quota.Subscription == nil || quotaPayload.Quota.Subscription.Plan != "Pro" {
		t.Fatalf("quota payload = %+v", quotaPayload)
	}

	// Key-only account reports not_signed_in without leaking the key.
	keyQuota := callManagement(t, m, http.MethodPost, managementPath+quotaRoute, nil, map[string]string{"auth_index": "idx-2"})
	if keyQuota.StatusCode != http.StatusOK {
		t.Fatalf("key quota status = %d body=%s", keyQuota.StatusCode, keyQuota.Body)
	}
	assertNoSecretText(t, keyQuota.Body, "sk-amr-keyonly-secret")
	quotaPayload = struct {
		OK            bool                         `json:"ok"`
		ErrorCode     string                       `json:"error_code"`
		WorkspaceID   string                       `json:"workspace_id"`
		WorkspaceName string                       `json:"workspace_name"`
		Quota         pluginapi.QuotaFetchResponse `json:"quota"`
	}{}
	_ = json.Unmarshal(keyQuota.Body, &quotaPayload)
	if quotaPayload.OK || quotaPayload.ErrorCode != quotaErrNotSignedIn {
		t.Fatalf("key quota payload = %+v", quotaPayload)
	}
	if foreignQuota := callManagement(t, m, http.MethodPost, managementPath+quotaRoute, nil, map[string]string{"auth_index": "idx-3"}); foreignQuota.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign quota status = %d", foreignQuota.StatusCode)
	}

	// Refresh models saves only when the list changes.
	refresh := callManagement(t, m, http.MethodPost, managementPath+refreshModelsRoute, nil, map[string]string{"auth_index": "idx-1"})
	if refresh.StatusCode != http.StatusOK {
		t.Fatalf("refresh status = %d body=%s", refresh.StatusCode, refresh.Body)
	}
	assertNoSecretText(t, refresh.Body, "sk-amr-runtime-secret", "ck-control-secret")
	var refreshPayload struct {
		OK      bool   `json:"ok"`
		Changed bool   `json:"changed"`
		Count   int    `json:"count"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(refresh.Body, &refreshPayload); err != nil {
		t.Fatalf("decode refresh: %v", err)
	}
	if !refreshPayload.OK || !refreshPayload.Changed || refreshPayload.Count != 1 {
		t.Fatalf("first refresh = %+v", refreshPayload)
	}
	savesAfterFirst := len(host.saveLog())
	if savesAfterFirst != 1 {
		t.Fatalf("first refresh saves = %d", savesAfterFirst)
	}
	// CPA re-registers the account after the save and receives the new list.
	for _, entry := range m.catalogs {
		entry.registered = entry.digest
	}
	refresh = callManagement(t, m, http.MethodPost, managementPath+refreshModelsRoute, nil, map[string]string{"auth_index": "idx-1"})
	refreshPayload = struct {
		OK      bool   `json:"ok"`
		Changed bool   `json:"changed"`
		Count   int    `json:"count"`
		Error   string `json:"error"`
	}{}
	_ = json.Unmarshal(refresh.Body, &refreshPayload)
	if !refreshPayload.OK || refreshPayload.Changed {
		t.Fatalf("second refresh = %+v", refreshPayload)
	}
	if len(host.saveLog()) != savesAfterFirst {
		t.Fatal("unchanged refresh saved auth file")
	}
	mu.Lock()
	modelBody = `{"data":[{"id":"od-model-a"},{"id":"od-model-b"}]}`
	mu.Unlock()
	refresh = callManagement(t, m, http.MethodPost, managementPath+refreshModelsRoute, nil, map[string]string{"auth_index": "idx-1"})
	refreshPayload = struct {
		OK      bool   `json:"ok"`
		Changed bool   `json:"changed"`
		Count   int    `json:"count"`
		Error   string `json:"error"`
	}{}
	_ = json.Unmarshal(refresh.Body, &refreshPayload)
	if !refreshPayload.OK || !refreshPayload.Changed || refreshPayload.Count != 2 {
		t.Fatalf("changed refresh = %+v", refreshPayload)
	}

	// Sign out revokes the control key for signed-in accounts only.
	signout := callManagement(t, m, http.MethodPost, managementPath+signoutRoute, nil, map[string]string{"auth_index": "idx-1"})
	if signout.StatusCode != http.StatusOK {
		t.Fatalf("signout status = %d body=%s", signout.StatusCode, signout.Body)
	}
	assertNoSecretText(t, signout.Body, "sk-amr-runtime-secret", "ck-control-secret")
	var signoutPayload struct {
		OK      bool   `json:"ok"`
		Revoked bool   `json:"revoked"`
		Message string `json:"message"`
	}
	_ = json.Unmarshal(signout.Body, &signoutPayload)
	if !signoutPayload.OK || !signoutPayload.Revoked {
		t.Fatalf("signout payload = %+v", signoutPayload)
	}
	if loginMock.logoutCalls != 1 || len(loginMock.logoutAuth) != 1 || loginMock.logoutAuth[0] != "Bearer ck-control-secret" {
		t.Fatalf("logout calls = %d auth=%v", loginMock.logoutCalls, loginMock.logoutAuth)
	}
	if loginMock.logoutBodies[0]["controlKeyId"] != "ckid-1" || loginMock.logoutBodies[0]["expectedAppUserId"] != "user-1" {
		t.Fatalf("logout body = %+v", loginMock.logoutBodies[0])
	}
	saved, ok := host.lastSave()
	if !ok || controlKeyFromStorage(saved.JSON) != "" || apiKeyFromStorage(saved.JSON) != "sk-amr-runtime-secret" || len(m.quotaCache) != 0 {
		t.Fatal("signout must clear control credentials and cached quota only")
	}
	keySignout := callManagement(t, m, http.MethodPost, managementPath+signoutRoute, nil, map[string]string{"auth_index": "idx-2"})
	_ = json.Unmarshal(keySignout.Body, &signoutPayload)
	if !signoutPayload.OK || signoutPayload.Revoked || loginMock.logoutCalls != 1 {
		t.Fatalf("key signout = %+v logoutCalls=%d", signoutPayload, loginMock.logoutCalls)
	}
}

func TestSignoutKeepsAccountOnFailureOrConcurrentRelogin(t *testing.T) {
	for _, status := range []int{http.StatusForbidden, http.StatusServiceUnavailable, http.StatusOK} {
		host := newFakeHost()
		entries := []pluginapi.HostAuthFileEntry{{ID: "opendesign-user.json", Name: "opendesign-user.json", AuthIndex: "idx"}}
		host.setFiles(entries, map[string][]byte{"idx": []byte(`{"type":"opendesign","control_key":"ck-before"}`)})
		host.httpFn = func(string, string, http.Header, []byte) (pluginapi.HTTPResponse, error) {
			if status == http.StatusOK {
				host.setFiles(entries, map[string][]byte{"idx": []byte(`{"type":"opendesign","control_key":"ck-new"}`)})
			}
			return pluginapi.HTTPResponse{StatusCode: status}, nil
		}
		resp := callManagement(t, newTestManager(host), http.MethodPost, managementPath+signoutRoute, nil, map[string]string{"auth_index": "idx"})
		want := http.StatusBadGateway
		if status == http.StatusOK {
			want = http.StatusConflict
		}
		if resp.StatusCode != want || len(host.saveLog()) != 0 {
			t.Fatalf("logout %d: status %d, saves %d", status, resp.StatusCode, len(host.saveLog()))
		}
	}
}
