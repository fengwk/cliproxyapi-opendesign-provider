//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
)

func keyAuthFile(apiKey, prefix string) []byte {
	fields := map[string]any{
		"type":           accountfile.ProviderType,
		"oauth_provider": accountfile.OAuthProvider,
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

const (
	userImage = "data:image/png;base64,VVNFUg=="
	toolImage = "data:image/png;base64,VE9PTA=="
)

func responsesImagePayload(model string) map[string]any {
	image := func(url string) map[string]any { return map[string]any{"type": "input_image", "image_url": url} }
	return map[string]any{
		"model": model,
		"input": []any{
			map[string]any{"type": "message", "role": "user", "content": []any{map[string]any{"type": "input_text", "text": "look"}, image(userImage)}},
			map[string]any{"type": "function_call", "call_id": "c1", "name": "view", "arguments": "{}"},
			map[string]any{"type": "function_call_output", "call_id": "c1", "output": []any{image(toolImage)}},
		},
		"tools": []any{map[string]any{"type": "function", "name": "view", "parameters": map[string]any{"type": "object"}}},
	}
}

func messagesImagePayload(model string) map[string]any {
	image := func(url string) map[string]any {
		return map[string]any{"type": "image", "source": map[string]any{
			"type": "base64", "media_type": "image/png", "data": strings.TrimPrefix(url, "data:image/png;base64,"),
		}}
	}
	return map[string]any{
		"model": model, "max_tokens": 32,
		"messages": []any{
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "text", "text": "look"}, image(userImage)}},
			map[string]any{"role": "assistant", "content": []any{map[string]any{"type": "tool_use", "id": "c1", "name": "view", "input": map[string]any{}}}},
			map[string]any{"role": "user", "content": []any{map[string]any{"type": "tool_result", "tool_use_id": "c1", "content": []any{image(toolImage)}}}},
		},
		"tools": []any{map[string]any{"name": "view", "input_schema": map[string]any{"type": "object"}}},
	}
}

func imageURLs(t *testing.T, body []byte) []string {
	t.Helper()
	var request struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	var urls []string
	for _, message := range request.Messages {
		var parts []struct {
			Type     string `json:"type"`
			ImageURL struct {
				URL string `json:"url"`
			} `json:"image_url"`
		}
		_ = json.Unmarshal(message.Content, &parts) // plain text content has no parts
		for _, part := range parts {
			if part.Type == "image_url" {
				urls = append(urls, part.ImageURL.URL)
			}
		}
	}
	return urls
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

func decodeJSONMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode JSON: %v (%s)", err, raw)
	}
	return out
}

func TestChatOnlyAllClientFormatsStreamNonStreamAndImage(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-chat.json": keyAuthFile("sk-amr-chat-key", "chat"),
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "prefixed chat model", func() (bool, error) {
		return containsString(h.models(), "chat/od-model-a"), nil
	})

	formats := []struct {
		name    string
		path    string
		payload func(model string, stream bool) map[string]any
	}{
		{"chat", "/v1/chat/completions", chatPayload},
		{"responses", "/v1/responses", responsesPayload},
		{"messages", "/v1/messages", messagesPayload},
	}
	for _, format := range formats {
		for _, stream := range []bool{false, true} {
			name := format.name
			if stream {
				name += "/stream"
			} else {
				name += "/non-stream"
			}
			t.Run(name, func(t *testing.T) {
				gw.resetRequests()
				status, raw, headers := h.client(http.MethodPost, format.path, format.payload("chat/od-model-a", stream))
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
				if up.WorkspaceID != "" {
					t.Fatalf("unexpected workspace %q", up.WorkspaceID)
				}
				if up.Path != "/v1/chat/completions" {
					t.Fatalf("upstream path = %q, want /v1/chat/completions", up.Path)
				}
				if up.Authorization != "Bearer sk-amr-chat-key" {
					t.Fatalf("upstream Authorization = %q", up.Authorization)
				}
			})
		}
	}

	// Both for a model that reports image input and for one that reports nothing.
	for _, declared := range []bool{true, false} {
		for path, payload := range map[string]map[string]any{
			"/v1/responses": responsesImagePayload("chat/od-model-a"),
			"/v1/messages":  messagesImagePayload("chat/od-model-a"),
		} {
			t.Run(fmt.Sprintf("images %s declared=%v", path, declared), func(t *testing.T) {
				if !declared && !gw.hideModalities.Swap(true) {
					h.restart()
					h.waitFor(20*time.Second, "model without modalities", func() (bool, error) {
						return containsString(h.models(), "chat/od-model-a"), nil
					})
				}
				gw.resetRequests()
				if status, raw, _ := h.client(http.MethodPost, path, payload); status != http.StatusOK {
					t.Fatalf("status=%d body=%s", status, raw)
				}
				posts := gw.postRequests()
				if len(posts) != 1 {
					t.Fatalf("upstream requests = %d", len(posts))
				}
				if urls := imageURLs(t, posts[0].Body); !slices.Equal(urls, []string{userImage, toolImage}) {
					t.Fatalf("upstream images = %v\n%s", urls, posts[0].Body)
				}
			})
		}
	}

	if api.sawAuthorizationContains("sk-amr-chat-key") {
		t.Fatal("account API received model runtime key")
	}
	for _, req := range gw.allRequests() {
		if strings.Contains(req.Authorization, "ck-") {
			t.Fatalf("model gateway received control key: %+v", req)
		}
	}
}

