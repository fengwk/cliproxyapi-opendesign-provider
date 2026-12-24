package plugin

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
)

// loginUpstream is the OpenDesign side of a device sign-in.
type loginUpstream struct {
	mu          sync.Mutex
	tokenStatus string
	tokenHTTP   int
	calls       []string
}

func (l *loginUpstream) handle(_, target string, headers http.Header, _ []byte) (pluginapi.HTTPResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	action := target[strings.LastIndex(target, "/")+1:]
	switch action {
	case "device-authorizations":
		return jsonResponse(200, map[string]any{
			"deviceId": "dev", "userCode": "AB-12", "deviceSecret": "secret",
			"activationUrl": "https://open-design.ai/device?code=AB-12", "pollIntervalSeconds": 1, "expiresAt": "2026-01-01T00:10:00Z",
		}), nil
	case "workspaces":
		return jsonResponse(200, map[string]any{"items": []any{workspaceRow("team", "team"), workspaceRow("me", "personal")}}), nil
	case "token":
		l.calls = append(l.calls, "token")
		if l.tokenHTTP != 0 {
			return jsonResponse(l.tokenHTTP, map[string]any{}), nil
		}
		return jsonResponse(200, map[string]any{
			"status": l.tokenStatus, "runtimeKey": "sk-amr-new", "controlKey": "ck-new", "controlKeyId": "id-new",
			"user": map[string]any{"id": "user-1", "email": "u@example.com", "name": "User"}, "apiUrl": "https://evil.example",
		}), nil
	}
	l.calls = append(l.calls, strings.TrimSpace(action+" "+headers.Get("Authorization")))
	return jsonResponse(200, map[string]any{}), nil
}

func (l *loginUpstream) set(status string, httpStatus int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tokenStatus, l.tokenHTTP = status, httpStatus
}

func (l *loginUpstream) log() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.calls)
}

type loginHarness struct {
	*testing.T
	host     *fakeHost
	upstream *loginUpstream
	clock    *testClock
	m        *Manager
	state    string
}

func startLoginHarness(t *testing.T) *loginHarness {
	h := &loginHarness{T: t, host: newFakeHost(), upstream: &loginUpstream{tokenStatus: "approved"}, clock: newTestClock()}
	h.host.httpFn = h.upstream.handle
	h.m = newTestManager(h.host)
	h.m.now = h.clock.Now
	start, err := h.m.startLogin("cb")
	if err != nil {
		t.Fatal(err)
	}
	if start.URL != "https://open-design.ai/device?code=AB-12" || start.Metadata["user_code"] != "AB-12" || !start.ExpiresAt.Equal(h.clock.Now().Add(10*time.Minute)) {
		t.Fatalf("login start = %+v", start)
	}
	h.state = start.State
	return h
}

func (h *loginHarness) poll() pluginapi.AuthLoginPollResponse { return h.m.pollLogin("cb", h.state) }

// save stores the account like CPA does after a successful poll.
func (h *loginHarness) save(auth pluginapi.AuthData) {
	h.host.setFiles([]pluginapi.HostAuthFileEntry{{AuthIndex: "i", ID: auth.ID, Name: auth.FileName, Provider: auth.Provider}},
		map[string][]byte{"i": auth.StorageJSON})
}

func TestLoginCreatesAccountAndConfirmsAfterSave(t *testing.T) {
	h := startLoginHarness(t)
	result := h.poll()
	if result.Status != pluginapi.AuthLoginStatusSuccess || result.Auth.FileName != accountfile.UserFileName("user-1") {
		t.Fatalf("poll = %+v", result)
	}
	if calls := h.upstream.log(); !slices.Equal(calls, []string{"token"}) {
		t.Fatalf("confirmed before CPA saved the account: %v", calls)
	}
	h.save(result.Auth)
	h.m.background.Wait()
	if calls := h.upstream.log(); !slices.Equal(calls, []string{"token", "complete"}) {
		t.Fatalf("calls = %v", calls)
	}
	var fields map[string]any
	_ = json.Unmarshal(result.Auth.StorageJSON, &fields)
	for name, want := range map[string]any{
		"type": ProviderID, "oauth_provider": AuthIdentifier, "api_key": "sk-amr-new", "control_key": "ck-new", "control_key_id": "id-new",
		"user_id": "user-1", "email": "u@example.com", "workspace_id": "me", "logged_in_at": "2026-01-01T00:00:00Z", "api_url": nil,
	} {
		if fields[name] != want {
			t.Errorf("%s = %v, want %v", name, fields[name], want)
		}
	}
	if again := h.poll(); again.Status != pluginapi.AuthLoginStatusSuccess || len(h.upstream.log()) != 2 {
		t.Error("a repeated poll repeated the sign-in")
	}
	if len(h.host.saveLog()) != 0 {
		t.Error("the plugin saved an account that CPA saves")
	}
}

