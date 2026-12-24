//go:build integration

package integration

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func keyAuthFile(mode, apiKey, prefix string) []byte {
	fields := map[string]any{
		"type":           "opendesign",
		"oauth_provider": "opendesign",
		"mode":           mode,
		"api_key":        apiKey,
	}
	if prefix != "" {
		fields["prefix"] = prefix
	}
	raw, _ := json.Marshal(fields)
	return raw
}

func chatPayload(model string, stream bool) map[string]any {
	return map[string]any{
		"model":    model,
		"stream":   stream,
		"messages": []any{map[string]any{"role": "user", "content": "hi"}},
	}
}

func responsesPayload(model string, stream bool) map[string]any {
	return map[string]any{
		"model":  model,
		"stream": stream,
		"input":  "hi",
	}
}

func messagesPayload(model string, stream bool) map[string]any {
	return map[string]any{
		"model":      model,
		"stream":     stream,
		"max_tokens": 32,
		"messages":   []any{map[string]any{"role": "user", "content": "hi"}},
	}
}

func assertNoSecretsInBody(t *testing.T, label string, body []byte, secrets ...string) {
	t.Helper()
	text := string(body)
	for _, secret := range secrets {
		if secret != "" && strings.Contains(text, secret) {
			t.Fatalf("%s leaked secret %q: %s", label, secret, text)
		}
	}
	for _, field := range []string{`"api_key":`, `"control_key":`, `"access_token":`, `"refresh_token":`} {
		if strings.Contains(text, field) {
			t.Fatalf("%s exposes secret field %s: %s", label, field, text)
		}
	}
}

func TestModesPathsAndAllClientFormatsStreamAndNonStream(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-chat.json": keyAuthFile("chat", "sk-amr-chat-key", "chat"),
			"opendesign-resp.json": keyAuthFile("responses", "sk-amr-resp-key", "resp"),
			"opendesign-msg.json":  keyAuthFile("messages", "sk-amr-msg-key", "msg"),
		},
		modelGW:    gw,
		accountAPI: api,
	})

	h.waitFor(20*time.Second, "prefixed models for all modes", func() (bool, error) {
		ids := h.models()
		return containsString(ids, "chat/od-model-a") &&
			containsString(ids, "resp/od-model-a") &&
			containsString(ids, "msg/od-model-a"), nil
	})

	modes := []struct {
		name         string
		prefix       string
		key          string
		upstreamPath string
	}{
		{"chat", "chat/", "sk-amr-chat-key", "/v1/chat/completions"},
		{"responses", "resp/", "sk-amr-resp-key", "/v1/responses"},
		{"messages", "msg/", "sk-amr-msg-key", "/v1/messages"},
	}
	formats := []struct {
		name    string
		path    string
		payload func(model string, stream bool) map[string]any
	}{
		{"chat", "/v1/chat/completions", chatPayload},
		{"responses", "/v1/responses", responsesPayload},
		{"messages", "/v1/messages", messagesPayload},
	}

	for _, mode := range modes {
		for _, format := range formats {
			for _, stream := range []bool{false, true} {
				name := mode.name + "/" + format.name
				if stream {
					name += "/stream"
				} else {
					name += "/non-stream"
				}
				t.Run(name, func(t *testing.T) {
					gw.resetRequests()
					status, raw, headers := h.client(http.MethodPost, format.path, format.payload(mode.prefix+"od-model-a", stream))
					if status != http.StatusOK {
						t.Fatalf("client status = %d: %s", status, raw)
					}
					if !strings.Contains(string(raw), mockReplyText) {
						t.Fatalf("client response missing mock text: %s", raw)
					}
					if stream && !strings.Contains(headers.Get("Content-Type"), "text/event-stream") {
						t.Fatalf("stream content-type = %q, want text/event-stream", headers.Get("Content-Type"))
					}
					posts := gw.postRequests()
					if len(posts) != 1 {
						t.Fatalf("upstream POST requests = %d, want 1: %+v", len(posts), posts)
					}
					up := posts[0]
					if up.Path != mode.upstreamPath {
						t.Fatalf("upstream path = %q, want %q", up.Path, mode.upstreamPath)
					}
					if up.Authorization != "Bearer "+mode.key {
						t.Fatalf("upstream Authorization = %q, want Bearer %s", up.Authorization, mode.key)
					}
					if mode.name == "messages" && !strings.Contains(up.RawQuery, "beta=true") {
						t.Fatalf("messages upstream query = %q, want beta=true", up.RawQuery)
					}
				})
			}
		}
	}

	for _, key := range []string{"sk-amr-chat-key", "sk-amr-resp-key", "sk-amr-msg-key"} {
		if api.sawAuthorizationContains(key) {
			t.Fatalf("account API received model runtime key %q", key)
		}
	}
	for _, req := range gw.allRequests() {
		if strings.Contains(req.Authorization, "ck-") {
			t.Fatalf("model gateway received control key: %+v", req)
		}
	}
}