func TestLegacyAccountsMigrateOnStartupAndSurviveRestart(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-chat.json": []byte(`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-chat-key","prefix":"chat","label":"Chat","priority":2}`),
			"opendesign-resp.json": []byte(`{"type":"codex","oauth_provider":"opendesign","mode":"responses","api_key":"sk-amr-resp-key","prefix":"resp","note":"keep"}`),
			"opendesign-msg.json":  []byte(`{"type":"claude","oauth_provider":"opendesign","mode":"messages","api_key":"sk-amr-msg-key","control_key":"ck-msg","prefix":"msg","priority":3}`),
		},
		modelGW:    gw,
		accountAPI: api,
	})

	h.waitFor(20*time.Second, "all legacy accounts migrated on disk", func() (bool, error) {
		for _, name := range []string{"opendesign-chat.json", "opendesign-resp.json", "opendesign-msg.json"} {
			raw, err := os.ReadFile(filepath.Join(h.authDir, name))
			if err != nil {
				return false, nil
			}
			var fields map[string]any
			if err := json.Unmarshal(raw, &fields); err != nil {
				return false, nil
			}
			if fields["type"] != accountfile.ProviderType || fields["oauth_provider"] != accountfile.OAuthProvider {
				return false, nil
			}
			if _, hasMode := fields["mode"]; hasMode {
				return false, nil
			}
		}
		return true, nil
	})
	h.waitFor(20*time.Second, "models for migrated accounts", func() (bool, error) {
		ids := h.models()
		return containsString(ids, "chat/od-model-a") && containsString(ids, "resp/od-model-a") && containsString(ids, "msg/od-model-a"), nil
	})
	for _, tc := range []struct {
		name   string
		prefix string
		key    string
	}{
		{"chat", "chat/", "sk-amr-chat-key"},
		{"resp", "resp/", "sk-amr-resp-key"},
		{"msg", "msg/", "sk-amr-msg-key"},
	} {
		gw.resetRequests()
		status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload(tc.prefix+"od-model-a", false))
		if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
			t.Fatalf("%s call status=%d body=%s", tc.name, status, raw)
		}
		posts := gw.postRequests()
		if len(posts) != 1 || posts[0].Path != "/v1/chat/completions" || posts[0].Authorization != "Bearer "+tc.key {
			t.Fatalf("%s upstream = %+v", tc.name, posts)
		}
	}

	chatRaw := readFileBytes(t, filepath.Join(h.authDir, "opendesign-chat.json"))
	chatFields := decodeJSONMap(t, chatRaw)
	if chatFields["label"] != "Chat" || chatFields["priority"] != float64(2) || chatFields["api_key"] != "sk-amr-chat-key" {
		t.Fatalf("migrated chat fields = %+v", chatFields)
	}
	respFields := decodeJSONMap(t, readFileBytes(t, filepath.Join(h.authDir, "opendesign-resp.json")))
	if respFields["prefix"] != "resp" || respFields["note"] != "keep" {
		t.Fatalf("migrated resp fields = %+v", respFields)
	}
	info, errStat := os.Stat(filepath.Join(h.authDir, "opendesign-msg.json"))
	if errStat != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("migrated file mode = %v err=%v", info.Mode().Perm(), errStat)
	}

	h.restart()
	h.waitFor(20*time.Second, "migrated models after restart", func() (bool, error) {
		return containsString(h.models(), "resp/od-model-a") && containsString(h.models(), "msg/od-model-a"), nil
	})
	gw.resetRequests()
	status, raw, _ := h.client(http.MethodPost, "/v1/messages", messagesPayload("msg/od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("post-restart messages call status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/chat/completions" || posts[0].Authorization != "Bearer sk-amr-msg-key" {
		t.Fatalf("post-restart upstream = %+v", posts)
	}
	for _, name := range []string{"opendesign-chat.json", "opendesign-resp.json", "opendesign-msg.json"} {
		if strings.Contains(string(readFileBytes(t, filepath.Join(h.authDir, name))), `"mode"`) {
			t.Fatalf("mode reappeared after restart in %s", name)
		}
	}
	for _, file := range h.authFiles() {
		if file["provider"] != "opendesign" || file["type"] != "opendesign" {
			t.Fatalf("migrated account is listed as %v/%v", file["type"], file["provider"])
		}
	}
	if status, raw := h.mgmt(http.MethodPost, quotaFetchPath, map[string]string{"auth_index": h.authIndexByName("opendesign-msg.json")}); status != http.StatusOK || !strings.Contains(string(raw), `"5h"`) {
		t.Fatalf("migrated account quota status=%d body=%s", status, raw)
	}
	status, authList := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK {
		t.Fatalf("auth-files status=%d", status)
	}
	assertNoSecretsInBody(t, "auth-files", authList, "sk-amr-chat-key", "sk-amr-resp-key", "sk-amr-msg-key")
}

func TestAccountSurvivesUseRestartAndHostRewrite(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-key-survive.json": keyAuthFile("sk-amr-survive-key", ""),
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

	authPath := filepath.Join(h.authDir, "opendesign-key-survive.json")
	h.waitFor(10*time.Second, "host rewrite of the auth file", func() (bool, error) {
		raw, err := os.ReadFile(authPath)
		if err != nil {
			return false, nil
		}
		return strings.Contains(string(raw), `"type":"opendesign"`) &&
			strings.Contains(string(raw), `"oauth_provider":"opendesign"`), nil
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
			"opendesign-key-coexist.json": keyAuthFile("sk-amr-coexist-key", ""),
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
		t.Fatalf("native codex file was modified: %s", got)
	}
	if got := readFileBytes(t, filepath.Join(h.authDir, "claude-real.json")); string(got) != string(claudeRaw) {
		t.Fatalf("native claude file was modified: %s", got)
	}
	status, authList := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK {
		t.Fatalf("auth-files status = %d", status)
	}
	assertNoSecretsInBody(t, "auth-files", authList, "codex-access-secret", "codex-refresh-secret", "claude-access-secret", "claude-refresh-secret", "sk-amr-coexist-key")
}

func TestModelsAppearAfterStartupOutage(t *testing.T) {
	gw := newModelGateway(t)
	h := startTestHost(t, hostOptions{
		authFiles:  map[string][]byte{"opendesign-key-outage.json": keyAuthFile("sk-amr-outage-key", "")},
		modelGW:    gw,
		accountAPI: newAccountAPI(t),
	})
	h.waitFor(20*time.Second, "model od-model-a", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	h.stop()
	gw.setModels()
	gw.resetRequests() // only requests of the restarted host count below
	h.start()
	h.waitFor(20*time.Second, "failed model discovery", func() (bool, error) {
		return len(gw.modelListRequests()) > 0, nil
	})
	if containsString(h.models(), "od-model-a") {
		t.Fatal("model registered during the outage")
	}
	gw.setModels("od-model-a")
	h.waitFor(60*time.Second, "model after the outage", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	gw.resetRequests()
	status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("recovered model call status=%d body=%s", status, raw)
	}
}

// ---- OAuth login through CPA's native endpoints ----

type oauthStart struct {
	Status string `json:"status"`
	URL    string `json:"url"`
	State  string `json:"state"`
	Error  string `json:"error"`
}

func startOAuthLogin(t *testing.T, h *testHost, usePost bool) oauthStart {
	t.Helper()
	var status int
	var raw []byte
	if usePost {
		status, raw = h.mgmt(http.MethodPost, "/v8/management/oauth/auth-url", map[string]string{"provider": "opendesign"})
	} else {
		status, raw = h.mgmt(http.MethodGet, "/v8/management/oauth/auth-url?provider=opendesign", nil)
	}
	if status != http.StatusOK {
		t.Fatalf("oauth auth-url status=%d body=%s", status, raw)
	}
	var out oauthStart
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode auth-url: %v (%s)", err, raw)
	}
	if out.Status != "ok" || out.State == "" || out.URL != "https://open-design.ai/device?code=ABCD-1234" {
		t.Fatalf("auth-url = %+v", out)
	}
	return out
}

func pollOAuthLogin(t *testing.T, h *testHost, state string) map[string]any {
	t.Helper()
	status, raw := h.mgmt(http.MethodGet, "/v8/management/oauth/status?state="+url.QueryEscape(state), nil)
	if status != http.StatusOK {
		t.Fatalf("oauth status=%d body=%s", status, raw)
	}
	return decodeJSONMap(t, raw)
}

func waitOAuthCompleted(t *testing.T, h *testHost, state string, timeout time.Duration) map[string]any {
	t.Helper()
	var last map[string]any
	h.waitFor(timeout, "OAuth login completion", func() (bool, error) {
		last = pollOAuthLogin(t, h, state)
		status, _ := last["status"].(string)
		if status == "ok" {
			return true, nil
		}
		if status == "error" {
			return false, nil
		}
		return false, nil
	})
	return last
}

func waitOAuthError(t *testing.T, h *testHost, state string, timeout time.Duration) map[string]any {
	t.Helper()
	var last map[string]any
	h.waitFor(timeout, "OAuth login error", func() (bool, error) {
		last = pollOAuthLogin(t, h, state)
		status, _ := last["status"].(string)
		return status == "error", nil
	})
	return last
}

func authFilePath(h *testHost, fileName string) string {
	return filepath.Join(h.authDir, fileName)
}

func waitHostLoginCompletion(t *testing.T, api *accountAPI, wantComplete int) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		_, _, complete, _, _ := api.counts()
		if complete >= wantComplete {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, token, complete, _, _ := api.counts()
	t.Fatalf("timed out waiting for complete=%d (got %d, token=%d)", wantComplete, complete, token)
}

func TestPluginListShowsOpenDesignOAuthEntryAndNoMenu(t *testing.T) {
	h := startTestHost(t, hostOptions{modelGW: newModelGateway(t), accountAPI: newAccountAPI(t)})
	status, raw := h.mgmt(http.MethodGet, "/v8/management/plugins", nil)
	if status != http.StatusOK {
		t.Fatalf("plugins list status=%d body=%s", status, raw)
	}
	var payload struct {
		Plugins []map[string]any `json:"plugins"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		t.Fatalf("decode plugins: %v (%s)", err, raw)
	}
	var found map[string]any
	for _, entry := range payload.Plugins {
		if entry["id"] == pluginID {
			found = entry
			break
		}
	}
	if found == nil {
		t.Fatalf("plugin %q missing from list: %s", pluginID, raw)
	}
	if found["oauth_provider"] != accountfile.OAuthProvider || found["supports_oauth"] != true || found["supports_quota"] != true {
		t.Fatalf("plugin capabilities = %+v", found)
	}
	entries, _ := found["oauth_provider_entries"].([]any)
	if len(entries) != 1 {
		t.Fatalf("oauth entries = %+v", found["oauth_provider_entries"])
	}
	entry, _ := entries[0].(map[string]any)
	if entry["identifier"] != accountfile.OAuthProvider || entry["name"] != "OpenDesign" {
		t.Fatalf("oauth entry = %+v", entry)
	}
	if menus, ok := found["menus"].([]any); ok && len(menus) != 0 {
		t.Fatalf("plugin still declares menus: %+v", menus)
	}
	if routes, _ := found["management_routes"].([]any); len(routes) != 0 {
		t.Fatalf("plugin still declares management routes: %+v", routes)
	}
}

