//go:build integration

package integration

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

type quotaPayload struct {
	Error        any `json:"error"`
	Subscription struct {
		Plan string `json:"plan"`
	} `json:"subscription"`
	Summary []struct {
		Value float64 `json:"value"`
	} `json:"summary"`
	Groups []struct {
		Buckets []struct {
			Window            string  `json:"window"`
			RemainingFraction float64 `json:"remainingFraction"`
			ResetTime         string  `json:"resetTime"`
		} `json:"buckets"`
	} `json:"groups"`
}

func (h *testHost) quota(authIndex string) (int, quotaPayload, string) {
	h.t.Helper()
	status, raw := h.mgmt(http.MethodPost, quotaFetchPath, map[string]string{"auth_index": authIndex})
	assertNoSecretsInBody(h.t, "quota", raw, "sk-amr-quota", "ck-quota", "codex-secret")
	var payload quotaPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		h.t.Fatalf("decode quota: %v (%s)", err, raw)
	}
	return status, payload, string(raw)
}

func TestQuotaThroughCPA(t *testing.T) {
	gw, api := newModelGateway(t), newAccountAPI(t)
	h := startTestHost(t, hostOptions{modelGW: gw, accountAPI: api, authFiles: map[string][]byte{
		"signed-in.json": []byte(`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-quota","control_key":"ck-quota","workspace_id":"ws-personal"}`),
		"key-only.json":  keyAuthFile("sk-amr-quota-only", ""),
		"codex.json":     []byte(`{"type":"codex","access_token":"codex-secret","refresh_token":"codex-secret","expired":"2099-01-01T00:00:00Z"}`),
	}})
	h.waitFor(20*time.Second, "model", func() (bool, error) { return containsString(h.models(), "od-model-a"), nil })
	signedIn := h.authIndexByName("signed-in.json")

	status, quota, raw := h.quota(signedIn)
	if status != http.StatusOK || quota.Subscription.Plan != "Pro" || len(quota.Summary) != 1 || quota.Summary[0].Value != 12.5 ||
		len(quota.Groups) != 1 || len(quota.Groups[0].Buckets) != 2 {
		t.Fatalf("quota status=%d body=%s", status, raw)
	}
	if five := quota.Groups[0].Buckets[0]; five.Window != "5h" || five.RemainingFraction != 0.9 || five.ResetTime != "2026-01-01T05:00:00Z" {
		t.Fatalf("5h window = %+v", five)
	}

	api.setStatuses(http.StatusOK, http.StatusNotFound, http.StatusOK)
	if status, quota, raw := h.quota(signedIn); status != http.StatusOK || quota.Summary[0].Value != 5 {
		t.Fatalf("snapshot quota status=%d body=%s", status, raw)
	}
	api.setStatuses(http.StatusOK, http.StatusForbidden, http.StatusNotFound)
	if status, _, raw := h.quota(signedIn); status == http.StatusOK || !strings.Contains(raw, "暂时无法获取") {
		t.Fatalf("refused billing status=%d body=%s", status, raw)
	}
	api.setStatuses(http.StatusUnauthorized, http.StatusOK, http.StatusNotFound)
	if status, _, raw := h.quota(signedIn); status == http.StatusOK || !strings.Contains(raw, "请重新登录") {
		t.Fatalf("expired sign-in status=%d body=%s", status, raw)
	}
	// An expired sign-in hides the quota but does not stop model calls.
	if status, raw, _ := h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false)); status != http.StatusOK {
		t.Fatalf("model call status=%d body=%s", status, raw)
	}

	before := len(api.allRequests())
	if status, _, raw := h.quota(h.authIndexByName("key-only.json")); status == http.StatusOK || !strings.Contains(raw, "登录 OpenDesign 后") {
		t.Fatalf("key-only quota status=%d body=%s", status, raw)
	}
	if status, _, raw := h.quota(h.authIndexByName("codex.json")); status == http.StatusOK {
		t.Fatalf("codex quota was answered: %s", raw)
	}
	if len(api.allRequests()) != before {
		t.Fatal("OpenDesign was asked about an account that is not signed in")
	}
	for _, request := range api.allRequests() {
		if request.Authorization != "Bearer ck-quota" {
			t.Fatalf("%s used %q instead of the control key", request.Path, request.Authorization)
		}
	}
}