func TestAccountSurvivesUseRestartAndHostRewrite(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-key-survive.json": keyAuthFile("chat", "sk-amr-survive-key", ""),
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "model od-model-a", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})

	gw.resetRequests()
	status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("first use status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/chat/completions" || posts[0].Authorization != "Bearer sk-amr-survive-key" {
		t.Fatalf("first upstream request = %+v", posts)
	}

	// CPA rewrites the file with the runtime provider type after use.
	authPath := filepath.Join(h.authDir, "opendesign-key-survive.json")
	h.waitFor(10*time.Second, "host rewrite of the auth file", func() (bool, error) {
		raw, err := os.ReadFile(authPath)
		if err != nil {
			return false, nil
		}
		text := string(raw)
		return strings.Contains(text, `"type":"openai-compatible-opendesign"`) &&
			strings.Contains(text, `"oauth_provider":"opendesign"`), nil
	})
	info, errStat := os.Stat(authPath)
	if errStat != nil {
		t.Fatalf("stat auth file: %v", errStat)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("auth file mode = %o, want 600", info.Mode().Perm())
	}

	status, authList := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK {
		t.Fatalf("auth-files status = %d", status)
	}
	assertNoSecretsInBody(t, "auth-files", authList, "sk-amr-survive-key")
	status, accountsBody := h.mgmt(http.MethodGet, pluginRoute+"/accounts", nil)
	if status != http.StatusOK {
		t.Fatalf("accounts status = %d", status)
	}
	assertNoSecretsInBody(t, "plugin accounts", accountsBody, "sk-amr-survive-key")

	// Restart the host against the same rewritten auth dir and config.
	h.restart()
	h.waitFor(20*time.Second, "model after restart", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("post-restart use status=%d body=%s", status, raw)
	}
	posts = gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/chat/completions" || posts[0].Authorization != "Bearer sk-amr-survive-key" {
		t.Fatalf("post-restart upstream request = %+v", posts)
	}
	rewritten := readFileBytes(t, authPath)
	if !strings.Contains(string(rewritten), "sk-amr-survive-key") {
		t.Fatal("restart lost the api key from the rewritten auth file")
	}
}