func TestNativeCPALoginEndToEndReloginAndModelServing(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	api.setTokenStatuses("approved")
	h := startTestHost(t, hostOptions{modelGW: gw, accountAPI: api})

	fileName := accountfile.UserFileName("user-1")
	authPath := authFilePath(h, fileName)
	api.setCompleteHook(func() bool {
		raw, err := os.ReadFile(authPath)
		return err == nil && strings.Contains(string(raw), "sk-amr-runtime-1")
	})

	start := startOAuthLogin(t, h, false)
	waitOAuthCompleted(t, h, start.State, 20*time.Second)
	waitHostLoginCompletion(t, api, 1)
	if !api.confirmedAfterSave() {
		t.Fatal("device /complete was sent before CPA persisted the auth file")
	}
	device, token, complete, cancel, logout := api.counts()
	if device != 1 || token != 1 || complete != 1 || cancel != 0 || logout != 0 {
		t.Fatalf("login counts device=%d token=%d complete=%d cancel=%d logout=%d", device, token, complete, cancel, logout)
	}

	h.waitFor(10*time.Second, "auth-files entry after login", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	saved := decodeJSONMap(t, readFileBytes(t, authPath))
	if saved["type"] != accountfile.ProviderType || saved["oauth_provider"] != accountfile.OAuthProvider ||
		saved["api_key"] != "sk-amr-runtime-1" || saved["control_key"] != "ck-control-1" ||
		saved["control_key_id"] != "ckid-1" || saved["user_id"] != "user-1" ||
		saved["email"] != "user@example.com" || saved["user_name"] != "User One" ||
		saved["workspace_id"] != "ws-personal" || saved["workspace_name"] != "Personal WS" {
		t.Fatalf("saved login fields = %+v", saved)
	}
	if saved["logged_in_at"] == nil {
		t.Fatalf("sign-in time missing: %+v", saved)
	}

	status, authList := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK || !strings.Contains(string(authList), fileName) {
		t.Fatalf("auth-files after login status=%d body=%s", status, authList)
	}
	assertNoSecretsInBody(t, "auth-files after login", authList, "sk-amr-runtime-1", "ck-control-1", "ckid-1")
	before := len(gw.postRequests())
	status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("model call after login status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != before+1 || posts[len(posts)-1].Authorization != "Bearer sk-amr-runtime-1" || posts[len(posts)-1].Path != "/v1/chat/completions" {
		t.Fatalf("upstream call after login = %+v", posts)
	}
	if got := posts[before].WorkspaceID; got != "ws-personal" {
		t.Fatalf("upstream workspace = %q", got)
	}

	// Restart: models load again automatically from persisted auth.
	h.restart()
	h.waitFor(20*time.Second, "model after restart following login", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})

	// Add user-managed fields, restart to load them, then re-login as same user.
	h.stop()
	edited := decodeJSONMap(t, readFileBytes(t, authPath))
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
	h.waitFor(10*time.Second, "edited auth file loaded", func() (bool, error) {
		raw, err := os.ReadFile(authPath)
		return err == nil && strings.Contains(string(raw), `"disabled":true`) && strings.Contains(string(raw), `"label":"Work"`), nil
	})

	api.setApproved("sk-amr-runtime-2", "ck-control-2", "ckid-2", "user-1", "user@example.com", "User One")
	api.setTokenStatuses("approved")
	api.setCompleteHook(func() bool {
		raw, err := os.ReadFile(authPath)
		return err == nil && strings.Contains(string(raw), "sk-amr-runtime-2")
	})
	reloginStart := startOAuthLogin(t, h, true)
	waitOAuthCompleted(t, h, reloginStart.State, 20*time.Second)
	waitHostLoginCompletion(t, api, 2)
	if !api.confirmedAfterSave() {
		t.Fatal("re-login /complete was sent before the updated auth file was stored")
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, _, _, _, logout = api.counts()
		if logout >= 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	_, _, complete, cancel, logout = api.counts()
	if complete != 2 || cancel != 0 || logout != 1 {
		t.Fatalf("re-login counts complete=%d cancel=%d logout=%d", complete, cancel, logout)
	}
	if keys := api.logoutKeys(); len(keys) != 1 || keys[0] != "Bearer ck-control-1" {
		t.Fatalf("replaced sign-in logout = %v", keys)
	}

	updated := decodeJSONMap(t, readFileBytes(t, authPath))
	if updated["api_key"] != "sk-amr-runtime-2" || updated["control_key"] != "ck-control-2" ||
		updated["control_key_id"] != "ckid-2" {
		t.Fatalf("re-login did not update secrets: %+v", updated)
	}
	for key, want := range map[string]any{
		"label": "Work", "note": "keep", "weight": float64(5), "priority": float64(3),
		"prefix": "work", "proxy_url": "http://127.0.0.1:3128", "disabled": true,
	} {
		if updated[key] != want {
			t.Fatalf("re-login lost %s: got %v want %v", key, updated[key], want)
		}
	}
	if updated["type"] != accountfile.ProviderType || updated["oauth_provider"] != accountfile.OAuthProvider {
		t.Fatalf("re-login file identity = %+v", updated)
	}
	matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json"))
	if len(matches) != 1 || filepath.Base(matches[0]) != fileName {
		t.Fatalf("re-login created a different file: %v", matches)
	}
}

func TestLoginDeniedExpiredTransientFailureAndCancel(t *testing.T) {
	t.Run("denied", func(t *testing.T) {
		api := newAccountAPI(t)
		api.setTokenStatuses("denied")
		h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
		start := startOAuthLogin(t, h, false)
		result := waitOAuthError(t, h, start.State, 10*time.Second)
		message, _ := result["error"].(string)
		if !strings.Contains(message, "拒绝") {
			t.Fatalf("denied error = %+v", result)
		}
		if _, _, complete, _, logout := api.counts(); complete != 0 || logout != 0 {
			t.Fatalf("denied complete=%d logout=%d", complete, logout)
		}
		if matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json")); len(matches) != 0 {
			t.Fatalf("denied login wrote files: %v", matches)
		}
	})

	t.Run("token expired", func(t *testing.T) {
		api := newAccountAPI(t)
		api.setTokenStatuses("expired")
		h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
		start := startOAuthLogin(t, h, false)
		result := waitOAuthError(t, h, start.State, 10*time.Second)
		if message, _ := result["error"].(string); !strings.Contains(message, "过期") {
			t.Fatalf("token expired error = %+v", result)
		}
		if matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json")); len(matches) != 0 {
			t.Fatalf("expired login wrote files: %v", matches)
		}
	})

	t.Run("session expires", func(t *testing.T) {
		api := newAccountAPI(t)
		api.setTokenStatuses("pending", "pending", "pending", "pending")
		api.setDeviceExpiry(2 * time.Second)
		h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
		start := startOAuthLogin(t, h, false)
		result := waitOAuthError(t, h, start.State, 10*time.Second)
		if message, _ := result["error"].(string); !strings.Contains(message, "过期") {
			t.Fatalf("session expiry error = %+v", result)
		}
		if matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json")); len(matches) != 0 {
			t.Fatalf("expired session wrote files: %v", matches)
		}
	})

	t.Run("transient poll failure recovers", func(t *testing.T) {
		api := newAccountAPI(t)
		api.setTokenHTTPStatuses(http.StatusBadGateway)
		api.setTokenStatuses("approved")
		h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
		start := startOAuthLogin(t, h, false)
		waitOAuthCompleted(t, h, start.State, 15*time.Second)
		waitHostLoginCompletion(t, api, 1)
		if _, token, _, _, _ := api.counts(); token < 2 {
			t.Fatalf("expected transient poll retry, token calls=%d", token)
		}
		if _, err := os.Stat(authFilePath(h, accountfile.UserFileName("user-1"))); err != nil {
			t.Fatalf("recovered login did not persist auth file: %v", err)
		}
	})

	t.Run("cancel via CPA OAuth session route", func(t *testing.T) {
		api := newAccountAPI(t)
		api.setTokenStatuses("pending", "pending", "pending")
		h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
		start := startOAuthLogin(t, h, false)
		status, raw := h.mgmt(http.MethodDelete, "/v8/management/oauth/session?state="+url.QueryEscape(start.State), nil)
		if status != http.StatusOK {
			t.Fatalf("cancel session status=%d body=%s", status, raw)
		}
		result := pollOAuthLogin(t, h, start.State)
		if result["status"] != "error" {
			t.Fatalf("poll after cancel = %+v", result)
		}
		time.Sleep(300 * time.Millisecond)
		if _, _, complete, _, _ := api.counts(); complete != 0 {
			t.Fatalf("cancelled login called complete %d times", complete)
		}
		if matches, _ := filepath.Glob(filepath.Join(h.authDir, "opendesign-*.json")); len(matches) != 0 {
			t.Fatalf("cancelled login wrote files: %v", matches)
		}
	})
}