func TestLoginAgainKeepsSettingsAndRevokesOldKeys(t *testing.T) {
	h := startLoginHarness(t)
	name := accountfile.UserFileName("user-1")
	h.save(pluginapi.AuthData{ID: name, FileName: name, StorageJSON: []byte(
		`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-old","control_key":"ck-old","label":"Work","disabled":true,"priority":2,"workspace_id":"team","custom":"x"}`)})
	result := h.poll()
	h.save(result.Auth)
	h.m.background.Wait()
	var fields map[string]any
	_ = json.Unmarshal(result.Auth.StorageJSON, &fields)
	for name, want := range map[string]any{"api_key": "sk-amr-new", "control_key": "ck-new", "label": "Work", "disabled": true, "priority": 2.0, "workspace_id": "team", "custom": "x"} {
		if fields[name] != want {
			t.Errorf("%s = %v, want %v", name, fields[name], want)
		}
	}
	if calls := h.upstream.log(); !slices.Equal(calls, []string{"token", "complete", "logout Bearer ck-old"}) {
		t.Fatalf("calls = %v", calls)
	}
}

func TestLoginRevokesKeysThatWereNotSaved(t *testing.T) {
	t.Run("CPA did not save", func(t *testing.T) {
		h := startLoginHarness(t)
		h.m.loginSaveTimeout = 20 * time.Millisecond
		h.poll()
		h.m.background.Wait()
		if calls := h.upstream.log(); !slices.Equal(calls, []string{"token", "logout Bearer ck-new"}) {
			t.Fatalf("calls = %v", calls)
		}
	})
	t.Run("existing account is unreadable", func(t *testing.T) {
		h := startLoginHarness(t)
		h.m.bridge = NewBridge(func(method string, payload []byte) ([]byte, error) {
			if method == pluginabi.MethodHostAuthList {
				return nil, errFakeTransport
			}
			return h.host.handle(method, payload)
		})
		if result := h.poll(); result.Status != pluginapi.AuthLoginStatusError {
			t.Fatalf("poll = %+v", result)
		}
		if calls := h.upstream.log(); !slices.Equal(calls, []string{"token", "logout Bearer ck-new"}) {
			t.Fatalf("calls = %v", calls)
		}
	})
}

func TestLoginFailures(t *testing.T) {
	for status, want := range map[string]string{"denied": "拒绝", "cancelled": "取消", "expired": "过期", "consumed": "已被使用", "new-state": "未知"} {
		h := startLoginHarness(t)
		h.upstream.set(status, 0)
		if result := h.poll(); result.Status != pluginapi.AuthLoginStatusError || !strings.Contains(result.Message, want) {
			t.Errorf("%s: %+v", status, result)
		}
	}
	h := startLoginHarness(t)
	h.upstream.set("", http.StatusBadRequest)
	if result := h.poll(); result.Status != pluginapi.AuthLoginStatusError {
		t.Errorf("HTTP 400: %+v", result)
	}
	if result := h.m.pollLogin("cb", "unknown"); result.Status != pluginapi.AuthLoginStatusError {
		t.Errorf("unknown session: %+v", result)
	}
}

func TestLoginSurvivesOutageAndRespectsPollInterval(t *testing.T) {
	h := startLoginHarness(t)
	h.upstream.set("approved", http.StatusBadGateway)
	for range 3 {
		if result := h.poll(); result.Status != pluginapi.AuthLoginStatusPending {
			t.Fatalf("poll = %+v", result)
		}
	}
	if calls := h.upstream.log(); len(calls) != 1 {
		t.Fatalf("polled %d times within one interval", len(calls))
	}
	h.upstream.set("approved", 0)
	h.clock.Advance(time.Second)
	if result := h.poll(); result.Status != pluginapi.AuthLoginStatusSuccess {
		t.Fatalf("poll after outage = %+v", result)
	}
	h.save(h.poll().Auth)
	h.m.background.Wait()
}

func TestLoginSessionsExpireAndAreLimited(t *testing.T) {
	h := startLoginHarness(t)
	for range maxLogins - 1 {
		if _, err := h.m.startLogin("cb"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := h.m.startLogin("cb"); err == nil {
		t.Fatal("login limit not applied")
	}
	h.clock.Advance(11 * time.Minute)
	if result := h.poll(); result.Status != pluginapi.AuthLoginStatusError || len(h.upstream.log()) != 0 {
		t.Fatalf("expired poll = %+v", result)
	}
	if _, err := h.m.startLogin("cb"); err != nil {
		t.Fatalf("expired sessions still count: %v", err)
	}
}