func TestCoexistingNativeCodexAndClaudeAuthsStayUntouched(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	codexRaw := []byte(`{"type":"codex","email":"codex@example.com","access_token":"codex-access-secret","refresh_token":"codex-refresh-secret","expired":"2099-01-01T00:00:00Z"}`)
	claudeRaw := []byte(`{"type":"claude","email":"claude@example.com","access_token":"claude-access-secret","refresh_token":"claude-refresh-secret","account_uuid":"uuid-claude-1","expired":"2099-01-01T00:00:00Z"}`)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"codex-real.json":             codexRaw,
			"claude-real.json":            claudeRaw,
			"opendesign-key-coexist.json": keyAuthFile("chat", "sk-amr-coexist-key", ""),
		},
		modelGW:    gw,
		accountAPI: api,
	})

	var codexModels, claudeModels []string
	h.waitFor(20*time.Second, "native and plugin models registered", func() (bool, error) {
		codexModels = h.credentialModels("codex-real.json")
		claudeModels = h.credentialModels("claude-real.json")
		ids := h.models()
		return len(codexModels) > 0 && len(claudeModels) > 0 &&
			containsString(ids, "od-model-a") &&
			containsString(ids, codexModels[0]) &&
			containsString(ids, claudeModels[0]), nil
	})
	if containsString(codexModels, "od-model-a") || containsString(claudeModels, "od-model-a") {
		t.Fatalf("plugin models leaked into native credentials: codex=%v claude=%v", codexModels, claudeModels)
	}

	gw.resetRequests()
	status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("OpenDesign call status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Authorization != "Bearer sk-amr-coexist-key" {
		t.Fatalf("OpenDesign upstream request = %+v", posts)
	}
	for _, req := range gw.allRequests() {
		for _, secret := range []string{"codex-access-secret", "codex-refresh-secret", "claude-access-secret", "claude-refresh-secret"} {
			if strings.Contains(req.Authorization, secret) || strings.Contains(string(req.Body), secret) {
				t.Fatalf("mock model gateway received native credential secret %q", secret)
			}
		}
	}

	if got := readFileBytes(t, filepath.Join(h.authDir, "codex-real.json")); string(got) != string(codexRaw) {
		t.Fatalf("fake codex file was modified: %s", got)
	}
	if got := readFileBytes(t, filepath.Join(h.authDir, "claude-real.json")); string(got) != string(claudeRaw) {
		t.Fatalf("fake claude file was modified: %s", got)
	}
	for _, name := range []string{"codex-real.json", "claude-real.json"} {
		info, errStat := os.Stat(filepath.Join(h.authDir, name))
		if errStat != nil {
			t.Fatalf("stat %s: %v", name, errStat)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode = %o, want 600", name, info.Mode().Perm())
		}
	}

	status, authList := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK {
		t.Fatalf("auth-files status = %d", status)
	}
	assertNoSecretsInBody(t, "auth-files", authList, "codex-access-secret", "codex-refresh-secret", "claude-access-secret", "claude-refresh-secret", "sk-amr-coexist-key")
}

func TestModeChangeTakesEffectWithoutRestart(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-key-mode.json": keyAuthFile("chat", "sk-amr-mode-key", ""),
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "initial chat model", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	account := h.accountByName("opendesign-key-mode.json")
	if account.Mode != "chat" || account.Provider != "openai-compatible-opendesign" {
		t.Fatalf("initial account = %+v", account)
	}

	status, raw := h.mgmt(http.MethodPatch, authFilesRoute+"/fields", map[string]string{
		"name": account.Name,
		"mode": "responses",
	})
	if status != http.StatusOK {
		t.Fatalf("mode change to responses status=%d body=%s", status, raw)
	}
	account = h.waitAccount("opendesign-key-mode.json", 10*time.Second, func(a accountInfo) bool {
		return a.Mode == "responses" && a.Provider == "codex"
	})
	if !account.ModeValid {
		t.Fatalf("responses mode marked invalid: %+v", account)
	}
	// The switch must survive a restart: CPA leaves the previous runtime type in
	// the file, so the plugin has to resolve the provider from the mode.
	h.restart()
	h.waitAccount("opendesign-key-mode.json", 20*time.Second, func(a accountInfo) bool {
		return a.Mode == "responses" && a.Provider == "codex"
	})
	h.waitFor(20*time.Second, "model after restart", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})

	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("chat-format call after responses mode status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/responses" || posts[0].Authorization != "Bearer sk-amr-mode-key" {
		t.Fatalf("responses-mode upstream = %+v", posts)
	}

	status, raw = h.mgmt(http.MethodPatch, authFilesRoute+"/fields", map[string]string{
		"name": account.Name,
		"mode": "messages",
	})
	if status != http.StatusOK {
		t.Fatalf("mode change to messages status=%d body=%s", status, raw)
	}
	h.waitAccount("opendesign-key-mode.json", 10*time.Second, func(a accountInfo) bool {
		return a.Mode == "messages" && a.Provider == "claude"
	})
	// Some host versions update the model-to-provider binding asynchronously
	// after the auth file changes; wait until the new provider serves traffic.
	h.waitFor(10*time.Second, "messages provider registration", func() (bool, error) {
		gw.resetRequests()
		probeStatus, _, _ := h.client(http.MethodPost, "/v1/messages", messagesPayload("od-model-a", false))
		if probeStatus != http.StatusOK {
			return false, nil
		}
		probePosts := gw.postRequests()
		return len(probePosts) == 1 && probePosts[0].Path == "/v1/messages", nil
	})
	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/messages", messagesPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("messages-format call after messages mode status=%d body=%s", status, raw)
	}
	posts = gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/messages" || posts[0].Authorization != "Bearer sk-amr-mode-key" {
		t.Fatalf("messages-mode upstream = %+v", posts)
	}
	if !containsString(h.credentialModels("opendesign-key-mode.json"), "od-model-a") {
		t.Fatalf("model registration lost after mode changes: %v", h.credentialModels("opendesign-key-mode.json"))
	}
}

