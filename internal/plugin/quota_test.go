package plugin

import (
	"encoding/json"
	"math/big"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	testRuntimeKey = "sk-amr-runtime-secret"
	testControlKey = "ck-control-secret"
)

func validFundingPayload(workspaceID string) map[string]any {
	return map[string]any{
		"schemaVersion":     1,
		"workspaceId":       workspaceID,
		"workspaceMemberId": "member-1",
		"modelId":           nil,
		"generatedAt":       "2026-01-01T00:00:00Z",
		"balanceUsd":        "12.50",
		"funding":           "coding_plan",
		"codingPlan": map[string]any{
			"workspaceId": workspaceID,
			"generatedAt": "2026-01-01T00:00:00Z",
			"eligible":    true,
			"tier":        "pro",
			"windows": []map[string]any{
				{
					"policyId":         "p5",
					"durationSeconds":  18000,
					"resetMode":        "anchored_recurring",
					"usedCredits":      "10",
					"remainingCredits": "90",
					"limitCredits":     "100",
					"windowStart":      "2026-01-01T00:00:00Z",
					"resetsAt":         "2026-01-01T05:00:00Z",
				},
				{
					"policyId":         "p7",
					"durationSeconds":  604800,
					"resetMode":        "anchored_recurring",
					"usedCredits":      "200",
					"remainingCredits": "800",
					"limitCredits":     "1000",
					"windowStart":      "2026-01-01T00:00:00Z",
					"resetsAt":         "2026-01-08T00:00:00Z",
				},
			},
		},
	}
}

func workspaceItem(id, name, kind, status, lifecycle string) map[string]any {
	return map[string]any{
		"workspaceId":       id,
		"workspaceName":     name,
		"workspaceType":     kind,
		"workspaceMemberId": "member-" + id,
		"role":              "owner",
		"memberStatus":      status,
		"lifecycleState":    lifecycle,
	}
}

func testQuotaIdentity(workspaceID string) quotaIdentity {
	raw, _ := json.Marshal(map[string]any{
		"type":           AuthIdentifier,
		"oauth_provider": AuthIdentifier,
		"mode":           modeChat,
		"api_key":        testRuntimeKey,
		"control_key":    testControlKey,
		"workspace_id":   workspaceID,
	})
	return quotaIdentity{
		AuthID:        "opendesign-test.json",
		FileName:      "opendesign-test.json",
		Provider:      ProviderID,
		StorageJSON:   raw,
		ControlKey:    testControlKey,
		AccountAPIURL: DefaultAccountAPIURL,
		WorkspaceID:   workspaceID,
	}
}

type capturedQuotaRequest struct {
	method          string
	url             string
	authorization   string
	workspaceHeader string
}

type quotaMock struct {
	mu             sync.Mutex
	workspaces     func(call int) (int, any)
	funding        func(call int) (int, any)
	snapshot       func(call int) (int, any)
	workspaceCalls int
	fundingCalls   int
	snapshotCalls  int
	requests       []capturedQuotaRequest
}

func (q *quotaMock) handler(method, target string, headers http.Header, _ []byte) (pluginapi.HTTPResponse, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.requests = append(q.requests, capturedQuotaRequest{
		method:          method,
		url:             target,
		authorization:   headers.Get("Authorization"),
		workspaceHeader: headers.Get("x-vela-workspace-id"),
	})
	var status int
	var body any
	switch {
	case strings.HasSuffix(target, "/api/v1/workspaces"):
		q.workspaceCalls++
		if q.workspaces == nil {
			status, body = http.StatusOK, map[string]any{"items": []any{workspaceItem("ws-personal", "Personal", "personal", "active", "active")}}
		} else {
			status, body = q.workspaces(q.workspaceCalls)
		}
	case strings.HasSuffix(target, "/billing/funding-check"):
		q.fundingCalls++
		if q.funding == nil {
			status, body = http.StatusOK, validFundingPayload("ws-personal")
		} else {
			status, body = q.funding(q.fundingCalls)
		}
	case strings.HasSuffix(target, "/billing/snapshot"):
		q.snapshotCalls++
		if q.snapshot == nil {
			status, body = http.StatusNotFound, map[string]any{"error": "not found"}
		} else {
			status, body = q.snapshot(q.snapshotCalls)
		}
	default:
		status, body = http.StatusNotFound, map[string]any{"error": "not found"}
	}
	if body == nil {
		return pluginapi.HTTPResponse{StatusCode: status}, nil
	}
	return jsonResponse(status, body), nil
}