func TestV0NativeLoginAliasStillWorks(t *testing.T) {
	api := newAccountAPI(t)
	api.setTokenStatuses("approved")
	h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
	status, raw := h.mgmt(http.MethodGet, "/v0/management/opendesign-auth-url", nil)
	if status != http.StatusOK {
		t.Fatalf("v0 auth-url status=%d body=%s", status, raw)
	}
	var start oauthStart
	if err := json.Unmarshal(raw, &start); err != nil || start.State == "" || start.URL == "" {
		t.Fatalf("v0 auth-url = %+v err=%v (%s)", start, err, raw)
	}
	var finalStatus string
	h.waitFor(20*time.Second, "v0 auth status ok", func() (bool, error) {
		st, body := h.mgmt(http.MethodGet, "/v0/management/get-auth-status?state="+url.QueryEscape(start.State), nil)
		if st != http.StatusOK {
			return false, nil
		}
		payload := decodeJSONMap(t, body)
		finalStatus, _ = payload["status"].(string)
		return finalStatus == "ok" || finalStatus == "error", nil
	})
	if finalStatus != "ok" {
		t.Fatalf("v0 get-auth-status final = %q", finalStatus)
	}
	waitHostLoginCompletion(t, api, 1)
	if _, err := os.Stat(authFilePath(h, accountfile.UserFileName("user-1"))); err != nil {
		t.Fatalf("v0 login did not persist file: %v", err)
	}
}