func TestModelListChangePickedUpAfterRefresh(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-key-models.json": keyAuthFile("chat", "sk-amr-models-key", "m"),
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "initial prefixed model", func() (bool, error) {
		ids := h.models()
		return containsString(ids, "m/od-model-a") && !containsString(ids, "m/od-model-b"), nil
	})
	account := h.accountByName("opendesign-key-models.json")
	beforeRevision := account.ModelRevision

	gw.setModels("od-model-b")
	status, raw := h.mgmt(http.MethodPost, pluginRoute+"/accounts/refresh-models", map[string]string{
		"auth_index": account.AuthIndex,
	})
	if status != http.StatusOK {
		t.Fatalf("refresh models status=%d body=%s", status, raw)
	}
	var refresh struct {
		OK      bool `json:"ok"`
		Changed bool `json:"changed"`
		Count   int  `json:"count"`
	}
	if err := json.Unmarshal(raw, &refresh); err != nil {
		t.Fatalf("decode refresh: %v (%s)", err, raw)
	}
	if !refresh.OK || !refresh.Changed || refresh.Count != 1 {
		t.Fatalf("refresh response = %+v", refresh)
	}

	h.waitFor(15*time.Second, "model list change registered with host", func() (bool, error) {
		ids := h.models()
		return containsString(ids, "m/od-model-b") && !containsString(ids, "m/od-model-a"), nil
	})
	h.waitAccount("opendesign-key-models.json", 10*time.Second, func(a accountInfo) bool {
		return a.ModelRevision > beforeRevision
	})

	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/chat/completions", chatPayload("m/od-model-b", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("new model call status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Authorization != "Bearer sk-amr-models-key" {
		t.Fatalf("new model upstream = %+v", posts)
	}
	status, raw, _ = h.client(http.MethodPost, "/v1/chat/completions", chatPayload("m/od-model-a", false))
	if status == http.StatusOK {
		t.Fatalf("removed model still served: %s", raw)
	}
}

