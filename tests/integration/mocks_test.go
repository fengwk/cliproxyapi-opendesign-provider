//go:build integration

package integration

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const mockReplyText = "hello-from-mock"

type upstreamRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Authorization string
	ContentType   string
	Body          []byte
	Stream        bool
}

func (r upstreamRequest) bodyMap() map[string]any {
	var out map[string]any
	_ = json.Unmarshal(r.Body, &out)
	return out
}

type modelGateway struct {
	mu       sync.Mutex
	server   *httptest.Server
	models   []string
	requests []upstreamRequest
}

func newModelGateway(t *testing.T) *modelGateway {
	t.Helper()
	g := &modelGateway{models: []string{"od-model-a"}}
	g.server = httptest.NewServer(http.HandlerFunc(g.handle))
	t.Cleanup(g.server.Close)
	return g
}

func (g *modelGateway) URL() string {
	return g.server.URL
}

func (g *modelGateway) setModels(ids ...string) {
	g.mu.Lock()
	g.models = append([]string(nil), ids...)
	g.mu.Unlock()
}

func (g *modelGateway) resetRequests() {
	g.mu.Lock()
	g.requests = nil
	g.mu.Unlock()
}

func (g *modelGateway) allRequests() []upstreamRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]upstreamRequest(nil), g.requests...)
}

func (g *modelGateway) postRequests() []upstreamRequest {
	out := make([]upstreamRequest, 0)
	for _, req := range g.allRequests() {
		if req.Method == http.MethodPost {
			out = append(out, req)
		}
	}
	return out
}

func (g *modelGateway) modelListRequests() []upstreamRequest {
	out := make([]upstreamRequest, 0)
	for _, req := range g.allRequests() {
		if req.Path == "/v1/models" {
			out = append(out, req)
		}
	}
	return out
}