func TestSignedInModelAliasThroughResponses(t *testing.T) {
	const source = "deepseek-v4.1-flash-eco-1214"
	const alias = "deepseek-flash"
	gw := newModelGateway(t)
	gw.setModels(source)
	api := newAccountAPI(t)
	api.setTokenStatuses("approved")
	h := startTestHost(t, hostOptions{
		modelGW:    gw,
		accountAPI: api,
		oauthConfig: fmt.Sprintf(`
  model-alias:
    opendesign:
      - name: %q
        alias: %q
        fork: false`, source, alias),
	})
	waitOAuthCompleted(t, h, startOAuthLogin(t, h, false).State, 20*time.Second)
	waitHostLoginCompletion(t, api, 1)
	for _, phase := range []string{"after login", "after restart"} {
		if phase == "after restart" {
			h.restart()
		}
		gw.resetRequests()
		h.waitFor(10*time.Second, "OpenDesign catalog "+phase, func() (bool, error) { return len(h.models()) > 0, nil })
		ids := h.models()
		if !slices.Contains(ids, alias) || slices.Contains(ids, source) {
			t.Errorf("catalog = %v, want alias only", ids)
		}
		status, body, _ := h.client(http.MethodPost, "/v1/responses", responsesPayload(alias, false))
		if status != http.StatusOK {
			t.Fatalf("status=%d body=%s", status, body)
		}
		posts := gw.postRequests()
		if len(posts) != 1 || decodeJSONMap(t, posts[0].Body)["model"] != source {
			t.Fatalf("expected one upstream request for %s", source)
		}
	}
}