func TestKeyImportBatchAndDuplicateRejection(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{modelGW: gw, accountAPI: api})

	status, raw := h.mgmt(http.MethodPost, pluginRoute+"/keys", map[string]any{
		"keys":  []string{"sk-amr-import-1", "sk-amr-import-2", "sk-amr-import-1", "bad-key"},
		"label": "Batch",
		"mode":  "messages",
	})
	if status != http.StatusOK {
		t.Fatalf("import status=%d body=%s", status, raw)
	}
	assertNoSecretsInBody(t, "import response", raw, "sk-amr-import-1", "sk-amr-import-2")
	var counts map[string]int
	if err := json.Unmarshal(raw, &counts); err != nil {
		t.Fatalf("decode import counts: %v", err)
	}
	if counts["imported"] != 2 || counts["duplicates"] != 1 || counts["invalid"] != 1 || counts["failed"] != 0 {
		t.Fatalf("import counts = %+v", counts)
	}

	h.waitFor(15*time.Second, "two imported accounts", func() (bool, error) {
		accounts := h.accounts()
		if len(accounts) != 2 {
			return false, nil
		}
		for _, account := range accounts {
			if account.Mode != "messages" || account.Provider != "claude" || account.Label != "Batch" || account.SignedIn {
				return false, nil
			}
		}
		return true, nil
	})
	h.waitFor(15*time.Second, "imported model registered", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})

	// Re-importing the same keys must be rejected without new files.
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/keys", map[string]any{
		"keys": []string{"sk-amr-import-1", "sk-amr-import-2"},
		"mode": "chat",
	})
	if status != http.StatusOK {
		t.Fatalf("re-import status=%d body=%s", status, raw)
	}
	counts = map[string]int{}
	_ = json.Unmarshal(raw, &counts)
	if counts["imported"] != 0 || counts["duplicates"] != 2 {
		t.Fatalf("re-import counts = %+v", counts)
	}
	if len(h.accounts()) != 2 {
		t.Fatalf("duplicate import changed account count: %+v", h.accounts())
	}

	// Imported keys have no quota info.
	accounts := h.accounts()
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{
		"auth_index": accounts[0].AuthIndex,
		"force":      true,
	})
	if status != http.StatusOK {
		t.Fatalf("key-only quota status=%d body=%s", status, raw)
	}
	var quotaPayload struct {
		OK        bool   `json:"ok"`
		ErrorCode string `json:"error_code"`
	}
	_ = json.Unmarshal(raw, &quotaPayload)
	if quotaPayload.OK || quotaPayload.ErrorCode != "not_signed_in" {
		t.Fatalf("key-only quota payload = %+v", quotaPayload)
	}
	assertNoSecretsInBody(t, "key-only quota", raw, "sk-amr-import-1", "sk-amr-import-2")

	// The imported key is used for model traffic with the messages provider.
	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/messages", messagesPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("imported key model call status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/messages" {
		t.Fatalf("imported key upstream = %+v", posts)
	}
	if posts[0].Authorization != "Bearer sk-amr-import-1" && posts[0].Authorization != "Bearer sk-amr-import-2" {
		t.Fatalf("imported key upstream auth = %q", posts[0].Authorization)
	}

	// On-disk imported files contain no control key and stay 0600.
	matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-key-*.json"))
	if len(matches) != 2 {
		t.Fatalf("imported files = %v", matches)
	}
	for _, match := range matches {
		data := readFileBytes(t, match)
		if strings.Contains(string(data), "control_key") {
			t.Fatalf("imported file contains control_key: %s", data)
		}
		info, errStat := os.Stat(match)
		if errStat != nil {
			t.Fatalf("stat imported file %s: %v", match, errStat)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("imported file %s mode = %o, want 600", match, info.Mode().Perm())
		}
	}
}

func loginFileNameForUser(userID string) string {
	sum := sha256.Sum256([]byte("opendesign-user:" + userID))
	return "opendesign-" + hex.EncodeToString(sum[:16]) + ".json"
}

func startPluginLogin(t *testing.T, h *testHost, mode string) map[string]any {
	t.Helper()
	status, raw := h.mgmt(http.MethodPost, pluginRoute+"/accounts/login", map[string]string{"mode": mode})
	if status != http.StatusCreated {
		t.Fatalf("start login status=%d body=%s", status, raw)
	}
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode login start: %v (%s)", err, raw)
	}
	return view
}

func pollPluginLogin(t *testing.T, h *testHost, id string) map[string]any {
	t.Helper()
	status, raw := h.mgmt(http.MethodGet, pluginRoute+"/accounts/login/status?id="+url.QueryEscape(id), nil)
	if status != http.StatusOK {
		t.Fatalf("login status=%d body=%s", status, raw)
	}
	var view map[string]any
	if err := json.Unmarshal(raw, &view); err != nil {
		t.Fatalf("decode login status: %v (%s)", err, raw)
	}
	return view
}

func waitPluginLoginState(t *testing.T, h *testHost, id string, states ...string) map[string]any {
	t.Helper()
	var last map[string]any
	h.waitFor(20*time.Second, "login state "+strings.Join(states, "/"), func() (bool, error) {
		view := pollPluginLogin(t, h, id)
		last = view
		state, _ := view["state"].(string)
		for _, wanted := range states {
			if state == wanted {
				return true, nil
			}
		}
		return false, nil
	})
	return last
}