func (g *modelGateway) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var parsed map[string]any
	_ = json.Unmarshal(body, &parsed)
	stream, _ := parsed["stream"].(bool)
	req := upstreamRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"),
		ContentType:   r.Header.Get("Content-Type"),
		Body:          body,
		Stream:        stream,
	}
	g.mu.Lock()
	g.requests = append(g.requests, req)
	models := append([]string(nil), g.models...)
	g.mu.Unlock()

	if !strings.HasPrefix(req.Authorization, "Bearer ") || len(strings.TrimPrefix(req.Authorization, "Bearer ")) == 0 {
		http.Error(w, `{"error":"missing bearer"}`, http.StatusUnauthorized)
		return
	}
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/models":
		if len(models) == 0 { // setModels() without IDs simulates an outage
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		data := make([]map[string]any, 0, len(models))
		for i, id := range models {
			entry := map[string]any{
				"id":                    id,
				"object":                "model",
				"created":               1700000000,
				"owned_by":              "opendesign",
				"context_length":        128000,
				"max_completion_tokens": 4096,
				"input_modalities":      []string{"text", "image"},
				"supports_reasoning":    i == 0,
			}
			data = append(data, entry)
		}
		writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/chat/completions":
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			fmt.Fprintf(w, "data: %s\n\n", `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"od-model-a","choices":[{"index":0,"delta":{"role":"assistant","content":"`+mockReplyText+`"},"finish_reason":null}]}`)
			fmt.Fprintf(w, "data: %s\n\n", `{"id":"chatcmpl-1","object":"chat.completion.chunk","created":1700000000,"model":"od-model-a","choices":[{"index":0,"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":1,"completion_tokens":1,"total_tokens":2}}`)
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":      "chatcmpl-1",
			"object":  "chat.completion",
			"created": 1700000000,
			"model":   "od-model-a",
			"choices": []any{
				map[string]any{"index": 0, "message": map[string]any{"role": "assistant", "content": mockReplyText}, "finish_reason": "stop"},
			},
			"usage": map[string]any{"prompt_tokens": 1, "completion_tokens": 1, "total_tokens": 2},
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/responses":
		item := map[string]any{
			"id":     "msg_1",
			"type":   "message",
			"status": "completed",
			"role":   "assistant",
			"content": []any{
				map[string]any{"type": "output_text", "text": mockReplyText, "annotations": []any{}},
			},
		}
		response := map[string]any{
			"id":         "resp_1",
			"object":     "response",
			"created_at": 1700000000,
			"status":     "completed",
			"model":      "od-model-a",
			"output":     []any{item},
			"usage":      map[string]any{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2},
		}
		if !stream {
			writeJSON(w, http.StatusOK, response)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		writeSSE(w, "response.created", map[string]any{
			"type":     "response.created",
			"response": map[string]any{"id": "resp_1", "object": "response", "status": "in_progress", "model": "od-model-a", "output": []any{}},
		})
		writeSSE(w, "response.output_item.done", map[string]any{
			"type":         "response.output_item.done",
			"output_index": 0,
			"item":         item,
		})
		writeSSE(w, "response.completed", map[string]any{
			"type":     "response.completed",
			"response": response,
		})
	case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
		if stream {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			writeSSE(w, "message_start", map[string]any{
				"type": "message_start",
				"message": map[string]any{
					"id": "msg_1", "type": "message", "role": "assistant", "model": "od-model-a",
					"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
					"usage": map[string]any{"input_tokens": 1, "output_tokens": 0},
				},
			})
			writeSSE(w, "content_block_start", map[string]any{
				"type": "content_block_start", "index": 0,
				"content_block": map[string]any{"type": "text", "text": ""},
			})
			writeSSE(w, "content_block_delta", map[string]any{
				"type": "content_block_delta", "index": 0,
				"delta": map[string]any{"type": "text_delta", "text": mockReplyText},
			})
			writeSSE(w, "content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
			writeSSE(w, "message_delta", map[string]any{
				"type":  "message_delta",
				"delta": map[string]any{"stop_reason": "end_turn", "stop_sequence": nil},
				"usage": map[string]any{"output_tokens": 1},
			})
			writeSSE(w, "message_stop", map[string]any{"type": "message_stop"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"id":            "msg_1",
			"type":          "message",
			"role":          "assistant",
			"model":         "od-model-a",
			"content":       []any{map[string]any{"type": "text", "text": mockReplyText}},
			"stop_reason":   "end_turn",
			"stop_sequence": nil,
			"usage":         map[string]any{"input_tokens": 1, "output_tokens": 1},
		})
	default:
		http.Error(w, `{"error":"unexpected upstream path"}`, http.StatusNotFound)
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeSSE(w http.ResponseWriter, event string, payload any) {
	raw, _ := json.Marshal(payload)
	fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, raw)
}

type apiRequest struct {
	Method        string
	Path          string
	RawQuery      string
	Authorization string
	Body          []byte
}

func (r apiRequest) bodyMap() map[string]any {
	var out map[string]any
	_ = json.Unmarshal(r.Body, &out)
	return out
}

type accountAPI struct {
	mu                sync.Mutex
	server            *httptest.Server
	requests          []apiRequest
	events            []string
	tokenStatuses     []string
	tokenCalls        int
	deviceCalls       int
	completeCalls     int
	cancelCalls       int
	logoutCalls       int
	logoutAuth        []string
	workspacesStatus  int
	workspaceSequence []int
	fundingStatus     int
	snapshotStatus    int
	runtimeKey        string
	controlKey        string
	controlKeyID      string
	userID            string
	userEmail         string
	userName          string
	completeHook      func() bool
	completeSawAuth   bool
}

func newAccountAPI(t *testing.T) *accountAPI {
	t.Helper()
	a := &accountAPI{
		workspacesStatus: http.StatusOK,
		fundingStatus:    http.StatusOK,
		snapshotStatus:   http.StatusNotFound,
		runtimeKey:       "sk-amr-runtime-1",
		controlKey:       "ck-control-1",
		controlKeyID:     "ckid-1",
		userID:           "user-1",
		userEmail:        "user@example.com",
		userName:         "User One",
	}
	a.server = httptest.NewServer(http.HandlerFunc(a.handle))
	t.Cleanup(a.server.Close)
	return a
}

func (a *accountAPI) URL() string {
	return a.server.URL
}

func (a *accountAPI) setApproved(runtimeKey, controlKey, controlKeyID, userID, email, name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.runtimeKey = runtimeKey
	a.controlKey = controlKey
	a.controlKeyID = controlKeyID
	a.userID = userID
	a.userEmail = email
	a.userName = name
}

func (a *accountAPI) setTokenStatuses(statuses ...string) {
	a.mu.Lock()
	a.tokenStatuses = append([]string(nil), statuses...)
	a.mu.Unlock()
}

func (a *accountAPI) setStatuses(workspaces, funding, snapshot int) {
	a.mu.Lock()
	a.workspacesStatus = workspaces
	a.workspaceSequence = nil
	a.fundingStatus = funding
	a.snapshotStatus = snapshot
	a.mu.Unlock()
}

func (a *accountAPI) setWorkspaceStatusSequence(statuses ...int) {
	a.mu.Lock()
	a.workspaceSequence = append([]int(nil), statuses...)
	a.mu.Unlock()
}

func (a *accountAPI) setCompleteHook(hook func() bool) {
	a.mu.Lock()
	a.completeHook = hook
	a.mu.Unlock()
}

func (a *accountAPI) allRequests() []apiRequest {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]apiRequest(nil), a.requests...)
}

func (a *accountAPI) eventList() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.events...)
}