func (q *quotaMock) requestCount() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.requests)
}

func (q *quotaMock) calls() (workspaces, funding, snapshot int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.workspaceCalls, q.fundingCalls, q.snapshotCalls
}

func newQuotaTestManager(t *testing.T, mock *quotaMock) (*Manager, *fakeHost) {
	t.Helper()
	host := newFakeHost()
	host.httpFn = mock.handler
	m := newTestManager(host)
	return m, host
}

func assertControlKeyOnly(t *testing.T, requests []capturedQuotaRequest) {
	t.Helper()
	if len(requests) == 0 {
		t.Fatal("expected at least one account API request")
	}
	for _, req := range requests {
		if req.authorization != "Bearer "+testControlKey {
			t.Fatalf("request %s %s used Authorization %q, want Bearer control key", req.method, req.url, req.authorization)
		}
		if strings.Contains(req.authorization, testRuntimeKey) {
			t.Fatalf("billing request used runtime api key: %s", req.url)
		}
	}
}

func TestQuotaFundingCheckPrimaryAndCache(t *testing.T) {
	mock := &quotaMock{
		workspaces: func(int) (int, any) {
			return http.StatusOK, map[string]any{"items": []any{
				workspaceItem("ws-team", "Team WS", "team", "active", "active"),
				workspaceItem("ws-personal", "Personal WS", "personal", "active", "active"),
			}}
		},
		funding: func(int) (int, any) {
			return http.StatusOK, validFundingPayload("ws-team")
		},
	}
	m, host := newQuotaTestManager(t, mock)
	id := testQuotaIdentity("ws-team")
	now := newTestClock()
	m.now = now.Now

	result := m.fetchQuotaResult("cb", id, false)
	if result.ErrorCode != "" || !result.HasValue || result.Stale {
		t.Fatalf("unexpected quota result: %+v", result)
	}
	if result.WorkspaceID != "ws-team" || result.WorkspaceName != "Team WS" {
		t.Fatalf("workspace = %q %q, want ws-team Team WS", result.WorkspaceID, result.WorkspaceName)
	}
	resp := result.Response
	if resp.Subscription == nil || resp.Subscription.Plan != "Pro" {
		t.Fatalf("subscription = %+v, want Pro", resp.Subscription)
	}
	if len(resp.Summary) != 1 || resp.Summary[0].Key != "balance" || resp.Summary[0].Value != 12.5 || resp.Summary[0].Format != "currency" {
		t.Fatalf("summary = %+v, want balance 12.5 USD", resp.Summary)
	}
	if len(resp.Groups) != 1 || len(resp.Groups[0].Buckets) != 2 {
		t.Fatalf("groups = %+v, want two buckets", resp.Groups)
	}
	if b := resp.Groups[0].Buckets[0]; b.Window != "5h" || b.RemainingFraction != 0.9 || b.ResetTime != "2026-01-01T05:00:00Z" {
		t.Fatalf("5h bucket = %+v", b)
	}
	if b := resp.Groups[0].Buckets[1]; b.Window != "7d" || b.RemainingFraction != 0.8 || b.ResetTime != "2026-01-08T00:00:00Z" {
		t.Fatalf("7d bucket = %+v", b)
	}
	assertControlKeyOnly(t, mock.requests)
	for _, req := range mock.requests {
		if strings.HasSuffix(req.url, "/billing/funding-check") {
			if req.workspaceHeader != "ws-team" {
				t.Fatalf("funding-check workspace header = %q, want ws-team", req.workspaceHeader)
			}
		}
	}

	// Second call inside the 30s cache window must not hit the account API.
	before := mock.requestCount()
	result = m.fetchQuotaResult("cb", id, false)
	if result.ErrorCode != "" || !result.HasValue {
		t.Fatalf("cached result = %+v", result)
	}
	if mock.requestCount() != before {
		t.Fatalf("cache miss: requests %d -> %d", before, mock.requestCount())
	}
	// Force bypasses the cache.
	_ = m.fetchQuotaResult("cb", id, true)
	if mock.requestCount() == before {
		t.Fatal("force refresh did not call upstream")
	}
	if len(host.saveLog()) != 0 {
		t.Fatal("quota fetch must never modify auth files")
	}
}