func TestLoginEndToEndAndReloginUpdatesSameFile(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{modelGW: gw, accountAPI: api})

	fileName := loginFileNameForUser("user-1")
	authPath := filepath.Join(h.authDir, fileName)
	api.setCompleteHook(func() bool {
		raw, err := os.ReadFile(authPath)
		return err == nil && strings.Contains(string(raw), "sk-amr-runtime-1")
	})

	start := startPluginLogin(t, h, "messages")
	id, _ := start["id"].(string)
	if id == "" || start["user_code"] != "ABCD-1234" ||
		start["activation_url"] != "https://open-design.ai/device?code=ABCD-1234" {
		t.Fatalf("login start view = %+v", start)
	}
	view := waitPluginLoginState(t, h, id, "approved")
	if view["email"] != "user@example.com" || view["user_name"] != "User One" {
		t.Fatalf("approved login view = %+v", view)
	}

	device, token, complete, cancel, logout := api.counts()
	if device != 1 || token < 2 || complete != 1 || cancel != 0 || logout != 0 {
		t.Fatalf("account API counts device=%d token=%d complete=%d cancel=%d logout=%d", device, token, complete, cancel, logout)
	}
	if !api.completeSawAuth {
		t.Fatal("device /complete was sent before the auth file was stored")
	}

	var saved map[string]any
	if err := json.Unmarshal(readFileBytes(t, authPath), &saved); err != nil {
		t.Fatalf("decode saved login file: %v", err)
	}
	if saved["api_key"] != "sk-amr-runtime-1" || saved["control_key"] != "ck-control-1" ||
		saved["control_key_id"] != "ckid-1" || saved["user_id"] != "user-1" ||
		saved["email"] != "user@example.com" || saved["user_name"] != "User One" ||
		saved["mode"] != "messages" || saved["oauth_provider"] != "opendesign" ||
		saved["workspace_id"] != "ws-personal" || saved["workspace_name"] != "Personal WS" {
		t.Fatalf("saved login fields = %+v", saved)
	}
	if saved["expires_at"] != "2027-01-01T00:00:00Z" || saved["logged_in_at"] == "" {
		t.Fatalf("saved expiry fields = %+v", saved)
	}
	if _, ok := saved["token_expiries"].(map[string]any); !ok {
		t.Fatalf("token_expiries missing: %+v", saved["token_expiries"])
	}

	// The device token request never claims registration invites.
	seenTokenBody := false
	for _, req := range api.allRequests() {
		if strings.HasSuffix(req.Path, "/token") {
			body := req.bodyMap()
			if body["claimRegistrationInvite"] != false || body["deviceSecret"] != "device-secret-1" {
				t.Fatalf("token request body = %+v", body)
			}
			seenTokenBody = true
		}
	}
	if !seenTokenBody {
		t.Fatal("no device token request recorded")
	}

	// Add user-managed fields to the physical auth file, then restart so the
	// host loads them, and change the mode before re-login. Re-login must keep
	// all of these fields plus the mode.
	h.stop()
	edited := map[string]any{}
	if err := json.Unmarshal(readFileBytes(t, authPath), &edited); err != nil {
		t.Fatalf("decode auth file for edit: %v", err)
	}
	edited["label"] = "Work"
	edited["prefix"] = "work"
	edited["note"] = "keep"
	edited["weight"] = 5
	edited["priority"] = 3
	edited["proxy_url"] = "http://127.0.0.1:3128"
	edited["disabled"] = true
	editedRaw, _ := json.Marshal(edited)
	h.writeAuthFile(fileName, editedRaw)
	h.start()
	h.waitAccount(fileName, 10*time.Second, func(a accountInfo) bool {
		return a.SignedIn && a.Label == "Work" && a.Disabled
	})
	account := h.accountByName(fileName)
	status, raw := h.mgmt(http.MethodPatch, authFilesRoute+"/fields", map[string]string{
		"name": account.Name,
		"mode": "responses",
	})
	if status != http.StatusOK {
		t.Fatalf("patch mode status=%d body=%s", status, raw)
	}
	h.waitAccount(fileName, 10*time.Second, func(a accountInfo) bool { return a.Mode == "responses" && a.Provider == "codex" })

	// Re-login with the same user and new keys; the file name stays stable and
	// existing user-managed fields plus the mode are preserved.
	api.setApproved("sk-amr-runtime-2", "ck-control-2", "ckid-2", "user-1", "user@example.com", "User One")
	api.setCompleteHook(func() bool {
		raw, err := os.ReadFile(authPath)
		return err == nil && strings.Contains(string(raw), "sk-amr-runtime-2")
	})
	start = startPluginLogin(t, h, "chat")
	reloginID, _ := start["id"].(string)
	waitPluginLoginState(t, h, reloginID, "approved")
	if !api.completeSawAuth {
		t.Fatal("re-login /complete was sent before the updated auth file was stored")
	}

	saved = map[string]any{}
	if err := json.Unmarshal(readFileBytes(t, authPath), &saved); err != nil {
		t.Fatalf("decode re-login file: %v", err)
	}
	if saved["api_key"] != "sk-amr-runtime-2" || saved["control_key"] != "ck-control-2" ||
		saved["control_key_id"] != "ckid-2" || saved["mode"] != "responses" {
		t.Fatalf("re-login did not update keys while preserving mode: %+v", saved)
	}
	if saved["label"] != "Work" || saved["note"] != "keep" || saved["weight"] != float64(5) ||
		saved["priority"] != float64(3) || saved["prefix"] != "work" ||
		saved["proxy_url"] != "http://127.0.0.1:3128" || saved["disabled"] != true {
		t.Fatalf("re-login lost preserved fields: %+v", saved)
	}
	matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json"))
	if len(matches) != 1 || filepath.Base(matches[0]) != fileName {
		t.Fatalf("re-login created a different file: %v", matches)
	}
	device, token, complete, cancel, logout = api.counts()
	if device != 2 || complete != 2 || cancel != 0 || logout != 1 || token < 3 {
		t.Fatalf("re-login counts device=%d token=%d complete=%d cancel=%d logout=%d", device, token, complete, cancel, logout)
	}
}