func (a *accountAPI) counts() (device, token, complete, cancel, logout int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.deviceCalls, a.tokenCalls, a.completeCalls, a.cancelCalls, a.logoutCalls
}

func (a *accountAPI) sawAuthorizationContains(part string) bool {
	for _, req := range a.allRequests() {
		if strings.Contains(req.Authorization, part) {
			return true
		}
	}
	return false
}

func (a *accountAPI) handle(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	req := apiRequest{
		Method:        r.Method,
		Path:          r.URL.Path,
		RawQuery:      r.URL.RawQuery,
		Authorization: r.Header.Get("Authorization"),
		Body:          body,
	}
	a.mu.Lock()
	a.requests = append(a.requests, req)
	a.mu.Unlock()

	path := r.URL.Path
	switch {
	case r.Method == http.MethodPost && path == "/api/v1/cli/device-authorizations":
		a.mu.Lock()
		a.deviceCalls++
		a.events = append(a.events, "device")
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"deviceId":            "dev-1",
			"userCode":            "ABCD-1234",
			"deviceSecret":        "device-secret-1",
			"activationUrl":       "https://open-design.ai/device?code=ABCD-1234",
			"pollIntervalSeconds": 1,
			"status":              "pending",
			"expiresAt":           time.Now().Add(10 * time.Minute).UTC().Format(time.RFC3339),
		})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/api/v1/cli/device-authorizations/") && strings.HasSuffix(path, "/token"):
		a.mu.Lock()
		a.tokenCalls++
		status := "approved"
		if len(a.tokenStatuses) > 0 {
			status = a.tokenStatuses[0]
			a.tokenStatuses = a.tokenStatuses[1:]
		} else if a.tokenCalls == 1 {
			status = "pending"
		}
		a.events = append(a.events, "token:"+status)
		payload := map[string]any{"status": status}
		if status == "approved" {
			payload = map[string]any{
				"status":       "approved",
				"runtimeKey":   a.runtimeKey,
				"controlKey":   a.controlKey,
				"controlKeyId": a.controlKeyID,
				"user": map[string]any{
					"id":    a.userID,
					"email": a.userEmail,
					"name":  a.userName,
				},
				"apiUrl":    "http://" + r.Host,
				"linkUrl":   "http://" + r.Host,
				"expiresAt": "2027-01-01T00:00:00Z",
			}
		}
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, payload)
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/complete"):
		a.mu.Lock()
		a.completeCalls++
		a.events = append(a.events, "complete")
		hook := a.completeHook
		a.mu.Unlock()
		saw := false
		if hook != nil {
			saw = hook()
		}
		a.mu.Lock()
		a.completeSawAuth = saw
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})
	case r.Method == http.MethodPost && strings.HasSuffix(path, "/cancel"):
		a.mu.Lock()
		a.cancelCalls++
		a.events = append(a.events, "cancel")
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})
	case r.Method == http.MethodPost && path == "/api/v1/cli/logout":
		a.mu.Lock()
		a.logoutCalls++
		a.logoutAuth = append(a.logoutAuth, req.Authorization)
		a.events = append(a.events, "logout")
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{})
	case r.Method == http.MethodGet && path == "/api/v1/workspaces":
		a.mu.Lock()
		status := a.workspacesStatus
		if len(a.workspaceSequence) > 0 {
			status = a.workspaceSequence[0]
			a.workspaceSequence = a.workspaceSequence[1:]
		}
		a.mu.Unlock()
		if status != http.StatusOK {
			writeJSON(w, status, map[string]any{"error": "workspaces status"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"items": []any{
			map[string]any{
				"workspaceId": "ws-team", "workspaceName": "Team WS", "workspaceType": "team",
				"workspaceMemberId": "member-team", "role": "owner", "memberStatus": "active", "lifecycleState": "active",
			},
			map[string]any{
				"workspaceId": "ws-personal", "workspaceName": "Personal WS", "workspaceType": "personal",
				"workspaceMemberId": "member-personal", "role": "owner", "memberStatus": "active", "lifecycleState": "active",
			},
		}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/workspaces/") && strings.HasSuffix(path, "/billing/funding-check"):
		workspaceID := workspaceIDFromPath(path, "/billing/funding-check")
		a.mu.Lock()
		status := a.fundingStatus
		a.mu.Unlock()
		if status != http.StatusOK {
			writeJSON(w, status, map[string]any{"error": "funding status"})
			return
		}
		writeJSON(w, http.StatusOK, fundingCheckPayload(workspaceID))
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/workspaces/") && strings.HasSuffix(path, "/billing/snapshot"):
		workspaceID := workspaceIDFromPath(path, "/billing/snapshot")
		a.mu.Lock()
		status := a.snapshotStatus
		a.mu.Unlock()
		if status != http.StatusOK {
			writeJSON(w, status, map[string]any{"error": "snapshot status"})
			return
		}
		writeJSON(w, http.StatusOK, snapshotPayload(workspaceID))
	default:
		http.Error(w, `{"error":"unexpected account API path"}`, http.StatusNotFound)
	}
}

func workspaceIDFromPath(path, suffix string) string {
	trimmed := strings.TrimSuffix(path, suffix)
	trimmed = strings.TrimPrefix(trimmed, "/api/v1/workspaces/")
	return strings.TrimSpace(trimmed)
}

func fundingCheckPayload(workspaceID string) map[string]any {
	return map[string]any{
		"schemaVersion":     1,
		"workspaceId":       workspaceID,
		"workspaceMemberId": "member-" + strings.TrimPrefix(workspaceID, "ws-"),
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

func snapshotPayload(workspaceID string) map[string]any {
	return map[string]any{
		"schemaVersion": 1,
		"workspaceId":   workspaceID,
		"billing":       map[string]any{"planId": "pro"},
		"wallet":        map[string]any{"balanceUsd": "5.00"},
		"designPlanWindows": []map[string]any{
			{"kind": "5h", "remainingCredits": "1", "limitCredits": "2", "resetsAt": "2026-01-01T05:00:00Z"},
			{"kind": "7d", "remainingCredits": "3", "limitCredits": "4", "resetsAt": "2026-01-08T00:00:00Z"},
		},
	}
}