type testClock struct {
	mu      sync.Mutex
	nowTime time.Time
}

func newTestClock() *testClock {
	return &testClock{nowTime: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nowTime
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.nowTime = c.nowTime.Add(d)
	c.mu.Unlock()
}

func TestQuotaBillingAuthErrorsDecideWithOneWorkspacesProbe(t *testing.T) {
	t.Run("billing 401 and workspace 401 expires", func(t *testing.T) {
		mock := &quotaMock{
			workspaces: func(call int) (int, any) {
				if call == 1 {
					return http.StatusOK, map[string]any{"items": []any{workspaceItem("ws-personal", "Personal", "personal", "active", "active")}}
				}
				return http.StatusUnauthorized, map[string]any{"error": "unauthorized"}
			},
			funding: func(int) (int, any) { return http.StatusUnauthorized, map[string]any{"error": "unauthorized"} },
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrSignInExpired {
			t.Fatalf("error code = %q, want %q", result.ErrorCode, quotaErrSignInExpired)
		}
		ws, funding, _ := mock.calls()
		if ws != 2 || funding != 1 {
			t.Fatalf("workspaces=%d funding=%d, want 2 and 1 (one decision probe)", ws, funding)
		}
	})

	t.Run("billing 403 and workspace 403 are inconclusive", func(t *testing.T) {
		mock := &quotaMock{
			workspaces: func(call int) (int, any) {
				if call == 1 {
					return http.StatusOK, map[string]any{"items": []any{workspaceItem("ws-personal", "Personal", "personal", "active", "active")}}
				}
				return http.StatusForbidden, map[string]any{"error": "forbidden"}
			},
			funding: func(int) (int, any) { return http.StatusForbidden, map[string]any{"error": "forbidden"} },
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrTemporarilyUnavail {
			t.Fatalf("error code = %q, want %q", result.ErrorCode, quotaErrTemporarilyUnavail)
		}
		ws, _, _ := mock.calls()
		if ws != 2 {
			t.Fatalf("workspaces=%d, want 2", ws)
		}
	})

	t.Run("billing 403 with valid workspace is temporary and keeps stale last good", func(t *testing.T) {
		fundingStatus := http.StatusOK
		mock := &quotaMock{
			funding: func(int) (int, any) {
				if fundingStatus == http.StatusOK {
					return http.StatusOK, validFundingPayload("ws-personal")
				}
				return fundingStatus, map[string]any{"error": "internal"}
			},
		}
		m, _ := newQuotaTestManager(t, mock)
		id := testQuotaIdentity("")
		first := m.fetchQuotaResult("cb", id, false)
		if first.ErrorCode != "" || !first.HasValue || first.Stale {
			t.Fatalf("first fetch = %+v", first)
		}
		fundingStatus = http.StatusForbidden
		beforeWS, _, _ := mock.calls()
		second := m.fetchQuotaResult("cb", id, true)
		if second.ErrorCode != quotaErrTemporarilyUnavail {
			t.Fatalf("error code = %q, want %q", second.ErrorCode, quotaErrTemporarilyUnavail)
		}
		if !second.HasValue || !second.Stale {
			t.Fatalf("stale last good not kept: %+v", second)
		}
		if second.Response.Subscription == nil || second.Response.Subscription.Plan != "Pro" {
			t.Fatalf("last good response lost: %+v", second.Response)
		}
		afterWS, afterFunding, _ := mock.calls()
		// One initial directory read plus exactly one probe call.
		if afterWS-beforeWS != 2 {
			t.Fatalf("workspace calls = %d, want 2 (initial + one probe)", afterWS-beforeWS)
		}
		if afterFunding != 2 {
			t.Fatalf("funding calls = %d, want 2", afterFunding)
		}
	})

	t.Run("billing 401 with workspace 500 is temporary not expired", func(t *testing.T) {
		mock := &quotaMock{
			workspaces: func(call int) (int, any) {
				if call == 1 {
					return http.StatusOK, map[string]any{"items": []any{workspaceItem("ws-personal", "Personal", "personal", "active", "active")}}
				}
				return http.StatusInternalServerError, map[string]any{"error": "boom"}
			},
			funding: func(int) (int, any) { return http.StatusUnauthorized, map[string]any{"error": "unauthorized"} },
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrTemporarilyUnavail {
			t.Fatalf("error code = %q, want %q", result.ErrorCode, quotaErrTemporarilyUnavail)
		}
	})

	t.Run("billing 500 does not probe workspaces", func(t *testing.T) {
		mock := &quotaMock{
			funding: func(int) (int, any) { return http.StatusInternalServerError, map[string]any{"error": "boom"} },
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrTemporarilyUnavail {
			t.Fatalf("error code = %q, want %q", result.ErrorCode, quotaErrTemporarilyUnavail)
		}
		ws, funding, _ := mock.calls()
		if ws != 1 || funding != 1 {
			t.Fatalf("workspaces=%d funding=%d, want 1 and 1", ws, funding)
		}
	})

	t.Run("workspace directory only 401 confirms expiration", func(t *testing.T) {
		for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
			mock := &quotaMock{
				workspaces: func(int) (int, any) { return status, map[string]any{"error": "denied"} },
			}
			m, _ := newQuotaTestManager(t, mock)
			result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
			want := quotaErrTemporarilyUnavail
			if status == http.StatusUnauthorized {
				want = quotaErrSignInExpired
			}
			if result.ErrorCode != want {
				t.Fatalf("status %d: error code = %q, want %q", status, result.ErrorCode, want)
			}
			_, funding, _ := mock.calls()
			if funding != 0 {
				t.Fatalf("status %d: funding-check called %d times, want 0", status, funding)
			}
		}
	})
}

func TestQuotaFundingCheckValidation(t *testing.T) {
	invalid := map[string]map[string]any{
		"missing schema": {
			"workspaceId": "ws", "workspaceMemberId": "m",
		},
		"wrong schema": {
			"schemaVersion": 2, "workspaceId": "ws", "workspaceMemberId": "m",
		},
		"workspace mismatch": {
			"schemaVersion": 1, "workspaceId": "other", "workspaceMemberId": "m",
		},
		"missing member": {
			"schemaVersion": 1, "workspaceId": "ws",
		},
		"invalid balance": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m", "balanceUsd": "abc",
		},
		"plan workspace mismatch": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "other", "tier": "pro", "windows": []any{}},
		},
		"invalid tier": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "tier": "enterprise", "windows": []any{}},
		},
		"zero limit": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "windows": []any{
				map[string]any{"durationSeconds": 18000, "usedCredits": "0", "remainingCredits": "0", "limitCredits": "0"},
			}},
		},
		"remaining above limit": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "windows": []any{
				map[string]any{"durationSeconds": 18000, "usedCredits": "0", "remainingCredits": "101", "limitCredits": "100"},
			}},
		},
		"non-integer remaining": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "windows": []any{
				map[string]any{"durationSeconds": 18000, "usedCredits": "0", "remainingCredits": "1.5", "limitCredits": "100"},
			}},
		},
		"negative used": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "windows": []any{
				map[string]any{"durationSeconds": 18000, "usedCredits": "-1", "remainingCredits": "1", "limitCredits": "100"},
			}},
		},
		"missing duration": {
			"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
			"codingPlan": map[string]any{"workspaceId": "ws", "windows": []any{
				map[string]any{"usedCredits": "0", "remainingCredits": "1", "limitCredits": "100"},
			}},
		},
	}
	for name, payload := range invalid {
		raw, _ := json.Marshal(payload)
		if _, err := parseFundingCheckResponse(raw, "ws"); err == nil {
			t.Errorf("%s: expected validation error", name)
		}
	}

	// Credits beyond float64 precision must keep their exact ratio.
	precise := map[string]any{
		"schemaVersion":     1,
		"workspaceId":       "ws",
		"workspaceMemberId": "m",
		"balanceUsd":        "0.00",
		"codingPlan": map[string]any{
			"workspaceId": "ws",
			"windows": []any{
				map[string]any{
					"durationSeconds":  18000,
					"usedCredits":      "1",
					"remainingCredits": "9007199254740992", // 2^53
					"limitCredits":     "9007199254740993", // 2^53 + 1
				},
			},
		},
	}
	raw, _ := json.Marshal(precise)
	response, err := parseFundingCheckResponse(raw, "ws")
	if err != nil {
		t.Fatalf("precise credits rejected: %v", err)
	}
	if len(response.Groups) != 1 || len(response.Groups[0].Buckets) != 1 {
		t.Fatalf("precise buckets = %+v", response.Groups)
	}
	remaining, _ := new(big.Int).SetString("9007199254740992", 10)
	limit, _ := new(big.Int).SetString("9007199254740993", 10)
	expected, _ := new(big.Rat).SetFrac(remaining, limit).Float64()
	got := response.Groups[0].Buckets[0].RemainingFraction
	if got != expected || got == 1 {
		t.Fatalf("fraction = %v, want exact %v (not rounded to 1)", got, expected)
	}

	// remaining > limit must be rejected even when both collapse in float64.
	precise["codingPlan"].(map[string]any)["windows"] = []any{
		map[string]any{
			"durationSeconds":  18000,
			"usedCredits":      "0",
			"remainingCredits": "9007199254740993",
			"limitCredits":     "9007199254740992",
		},
	}
	raw, _ = json.Marshal(precise)
	if _, err := parseFundingCheckResponse(raw, "ws"); err == nil {
		t.Fatal("remaining > limit at >2^53 precision was accepted")
	}

	// Missing optional data is unknown, never 0% or 100%.
	raw, _ = json.Marshal(map[string]any{"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m"})
	response, err = parseFundingCheckResponse(raw, "ws")
	if err != nil {
		t.Fatalf("minimal valid payload rejected: %v", err)
	}
	if response.Subscription != nil || len(response.Summary) != 0 || len(response.Groups) != 0 {
		t.Fatalf("missing data fabricated quota: %+v", response)
	}

	// Unknown window durations are ignored (unknown), not defaulted.
	raw, _ = json.Marshal(map[string]any{
		"schemaVersion": 1, "workspaceId": "ws", "workspaceMemberId": "m",
		"codingPlan": map[string]any{"workspaceId": "ws", "tier": nil, "windows": []any{
			map[string]any{"durationSeconds": 3600, "usedCredits": "0", "remainingCredits": "5", "limitCredits": "10"},
		}},
	})
	response, err = parseFundingCheckResponse(raw, "ws")
	if err != nil {
		t.Fatalf("unknown duration rejected: %v", err)
	}
	if response.Subscription != nil || len(response.Groups) != 0 {
		t.Fatalf("unknown duration fabricated quota: %+v", response)
	}
}