func TestLoginDeniedExpiredCancelled(t *testing.T) {
	cases := []struct {
		name       string
		status     string
		wantState  string
		wantInText string
	}{
		{"denied", "denied", "failed", "拒绝"},
		{"expired", "expired", "expired", "过期"},
		{"cancelled-by-service", "cancelled", "cancelled", "取消"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newAccountAPI(t)
			api.setTokenStatuses(tc.status)
			h := startTestHost(t, hostOptions{accountAPI: api})
			start := startPluginLogin(t, h, "chat")
			id, _ := start["id"].(string)
			view := waitPluginLoginState(t, h, id, tc.wantState)
			message, _ := view["message"].(string)
			if !strings.Contains(message, tc.wantInText) {
				t.Fatalf("state message = %q, want %q", message, tc.wantInText)
			}
			_, _, complete, _, logout := api.counts()
			if complete != 0 || logout != 0 {
				t.Fatalf("complete=%d logout=%d after %s", complete, logout, tc.name)
			}
			matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json"))
			if len(matches) != 0 {
				t.Fatalf("failed login wrote auth files: %v", matches)
			}
		})
	}

	t.Run("cancelled by user", func(t *testing.T) {
		api := newAccountAPI(t)
		h := startTestHost(t, hostOptions{accountAPI: api})
		start := startPluginLogin(t, h, "chat")
		id, _ := start["id"].(string)
		status, raw := h.mgmt(http.MethodPost, pluginRoute+"/accounts/login/cancel", map[string]string{"id": id})
		if status != http.StatusOK {
			t.Fatalf("cancel status=%d body=%s", status, raw)
		}
		var view map[string]any
		_ = json.Unmarshal(raw, &view)
		if view["state"] != "cancelled" {
			t.Fatalf("cancel view = %+v", view)
		}
		_, _, complete, cancel, logout := api.counts()
		if cancel != 1 || complete != 0 || logout != 0 {
			t.Fatalf("cancel counts cancel=%d complete=%d logout=%d", cancel, complete, logout)
		}
		after := pollPluginLogin(t, h, id)
		if after["state"] != "cancelled" {
			t.Fatalf("poll after cancel = %+v", after)
		}
		matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json"))
		if len(matches) != 0 {
			t.Fatalf("cancelled login wrote auth files: %v", matches)
		}
	})
}

