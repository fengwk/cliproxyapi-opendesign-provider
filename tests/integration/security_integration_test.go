//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestOnlyStaticAssetsArePublicAndSecretsNeverLeak(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	signedRaw, _ := json.Marshal(map[string]any{
		"type":           "opendesign",
		"oauth_provider": "opendesign",
		"mode":           "chat",
		"api_key":        "sk-amr-secret-runtime",
		"control_key":    "ck-secret-control",
		"control_key_id": "ckid-secret",
		"user_id":        "user-secret",
		"workspace_id":   "ws-personal",
	})
	codexRaw := []byte(`{"type":"codex","email":"codex@example.com","access_token":"codex-secret-access","refresh_token":"codex-secret-refresh","expired":"2099-01-01T00:00:00Z"}`)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-secret.json": signedRaw,
			"codex-real.json":        codexRaw,
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "secret test model", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})

	// Static resources are public but CSP-safe.
	for _, asset := range []struct {
		path        string
		contentType string
		marker      string
	}{
		{"/ui", "text/html", "OpenDesign"},
		{"/ui.js", "javascript", "PLUGIN_ID"},
		{"/ui.css", "text/css", "OpenDesign"},
	} {
		status, body, headers := h.do(http.MethodGet, resourceRoute+asset.path, nil, nil, 15*time.Second)
		if status != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", asset.path, status, body)
		}
		if !strings.Contains(headers.Get("Content-Type"), asset.contentType) {
			t.Fatalf("%s content-type=%q", asset.path, headers.Get("Content-Type"))
		}
		csp := headers.Get("Content-Security-Policy")
		for _, directive := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'self'", "base-uri 'none'", "form-action 'none'"} {
			if !strings.Contains(csp, directive) {
				t.Fatalf("%s CSP missing %q: %s", asset.path, directive, csp)
			}
		}
		if strings.Contains(csp, "unsafe-inline") || strings.Contains(csp, "unsafe-eval") {
			t.Fatalf("%s CSP allows unsafe content: %s", asset.path, csp)
		}
		if !strings.Contains(string(body), asset.marker) {
			t.Fatalf("%s body missing marker %q", asset.path, asset.marker)
		}
		assertNoSecretsInBody(t, asset.path, body, "sk-amr-secret-runtime", "ck-secret-control", "codex-secret-access", "codex-secret-refresh")
	}

	// Management routes are not public. CPA counts missing/invalid management
	// keys toward an IP ban (5 failures), so keep this check small and finish
	// with a valid request that resets the counter.
	for _, path := range []string{pluginRoute + "/accounts", authFilesRoute} {
		status, body, _ := h.do(http.MethodGet, path, nil, nil, 15*time.Second)
		if status != http.StatusUnauthorized && status != http.StatusForbidden {
			t.Fatalf("unauthenticated GET %s status=%d body=%s", path, status, body)
		}
	}
	status, body, _ := h.do(http.MethodGet, pluginRoute+"/accounts", nil, map[string]string{"Authorization": "Bearer wrong-key"}, 15*time.Second)
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		t.Fatalf("wrong-key GET accounts status=%d body=%s", status, body)
	}
	status, body, _ = h.do(http.MethodPost, quotaFetchPath, map[string]string{}, nil, 15*time.Second)
	if status != http.StatusUnauthorized && status != http.StatusForbidden {
		t.Fatalf("unauthenticated POST quota/fetch status=%d body=%s", status, body)
	}
	// A valid management request resets the failure counter before later checks.
	if status, _ := h.mgmt(http.MethodGet, pluginRoute+"/accounts", nil); status != http.StatusOK {
		t.Fatalf("valid management request after auth failures status=%d", status)
	}

	// Exercise management responses that could accidentally serialize secrets.
	oursIndex := h.authIndexByName("opendesign-secret.json")
	status, accountsBody := h.mgmt(http.MethodGet, pluginRoute+"/accounts", nil)
	if status != http.StatusOK {
		t.Fatalf("accounts status=%d", status)
	}
	assertNoSecretsInBody(t, "accounts", accountsBody, "sk-amr-secret-runtime", "ck-secret-control", "codex-secret-access", "codex-secret-refresh")
	status, authListBody := h.mgmt(http.MethodGet, authFilesRoute, nil)
	if status != http.StatusOK {
		t.Fatalf("auth-files status=%d", status)
	}
	assertNoSecretsInBody(t, "auth-files", authListBody, "sk-amr-secret-runtime", "ck-secret-control", "codex-secret-access", "codex-secret-refresh")
	status, quotaBody := h.mgmt(http.MethodPost, quotaFetchPath, map[string]string{"auth_index": oursIndex})
	if status != http.StatusOK {
		t.Fatalf("quota fetch status=%d body=%s", status, quotaBody)
	}
	assertNoSecretsInBody(t, "quota fetch", quotaBody, "sk-amr-secret-runtime", "ck-secret-control", "codex-secret-access", "codex-secret-refresh")
	status, modelsBody := h.mgmt(http.MethodGet, authFilesRoute+"/models?name=opendesign-secret.json", nil)
	if status != http.StatusOK {
		t.Fatalf("auth models status=%d body=%s", status, modelsBody)
	}
	assertNoSecretsInBody(t, "auth models", modelsBody, "sk-amr-secret-runtime", "ck-secret-control")

	// Model call + quota access still write nothing secret to the host log.
	gw.resetRequests()
	status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("model call status=%d body=%s", status, raw)
	}
	_ = raw

	authPath := filepath.Join(h.authDir, "opendesign-secret.json")
	info, errStat := os.Stat(authPath)
	if errStat != nil {
		t.Fatalf("stat auth file: %v", errStat)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("auth file mode = %o, want 600", info.Mode().Perm())
	}
	disk := string(readFileBytes(t, authPath))
	if !strings.Contains(disk, "sk-amr-secret-runtime") || !strings.Contains(disk, "ck-secret-control") {
		t.Fatalf("rewritten auth file lost secrets: %s", disk)
	}

	h.stop()
	logText := h.logText()
	for _, secret := range []string{
		"sk-amr-secret-runtime", "ck-secret-control", "ckid-secret",
		"codex-secret-access", "codex-secret-refresh", managementKey, clientKey,
	} {
		if strings.Contains(logText, secret) {
			t.Fatalf("host log leaked secret %q", secret)
		}
	}
}
