package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const signedInFile = `{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-runtime","control_key":"ck-control"}`

// quotaUpstream answers the n-th workspace request with workspaces[n].
type quotaUpstream struct {
	workspaces    []int
	billing       int
	workspaceHits int
	t             *testing.T
}

func (q *quotaUpstream) handle(_, target string, headers http.Header, _ []byte) (pluginapi.HTTPResponse, error) {
	if got := headers.Get("Authorization"); got != "Bearer ck-control" {
		q.t.Errorf("%s used %q instead of the control key", target, got)
	}
	if strings.HasSuffix(target, "/api/v1/workspaces") {
		status := q.workspaces[q.workspaceHits]
		q.workspaceHits++
		return jsonResponse(status, map[string]any{"items": []any{workspaceRow("ws", "personal")}}), nil
	}
	return jsonResponse(q.billing, map[string]any{
		"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m", "balanceUsd": "12.50",
		"codingPlan": map[string]any{"workspaceId": "ws", "tier": "pro", "windows": []any{
			map[string]any{"durationSeconds": 18000, "remainingCredits": "9", "limitCredits": "10", "resetsAt": "2026-01-01T05:00:00Z"},
		}},
	}), nil
}

func workspaceRow(id, kind string) map[string]any {
	return map[string]any{
		"workspaceId": id, "workspaceName": strings.ToUpper(id), "workspaceType": kind, "workspaceMemberId": "m",
		"role": "owner", "memberStatus": "active", "lifecycleState": "active",
	}
}

func quotaRequest(file string) rpcQuotaRequest {
	return rpcQuotaRequest{QuotaFetchRequest: pluginapi.QuotaFetchRequest{AuthID: "account.json", StorageJSON: []byte(file)}}
}

func TestQuotaMapsBillingToCPA(t *testing.T) {
	upstream := &quotaUpstream{t: t, workspaces: []int{200}, billing: 200}
	host := newFakeHost()
	host.httpFn = upstream.handle
	got, err := newTestManager(host).fetchQuota(quotaRequest(signedInFile))
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(got)
	want, _ := json.Marshal(pluginapi.QuotaFetchResponse{
		Subscription: &pluginapi.QuotaSubscription{Plan: "Pro"},
		Summary:      []pluginapi.QuotaMetric{{Key: "balance", Label: "Balance", Value: 12.5, Unit: "USD", Format: "currency", Currency: "USD"}},
		Groups: []pluginapi.QuotaGroup{{DisplayName: "OpenDesign", Buckets: []pluginapi.QuotaBucket{
			{Window: "5h", RemainingFraction: 0.9, ResetTime: "2026-01-01T05:00:00Z"},
		}}},
	})
	if string(raw) != string(want) {
		t.Fatalf("quota = %s\nwant    %s", raw, want)
	}
}

func TestQuotaErrors(t *testing.T) {
	for _, tc := range []struct {
		name       string
		file       string
		workspaces []int
		billing    int
		want       error
	}{
		{name: "other provider", file: `{"type":"codex","access_token":"x"}`, want: errQuotaUnsupported},
		{name: "key only", file: `{"type":"opendesign","api_key":"sk-amr-runtime"}`, want: errQuotaNotSignedIn},
		{name: "sign-in revoked", file: signedInFile, workspaces: []int{401}, want: errQuotaSignInExpired},
		{name: "saved workspace no longer available", file: strings.TrimSuffix(signedInFile, "}") + `,"workspace_id":"removed"}`, workspaces: []int{200}, want: errQuotaUnavailable},
		{name: "directory forbidden", file: signedInFile, workspaces: []int{403}, want: errQuotaUnavailable},
		{name: "revoked between requests", file: signedInFile, workspaces: []int{200, 401}, billing: 401, want: errQuotaSignInExpired},
		{name: "billing refused, sign-in valid", file: signedInFile, workspaces: []int{200, 200}, billing: 401, want: errQuotaUnavailable},
		{name: "billing outage", file: signedInFile, workspaces: []int{200}, billing: 500, want: errQuotaUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			upstream := &quotaUpstream{t: t, workspaces: tc.workspaces, billing: tc.billing}
			host := newFakeHost()
			host.httpFn = upstream.handle
			if _, err := newTestManager(host).fetchQuota(quotaRequest(tc.file)); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if upstream.workspaceHits != len(tc.workspaces) {
				t.Errorf("workspace requests = %d, want %d", upstream.workspaceHits, len(tc.workspaces))
			}
		})
	}
}