func TestNativeCPALoginFlow(t *testing.T) {
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{accountAPI: api})
	status, raw := h.mgmt(http.MethodGet, "/v0/management/opendesign-auth-url?mode=chat", nil)
	if status != http.StatusOK {
		t.Fatalf("native auth-url status=%d body=%s", status, raw)
	}
	var start struct {
		Status string `json:"status"`
		URL    string `json:"url"`
		State  string `json:"state"`
	}
	if err := json.Unmarshal(raw, &start); err != nil {
		t.Fatalf("decode native auth-url: %v (%s)", err, raw)
	}
	if start.Status != "ok" || start.State == "" || start.URL != "https://open-design.ai/device?code=ABCD-1234" {
		t.Fatalf("native auth-url = %+v", start)
	}

	var finalStatus string
	h.waitFor(20*time.Second, "native login completion", func() (bool, error) {
		st, body := h.mgmt(http.MethodGet, "/v0/management/get-auth-status?state="+url.QueryEscape(start.State), nil)
		if st != http.StatusOK {
			return false, nil
		}
		var payload map[string]any
		_ = json.Unmarshal(body, &payload)
		finalStatus, _ = payload["status"].(string)
		return finalStatus == "ok", nil
	})
	if finalStatus != "ok" {
		t.Fatalf("native get-auth-status final = %q", finalStatus)
	}
	fileName := loginFileNameForUser("user-1")
	h.waitFor(10*time.Second, "native login auth file", func() (bool, error) {
		raw, err := os.ReadFile(filepath.Join(h.authDir, fileName))
		return err == nil && strings.Contains(string(raw), "sk-amr-runtime-1"), nil
	})
	_, _, complete, _, _ := api.counts()
	if complete != 1 {
		t.Fatalf("native login /complete calls = %d, want 1", complete)
	}
	account := h.accountByName(fileName)
	if !account.SignedIn {
		t.Fatal("native login did not persist the control key")
	}
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/signout", map[string]string{"auth_index": account.AuthIndex})
	if status != http.StatusOK || !strings.Contains(string(raw), `"revoked":true`) {
		t.Fatalf("signout status=%d body=%s", status, raw)
	}
	h.restart()
	h.waitAccount(fileName, 10*time.Second, func(a accountInfo) bool { return !a.SignedIn })
	file := readFileBytes(t, filepath.Join(h.authDir, fileName))
	if strings.Contains(string(file), `"control_key`) || !strings.Contains(string(file), "sk-amr-runtime-1") {
		t.Fatal("signout must clear the control key and retain the model key")
	}

}

func TestModelsAppearAfterStartupOutage(t *testing.T) {
	gw := newModelGateway(t)
	h := startTestHost(t, hostOptions{
		authFiles:  map[string][]byte{"opendesign-key-outage.json": keyAuthFile("chat", "sk-amr-outage-key", "")},
		modelGW:    gw,
		accountAPI: newAccountAPI(t),
	})
	h.waitFor(20*time.Second, "model od-model-a", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	// Same list before and after the outage: it must still be registered again.
	gw.setModels()
	gw.resetRequests()
	h.restart()
	h.waitFor(20*time.Second, "failed model discovery", func() (bool, error) {
		return len(gw.modelListRequests()) > 0, nil
	})
	if containsString(h.models(), "od-model-a") {
		t.Fatal("model registered during the outage")
	}
	gw.setModels("od-model-a")
	h.waitFor(75*time.Second, "model after the outage", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
}
