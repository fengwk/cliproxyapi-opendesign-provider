//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

type quotaBucket struct {
	Window            string  `json:"window"`
	RemainingFraction float64 `json:"remainingFraction"`
	ResetTime         string  `json:"resetTime"`
}

type quotaResponse struct {
	Subscription *struct {
		Plan string `json:"plan"`
	} `json:"subscription"`
	Summary []struct {
		Key      string  `json:"key"`
		Value    float64 `json:"value"`
		Currency string  `json:"currency"`
		Format   string  `json:"format"`
	} `json:"summary"`
	Groups []struct {
		DisplayName string        `json:"displayName"`
		Buckets     []quotaBucket `json:"buckets"`
	} `json:"groups"`
}

type pluginQuotaPayload struct {
	OK            bool          `json:"ok"`
	Stale         bool          `json:"stale"`
	WorkspaceID   string        `json:"workspace_id"`
	WorkspaceName string        `json:"workspace_name"`
	ErrorCode     string        `json:"error_code"`
	ErrorMessage  string        `json:"error_message"`
	Quota         quotaResponse `json:"quota"`
}

func TestQuotaRulesOnRealHost(t *testing.T) {
	gw := newModelGateway(t)
	api := newAccountAPI(t)
	signedRaw, _ := json.Marshal(map[string]any{
		"type":           "opendesign",
		"oauth_provider": "opendesign",
		"mode":           "chat",
		"api_key":        "sk-amr-quota-runtime",
		"control_key":    "ck-control-quota",
		"control_key_id": "ckid-quota",
		"user_id":        "user-quota",
		"email":          "quota@example.com",
		"workspace_id":   "ws-personal",
	})
	codexRaw := []byte(`{"type":"codex","email":"codex@example.com","access_token":"codex-access-secret","refresh_token":"codex-refresh-secret","expired":"2099-01-01T00:00:00Z"}`)
	h := startTestHost(t, hostOptions{
		authFiles: map[string][]byte{
			"opendesign-quota.json": signedRaw,
			"codex-real.json":       codexRaw,
		},
		modelGW:    gw,
		accountAPI: api,
	})
	h.waitFor(20*time.Second, "quota account model registered", func() (bool, error) {
		return containsString(h.models(), "od-model-a"), nil
	})
	oursIndex := h.authIndexByName("opendesign-quota.json")
	codexIndex := h.authIndexByName("codex-real.json")

	// Primary source via CPA's quota endpoint: workspaces -> funding-check.
	status, raw := h.mgmt(http.MethodPost, quotaFetchPath, map[string]string{"auth_index": oursIndex})
	if status != http.StatusOK {
		t.Fatalf("quota fetch status=%d body=%s", status, raw)
	}
	assertNoSecretsInBody(t, "quota fetch", raw, "sk-amr-quota-runtime", "ck-control-quota")
	var quota quotaResponse
	if err := json.Unmarshal(raw, &quota); err != nil {
		t.Fatalf("decode quota: %v (%s)", err, raw)
	}
	if quota.Subscription == nil || quota.Subscription.Plan != "Pro" {
		t.Fatalf("quota subscription = %+v", quota.Subscription)
	}
	if len(quota.Summary) != 1 || quota.Summary[0].Key != "balance" || quota.Summary[0].Value != 12.5 || quota.Summary[0].Currency != "USD" {
		t.Fatalf("quota summary = %+v", quota.Summary)
	}
	if len(quota.Groups) != 1 || len(quota.Groups[0].Buckets) != 2 {
		t.Fatalf("quota groups = %+v", quota.Groups)
	}
	if b := quota.Groups[0].Buckets[0]; b.Window != "5h" || b.RemainingFraction != 0.9 || b.ResetTime != "2026-01-01T05:00:00Z" {
		t.Fatalf("5h bucket = %+v", b)
	}
	if b := quota.Groups[0].Buckets[1]; b.Window != "7d" || b.RemainingFraction != 0.8 || b.ResetTime != "2026-01-08T00:00:00Z" {
		t.Fatalf("7d bucket = %+v", b)
	}
	sawWorkspaces, sawFunding := false, false
	for _, req := range api.allRequests() {
		if req.Path == "/api/v1/workspaces" {
			sawWorkspaces = true
			if req.Authorization != "Bearer ck-control-quota" {
				t.Fatalf("workspaces auth = %q", req.Authorization)
			}
		}
		if strings.HasSuffix(req.Path, "/billing/funding-check") {
			sawFunding = true
			if req.Authorization != "Bearer ck-control-quota" {
				t.Fatalf("funding-check auth = %q", req.Authorization)
			}
		}
	}
	if !sawWorkspaces || !sawFunding {
		t.Fatalf("quota did not use workspaces/funding-check: workspaces=%v funding=%v", sawWorkspaces, sawFunding)
	}
	if api.sawAuthorizationContains("sk-amr-quota-runtime") {
		t.Fatal("account API received the runtime model key")
	}

	// Quota for a real codex auth must be refused without touching the account API.
	beforeRequests := len(api.allRequests())
	status, raw = h.mgmt(http.MethodPost, quotaFetchPath, map[string]string{"auth_index": codexIndex})
	if status == http.StatusOK {
		t.Fatalf("quota fetch accepted a real codex auth: %s", raw)
	}
	if !strings.Contains(string(raw), "error") {
		t.Fatalf("codex quota error response = %s", raw)
	}
	if len(api.allRequests()) != beforeRequests {
		t.Fatal("codex quota refusal still called the account API")
	}
	if api.sawAuthorizationContains("codex-access-secret") || api.sawAuthorizationContains("codex-refresh-secret") {
		t.Fatal("codex tokens reached the OpenDesign account API")
	}
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": codexIndex, "force": true})
	if status != http.StatusNotFound {
		t.Fatalf("plugin quota for codex status=%d body=%s", status, raw)
	}

	// 404 on funding-check falls back to the billing snapshot.
	api.setStatuses(http.StatusOK, http.StatusNotFound, http.StatusOK)
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": oursIndex, "force": true})
	if status != http.StatusOK {
		t.Fatalf("snapshot fallback status=%d body=%s", status, raw)
	}
	var pluginPayload pluginQuotaPayload
	if err := json.Unmarshal(raw, &pluginPayload); err != nil {
		t.Fatalf("decode plugin quota: %v (%s)", err, raw)
	}
	if !pluginPayload.OK || pluginPayload.Stale || pluginPayload.WorkspaceID != "ws-personal" || pluginPayload.WorkspaceName != "Personal WS" {
		t.Fatalf("snapshot payload = %+v", pluginPayload)
	}
	if pluginPayload.Quota.Subscription == nil || pluginPayload.Quota.Subscription.Plan != "Pro" {
		t.Fatalf("snapshot plan = %+v", pluginPayload.Quota.Subscription)
	}
	if len(pluginPayload.Quota.Summary) != 1 || pluginPayload.Quota.Summary[0].Value != 5 {
		t.Fatalf("snapshot balance = %+v", pluginPayload.Quota.Summary)
	}
	if len(pluginPayload.Quota.Groups) != 1 || len(pluginPayload.Quota.Groups[0].Buckets) != 2 {
		t.Fatalf("snapshot buckets = %+v", pluginPayload.Quota.Groups)
	}
	if b := pluginPayload.Quota.Groups[0].Buckets[0]; b.RemainingFraction != 0.5 {
		t.Fatalf("snapshot 5h bucket = %+v", b)
	}
	if b := pluginPayload.Quota.Groups[0].Buckets[1]; b.RemainingFraction != 0.75 {
		t.Fatalf("snapshot 7d bucket = %+v", b)
	}
	assertNoSecretsInBody(t, "snapshot quota", raw, "sk-amr-quota-runtime", "ck-control-quota")

	// Restore primary and establish a fresh last-good value.
	api.setStatuses(http.StatusOK, http.StatusOK, http.StatusNotFound)
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": oursIndex, "force": true})
	if status != http.StatusOK {
		t.Fatalf("fresh quota status=%d body=%s", status, raw)
	}
	pluginPayload = pluginQuotaPayload{}
	_ = json.Unmarshal(raw, &pluginPayload)
	if !pluginPayload.OK || pluginPayload.Stale {
		t.Fatalf("fresh quota payload = %+v", pluginPayload)
	}

	// Billing 403 with a healthy workspace directory is temporary, not expired,
	// and keeps the stale last-good quota.
	api.setStatuses(http.StatusOK, http.StatusForbidden, http.StatusNotFound)
	workspaceCallsBefore := countPath(api.allRequests(), "/api/v1/workspaces")
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": oursIndex, "force": true})
	if status != http.StatusOK {
		t.Fatalf("temporary quota status=%d body=%s", status, raw)
	}
	pluginPayload = pluginQuotaPayload{}
	_ = json.Unmarshal(raw, &pluginPayload)
	if pluginPayload.OK || !pluginPayload.Stale || pluginPayload.ErrorCode != "quota_temporarily_unavailable" {
		t.Fatalf("temporary quota payload = %+v", pluginPayload)
	}
	if pluginPayload.Quota.Subscription == nil || pluginPayload.Quota.Subscription.Plan != "Pro" || len(pluginPayload.Quota.Groups) != 1 {
		t.Fatalf("stale last good lost: %+v", pluginPayload.Quota)
	}
	if got := countPath(api.allRequests(), "/api/v1/workspaces") - workspaceCallsBefore; got != 2 {
		t.Fatalf("workspace calls during billing decision = %d, want 2 (initial + one probe)", got)
	}

	// Billing 401 with a workspace probe 401 means the sign-in expired.
	api.setStatuses(http.StatusOK, http.StatusUnauthorized, http.StatusNotFound)
	api.setWorkspaceStatusSequence(http.StatusOK, http.StatusUnauthorized)
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": oursIndex, "force": true})
	if status != http.StatusOK {
		t.Fatalf("expired quota status=%d body=%s", status, raw)
	}
	pluginPayload = pluginQuotaPayload{}
	_ = json.Unmarshal(raw, &pluginPayload)
	if pluginPayload.ErrorCode != "sign_in_expired" {
		t.Fatalf("expired quota payload = %+v", pluginPayload)
	}

	// Workspace directory 401 also reports sign_in_expired.
	api.setStatuses(http.StatusUnauthorized, http.StatusOK, http.StatusNotFound)
	status, raw = h.mgmt(http.MethodPost, pluginRoute+"/accounts/quota", map[string]any{"auth_index": oursIndex, "force": true})
	if status != http.StatusOK {
		t.Fatalf("workspace expired quota status=%d body=%s", status, raw)
	}
	pluginPayload = pluginQuotaPayload{}
	_ = json.Unmarshal(raw, &pluginPayload)
	if pluginPayload.ErrorCode != "sign_in_expired" {
		t.Fatalf("workspace expired quota payload = %+v", pluginPayload)
	}

	// An expired control key must not disable model calls.
	api.setStatuses(http.StatusOK, http.StatusOK, http.StatusNotFound)
	gw.resetRequests()
	status, raw, _ = h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))
	if status != http.StatusOK || !strings.Contains(string(raw), mockReplyText) {
		t.Fatalf("model call after quota expiry status=%d body=%s", status, raw)
	}
	posts := gw.postRequests()
	if len(posts) != 1 || posts[0].Path != "/v1/chat/completions" || posts[0].Authorization != "Bearer sk-amr-quota-runtime" {
		t.Fatalf("model call after quota expiry upstream = %+v", posts)
	}
	if api.sawAuthorizationContains("sk-amr-quota-runtime") {
		t.Fatal("account API received the runtime model key")
	}
}

func countPath(requests []apiRequest, path string) int {
	count := 0
	for _, req := range requests {
		if req.Path == path {
			count++
		}
	}
	return count
}