func TestQuotaFundingCheck404FallsBackToSnapshot(t *testing.T) {
	t.Run("404 falls back to snapshot windows and wallet", func(t *testing.T) {
		mock := &quotaMock{
			funding: func(int) (int, any) { return http.StatusNotFound, map[string]any{"error": "not found"} },
			snapshot: func(int) (int, any) {
				return http.StatusOK, map[string]any{
					"schemaVersion": 1,
					"workspaceId":   "ws-personal",
					"billing":       map[string]any{"planId": "pro"},
					"wallet":        map[string]any{"balanceUsd": "5.00"},
					"designPlanWindows": []map[string]any{
						{"kind": "5h", "remainingCredits": "1", "limitCredits": "2", "resetsAt": "2026-01-01T05:00:00Z"},
						{"kind": "7d", "remainingCredits": "3", "limitCredits": "4", "resetsAt": nil},
					},
				}
			},
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != "" || !result.HasValue {
			t.Fatalf("snapshot fallback failed: %+v", result)
		}
		_, funding, snapshot := mock.calls()
		if funding != 1 || snapshot != 1 {
			t.Fatalf("funding=%d snapshot=%d, want 1 and 1", funding, snapshot)
		}
		resp := result.Response
		if resp.Subscription == nil || resp.Subscription.Plan != "Pro" {
			t.Fatalf("plan = %+v, want Pro", resp.Subscription)
		}
		if len(resp.Summary) != 1 || resp.Summary[0].Value != 5 {
			t.Fatalf("summary = %+v, want 5 USD", resp.Summary)
		}
		if len(resp.Groups) != 1 || len(resp.Groups[0].Buckets) != 2 {
			t.Fatalf("groups = %+v", resp.Groups)
		}
		if b := resp.Groups[0].Buckets[0]; b.Window != "5h" || b.RemainingFraction != 0.5 || b.ResetTime != "2026-01-01T05:00:00Z" {
			t.Fatalf("5h bucket = %+v", b)
		}
		if b := resp.Groups[0].Buckets[1]; b.Window != "7d" || b.RemainingFraction != 0.75 || b.ResetTime != "" {
			t.Fatalf("7d bucket = %+v", b)
		}
		assertControlKeyOnly(t, mock.requests)
	})

	t.Run("missing snapshot fields stay unknown", func(t *testing.T) {
		mock := &quotaMock{
			funding: func(int) (int, any) { return http.StatusNotFound, map[string]any{} },
			snapshot: func(int) (int, any) {
				return http.StatusOK, map[string]any{"schemaVersion": 1, "workspaceId": "ws-personal"}
			},
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != "" || !result.HasValue {
			t.Fatalf("partial snapshot = %+v", result)
		}
		resp := result.Response
		if resp.Subscription != nil || len(resp.Summary) != 0 || len(resp.Groups) != 0 {
			t.Fatalf("missing snapshot data fabricated values: %+v", resp)
		}
	})

	t.Run("invalid snapshot windows are unknown while wallet is kept", func(t *testing.T) {
		mock := &quotaMock{
			funding: func(int) (int, any) { return http.StatusNotFound, map[string]any{} },
			snapshot: func(int) (int, any) {
				return http.StatusOK, map[string]any{
					"schemaVersion": 1,
					"workspaceId":   "ws-personal",
					"wallet":        map[string]any{"balanceUsd": "2.00"},
					"designPlanWindows": []map[string]any{
						{"kind": "5h", "remainingCredits": "5", "limitCredits": "4"},
					},
				}
			},
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != "" || !result.HasValue {
			t.Fatalf("snapshot result = %+v", result)
		}
		if len(result.Response.Groups) != 0 {
			t.Fatalf("invalid windows produced buckets: %+v", result.Response.Groups)
		}
		if len(result.Response.Summary) != 1 || result.Response.Summary[0].Value != 2 {
			t.Fatalf("wallet lost: %+v", result.Response.Summary)
		}
	})

	t.Run("funding 500 does not fall back", func(t *testing.T) {
		mock := &quotaMock{
			funding: func(int) (int, any) { return http.StatusInternalServerError, map[string]any{} },
			snapshot: func(int) (int, any) {
				return http.StatusOK, map[string]any{"schemaVersion": 1, "workspaceId": "ws-personal"}
			},
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrTemporarilyUnavail {
			t.Fatalf("error = %q, want temporary", result.ErrorCode)
		}
		_, _, snapshot := mock.calls()
		if snapshot != 0 {
			t.Fatalf("snapshot called %d times on funding 500", snapshot)
		}
	})

	t.Run("snapshot auth rejection probes workspaces once", func(t *testing.T) {
		mock := &quotaMock{
			workspaces: func(call int) (int, any) {
				if call == 1 {
					return http.StatusOK, map[string]any{"items": []any{workspaceItem("ws-personal", "Personal", "personal", "active", "active")}}
				}
				return http.StatusUnauthorized, map[string]any{"error": "denied"}
			},
			funding:  func(int) (int, any) { return http.StatusNotFound, map[string]any{} },
			snapshot: func(int) (int, any) { return http.StatusForbidden, map[string]any{"error": "forbidden"} },
		}
		m, _ := newQuotaTestManager(t, mock)
		result := m.fetchQuotaResult("cb", testQuotaIdentity(""), false)
		if result.ErrorCode != quotaErrSignInExpired {
			t.Fatalf("error = %q, want expired", result.ErrorCode)
		}
		ws, _, snapshot := mock.calls()
		if ws != 2 || snapshot != 1 {
			t.Fatalf("workspaces=%d snapshot=%d, want 2 and 1", ws, snapshot)
		}
	})
}

func TestQuotaFetchRefusesForeignAuthAndAdvertisesOnlyChatProvider(t *testing.T) {
	mock := &quotaMock{}
	m, host := newQuotaTestManager(t, mock)
	rawCodex, _ := json.Marshal(map[string]any{
		"type": "codex", "access_token": "real-codex-token", "refresh_token": "real-codex-refresh",
	})
	req := rpcQuotaRequest{
		QuotaFetchRequest: pluginapi.QuotaFetchRequest{
			AuthID:      "real-codex.json",
			Provider:    "codex",
			StorageJSON: rawCodex,
			Metadata:    map[string]any{"type": "codex"},
			Attributes:  map[string]string{"base_url": "https://chatgpt.com/backend-api/codex"},
		},
	}
	if _, err := m.fetchQuota(req); err == nil {
		t.Fatal("foreign codex auth was accepted by FetchQuota")
	} else if pe, ok := err.(*PluginError); !ok || pe.Code != quotaErrUnsupportedAuth {
		t.Fatalf("foreign auth error = %#v, want %s", err, quotaErrUnsupportedAuth)
	}
	if mock.requestCount() != 0 {
		t.Fatalf("foreign auth caused %d upstream requests", mock.requestCount())
	}
	if len(host.saveLog()) != 0 {
		t.Fatal("foreign auth fetch modified files")
	}

	desc := quotaDescription()
	if len(desc.SupportedProviders) != 1 || desc.SupportedProviders[0] != ProviderID {
		t.Fatalf("supported providers = %v, want [%s]", desc.SupportedProviders, ProviderID)
	}
	for _, provider := range desc.SupportedProviders {
		if provider == "codex" || provider == "claude" {
			t.Fatalf("quota provider advertises %q", provider)
		}
	}
}

func TestQuotaErrorsAndStaleMarkingThroughFetchQuota(t *testing.T) {
	fundingStatus := http.StatusOK
	mock := &quotaMock{
		funding: func(int) (int, any) {
			if fundingStatus == http.StatusOK {
				return http.StatusOK, validFundingPayload("ws-personal")
			}
			return fundingStatus, map[string]any{}
		},
	}
	m, _ := newQuotaTestManager(t, mock)
	id := testQuotaIdentity("")
	raw := id.StorageJSON
	req := rpcQuotaRequest{QuotaFetchRequest: pluginapi.QuotaFetchRequest{
		AuthID: id.AuthID, Provider: ProviderID, StorageJSON: raw,
		Metadata: map[string]any{"oauth_provider": AuthIdentifier, "mode": modeChat},
	}}
	first, err := m.fetchQuota(req)
	if err != nil {
		t.Fatalf("fetch quota: %v", err)
	}
	if first.Groups == nil || first.Groups[0].Buckets[0].Description != "" {
		t.Fatalf("fresh quota unexpected: %+v", first)
	}
	fundingStatus = http.StatusInternalServerError
	m.now = func() time.Time { return time.Now().Add(time.Minute) }
	stale, err := m.fetchQuota(req)
	if err != nil {
		t.Fatalf("stale fetch returned error: %v", err)
	}
	if len(stale.Groups) != 1 || !strings.Contains(stale.Groups[0].Buckets[0].Description, staleDescription) {
		t.Fatalf("stale quota not marked: %+v", stale.Groups)
	}

	// Without last good, a temporary failure is reported as an error.
	m2, _ := newQuotaTestManager(t, &quotaMock{
		funding: func(int) (int, any) { return http.StatusInternalServerError, map[string]any{} },
	})
	_, err = m2.fetchQuota(req)
	if pe, ok := err.(*PluginError); !ok || pe.Code != quotaErrTemporarilyUnavail {
		t.Fatalf("no-last-good error = %#v, want temporary", err)
	}

	// Sign-in expiry is reported distinctly.
	m3, _ := newQuotaTestManager(t, &quotaMock{
		workspaces: func(int) (int, any) { return http.StatusUnauthorized, map[string]any{} },
	})
	_, err = m3.fetchQuota(req)
	if pe, ok := err.(*PluginError); !ok || pe.Code != quotaErrSignInExpired {
		t.Fatalf("expired error = %#v, want sign_in_expired", err)
	}

	// Not signed in (imported API key only).
	rawKeyOnly, _ := json.Marshal(map[string]any{
		"type": AuthIdentifier, "oauth_provider": AuthIdentifier, "mode": modeChat, "api_key": "sk-amr-only",
	})
	keyReq := rpcQuotaRequest{QuotaFetchRequest: pluginapi.QuotaFetchRequest{
		AuthID: "key.json", Provider: ProviderID, StorageJSON: rawKeyOnly,
		Metadata: map[string]any{"oauth_provider": AuthIdentifier, "mode": modeChat},
	}}
	_, err = m3.fetchQuota(keyReq)
	if pe, ok := err.(*PluginError); !ok || pe.Code != quotaErrNotSignedIn {
		t.Fatalf("key-only error = %#v, want not_signed_in", err)
	}
}

func TestPickWorkspaceOrderAndLifecycleFilter(t *testing.T) {
	items := []velaWorkspace{
		{WorkspaceID: "removed", WorkspaceName: "Removed", WorkspaceType: "personal", WorkspaceMemberID: "m", Role: "owner", MemberStatus: "removed", LifecycleState: "active"},
		{WorkspaceID: "deleted", WorkspaceName: "Deleted", WorkspaceType: "personal", WorkspaceMemberID: "m", Role: "owner", MemberStatus: "active", LifecycleState: "deleted"},
		{WorkspaceID: "team", WorkspaceName: "Team", WorkspaceType: "team", WorkspaceMemberID: "m", Role: "owner", MemberStatus: "active", LifecycleState: "billing_past_due"},
		{WorkspaceID: "personal", WorkspaceName: "Personal", WorkspaceType: "personal", WorkspaceMemberID: "m", Role: "owner", MemberStatus: "active", LifecycleState: "active"},
	}
	if got, ok := pickWorkspace(items, "team"); !ok || got.WorkspaceID != "team" {
		t.Fatalf("preferred workspace = %+v ok=%v, want team", got, ok)
	}
	if got, ok := pickWorkspace(items, ""); !ok || got.WorkspaceID != "personal" {
		t.Fatalf("default workspace = %+v ok=%v, want personal", got, ok)
	}
	if got, ok := pickWorkspace(items, "deleted"); !ok || got.WorkspaceID != "personal" {
		t.Fatalf("deleted preferred workspace = %+v ok=%v, want personal", got, ok)
	}
	if _, ok := pickWorkspace([]velaWorkspace{items[2]}, ""); ok {
		t.Fatal("inactive workspace chosen as new default")
	}
	items[2].LifecycleState = "active"
	if got, ok := pickWorkspace([]velaWorkspace{items[2]}, ""); !ok || got.WorkspaceID != "team" {
		t.Fatalf("first candidate = %+v ok=%v, want team", got, ok)
	}
	if _, ok := pickWorkspace(items[:2], ""); ok {
		t.Fatal("removed/deleted workspaces were selected")
	}
}
