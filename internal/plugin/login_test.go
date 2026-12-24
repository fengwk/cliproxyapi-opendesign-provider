package plugin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type loginMock struct {
	mu              sync.Mutex
	deviceBodies    []map[string]any
	tokenBodies     []map[string]any
	logoutAuth      []string
	logoutBodies    []map[string]any
	tokenStatus     string
	tokenHTTPStatus int
	tokenExtra      map[string]any
	workspaceItems  []any
	deviceCalls     int
	tokenCalls      int
	completeCalls   int
	cancelCalls     int
	logoutCalls     int
}

func newLoginMock() *loginMock {
	return &loginMock{
		tokenStatus: "pending",
		workspaceItems: []any{
			workspaceItem("ws-team", "Team WS", "team", "active", "active"),
			workspaceItem("ws-personal", "Personal WS", "personal", "active", "active"),
		},
	}
}

func (l *loginMock) handler(method, target string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var decoded map[string]any
	if len(body) > 0 {
		_ = json.Unmarshal(body, &decoded)
	}
	switch {
	case method == http.MethodPost && strings.HasSuffix(target, "/api/v1/cli/device-authorizations"):
		l.deviceCalls++
		l.deviceBodies = append(l.deviceBodies, decoded)
		return jsonResponse(http.StatusOK, map[string]any{
			"deviceId":            "dev-1",
			"userCode":            "ABCD-1234",
			"deviceSecret":        "device-secret-1",
			"activationUrl":       "https://open-design.ai/device?code=ABCD-1234",
			"pollIntervalSeconds": 1,
			"status":              "pending",
			"expiresAt":           "2026-01-01T00:10:00Z",
		}), nil
	case method == http.MethodPost && strings.HasSuffix(target, "/token"):
		l.tokenCalls++
		l.tokenBodies = append(l.tokenBodies, decoded)
		if l.tokenHTTPStatus != 0 {
			return pluginapi.HTTPResponse{StatusCode: l.tokenHTTPStatus}, nil
		}
		payload := map[string]any{"status": l.tokenStatus}
		if l.tokenStatus == velaStatusApproved {
			payload = map[string]any{
				"status":       velaStatusApproved,
				"runtimeKey":   "sk-amr-runtime-new",
				"controlKey":   "ck-control-new",
				"controlKeyId": "ckid-new",
				"user":         map[string]any{"id": "user-1", "email": "u@example.com", "name": "User One"},
				"apiUrl":       "https://amr-api.open-design.ai",
				"linkUrl":      "https://amr-link.open-design.ai",
				"expiresAt":    "2027-01-01T00:00:00Z",
			}
		}
		for key, value := range l.tokenExtra {
			payload[key] = value
		}
		return jsonResponse(http.StatusOK, payload), nil
	case method == http.MethodGet && strings.HasSuffix(target, "/api/v1/workspaces"):
		return jsonResponse(http.StatusOK, map[string]any{"items": l.workspaceItems}), nil
	case method == http.MethodPost && strings.HasSuffix(target, "/complete"):
		l.completeCalls++
		return jsonResponse(http.StatusOK, map[string]any{}), nil
	case method == http.MethodPost && strings.HasSuffix(target, "/cancel"):
		l.cancelCalls++
		return jsonResponse(http.StatusOK, map[string]any{}), nil
	case method == http.MethodPost && strings.HasSuffix(target, "/api/v1/cli/logout"):
		l.logoutCalls++
		l.logoutAuth = append(l.logoutAuth, headers.Get("Authorization"))
		l.logoutBodies = append(l.logoutBodies, decoded)
		return jsonResponse(http.StatusOK, map[string]any{}), nil
	default:
		return pluginapi.HTTPResponse{StatusCode: http.StatusNotFound}, nil
	}
}

func startTestLogin(t *testing.T, m *Manager, mode string) loginView {
	t.Helper()
	view, err := m.startLogin("cb", mode)
	if err != nil {
		t.Fatalf("startLogin: %v", err)
	}
	return view
}

func TestStartLoginDeviceAuthorizationRequest(t *testing.T) {
	mock := newLoginMock()
	host := newFakeHost()
	host.httpFn = mock.handler
	m := newTestManager(host)
	clock := newTestClock()
	m.now = clock.Now

	view := startTestLogin(t, m, modeResponses)
	if view.State != loginStatePending || view.UserCode != "ABCD-1234" ||
		view.ActivationURL != "https://open-design.ai/device?code=ABCD-1234" ||
		view.IntervalSeconds != 1 || view.ExpiresAt != "2026-01-01T00:10:00Z" {
		t.Fatalf("start view = %+v", view)
	}
	if mock.deviceCalls != 1 || len(mock.deviceBodies) != 1 {
		t.Fatalf("device calls = %d", mock.deviceCalls)
	}
	body := mock.deviceBodies[0]
	hostName, _ := body["host"].(string)
	if !strings.HasSuffix(hostName, " (CLIProxyAPI)") {
		t.Fatalf("device host = %q, want '<hostname> (CLIProxyAPI)'", hostName)
	}
	if body["cliVersion"] != velaCLIVersion || body["profile"] != velaProfile {
		t.Fatalf("device body = %+v", body)
	}
	caps, _ := body["capabilities"].(map[string]any)
	if caps["completionReceipt"] != true {
		t.Fatalf("capabilities = %+v", caps)
	}

	// Native login start exposes the same flow through handleLoginStart.
	mock2 := newLoginMock()
	host2 := newFakeHost()
	host2.httpFn = mock2.handler
	m2 := newTestManager(host2)
	encoded, _ := json.Marshal(rpcAuthLoginStartRequest{
		AuthLoginStartRequest: pluginapi.AuthLoginStartRequest{Provider: AuthIdentifier, Metadata: map[string]any{"mode": modeMessages}},
	})
	resp, err := m2.handleLoginStart(encoded)
	if err != nil {
		t.Fatalf("handleLoginStart: %v", err)
	}
	ok, result, _ := decodeTestEnvelope(t, resp)
	if !ok {
		t.Fatalf("login start envelope failed: %s", resp)
	}
	var start pluginapi.AuthLoginStartResponse
	if err := json.Unmarshal(result, &start); err != nil {
		t.Fatalf("decode login start: %v", err)
	}
	if start.Provider != AuthIdentifier || start.URL != "https://open-design.ai/device?code=ABCD-1234" || start.State == "" {
		t.Fatalf("native login start = %+v", start)
	}
	if start.Metadata["user_code"] != "ABCD-1234" || start.Metadata["activation_url"] != start.URL {
		t.Fatalf("native login metadata = %+v", start.Metadata)
	}
	if start.ExpiresAt.IsZero() {
		t.Fatal("native login start missing expiry")
	}

	// Invalid mode is rejected before any HTTP.
	if _, err := m.startLogin("cb", "bogus"); err == nil {
		t.Fatal("invalid login mode accepted")
	}
	if mock.deviceCalls != 1 {
		t.Fatalf("invalid mode triggered device call: %d", mock.deviceCalls)
	}
}

func TestLoginApprovalSavesBeforeCompleteAndReloginPreservesFields(t *testing.T) {
	mock := newLoginMock()
	mock.tokenStatus = velaStatusApproved
	clock := newTestClock()
	fileName := stableUserFileName("user-1")
	existing := map[string]any{
		"type":           AuthIdentifier,
		"oauth_provider": AuthIdentifier,
		"mode":           modeMessages,
		"api_key":        "sk-amr-old-runtime",
		"control_key":    "ck-old",
		"label":          "Work",
		"prefix":         "od/",
		"proxy_url":      "http://127.0.0.1:8080",
		"weight":         5,
		"priority":       2,
		"note":           "keep me",
		"disabled":       true,
		"workspace_id":   "ws-team",
	}
	existingRaw, _ := json.Marshal(existing)
	host := newFakeHost()
	host.httpFn = mock.handler
	host.setFiles([]pluginapi.HostAuthFileEntry{{
		AuthIndex: "idx-1", ID: fileName, Name: fileName, Provider: "claude", Type: "claude",
	}}, map[string][]byte{"idx-1": existingRaw})
	m := newTestManager(host)
	m.now = clock.Now

	view := startTestLogin(t, m, modeResponses)
	result := m.pollLogin("cb", view.ID)
	if result.View.State != loginStateApproved {
		t.Fatalf("poll view = %+v", result.View)
	}
	if result.Auth == nil || result.Auth.Provider != "claude" {
		t.Fatalf("approved auth = %+v", result.Auth)
	}
	saves := host.saveLog()
	if len(saves) != 1 {
		t.Fatalf("saves = %d, want 1", len(saves))
	}
	if saves[0].Name != fileName {
		t.Fatalf("saved file = %q, want %q", saves[0].Name, fileName)
	}
	var saved map[string]any
	if err := json.Unmarshal(saves[0].JSON, &saved); err != nil {
		t.Fatalf("saved JSON invalid: %v", err)
	}
	// Re-login updates the same file and preserves user-managed fields + mode.
	if saved["mode"] != modeMessages {
		t.Fatalf("mode = %v, want existing %s", saved["mode"], modeMessages)
	}
	for key, want := range map[string]any{
		"label": "Work", "prefix": "od/", "proxy_url": "http://127.0.0.1:8080",
		"weight": float64(5), "priority": float64(2), "note": "keep me", "disabled": true,
	} {
		if saved[key] != want {
			t.Fatalf("field %s = %v, want %v", key, saved[key], want)
		}
	}
	if saved["api_key"] != "sk-amr-runtime-new" || saved["control_key"] != "ck-control-new" ||
		saved["control_key_id"] != "ckid-new" || saved["user_id"] != "user-1" ||
		saved["email"] != "u@example.com" || saved["user_name"] != "User One" {
		t.Fatalf("saved account fields = %+v", saved)
	}
	if saved["workspace_id"] != "ws-team" || saved["workspace_name"] != "Team WS" {
		t.Fatalf("workspace not preserved/picked: %v %v", saved["workspace_id"], saved["workspace_name"])
	}
	if saved["api_url"] != "https://amr-api.open-design.ai" || saved["link_url"] != "https://amr-link.open-design.ai" {
		t.Fatalf("urls = %v %v", saved["api_url"], saved["link_url"])
	}
	if saved["expires_at"] != "2027-01-01T00:00:00Z" || saved["logged_in_at"] != "2026-01-01T00:00:00Z" {
		t.Fatalf("expiry/logged_in = %v %v", saved["expires_at"], saved["logged_in_at"])
	}
	if _, ok := saved["token_expiries"].(map[string]any); !ok {
		t.Fatalf("token_expiries missing: %v", saved["token_expiries"])
	}

	// Poll token request carries the device secret and never claims invites.
	if len(mock.tokenBodies) != 1 {
		t.Fatalf("token calls = %d", len(mock.tokenBodies))
	}
	if mock.tokenBodies[0]["deviceSecret"] != "device-secret-1" || mock.tokenBodies[0]["claimRegistrationInvite"] != false {
		t.Fatalf("token body = %+v", mock.tokenBodies[0])
	}

	// Ordering: auth save strictly before /complete.
	calls := host.callLog()
	saveIndex, completeIndex := -1, -1
	for i, call := range calls {
		if call == "save "+fileName {
			saveIndex = i
		}
		if strings.HasSuffix(call, "/complete") {
			completeIndex = i
		}
	}
	if saveIndex < 0 || completeIndex < 0 || saveIndex >= completeIndex {
		t.Fatalf("save must precede complete: calls=%v", calls)
	}
	// Only the replaced sign-in is revoked.
	if mock.completeCalls != 1 || len(mock.logoutAuth) != 1 || mock.logoutAuth[0] != "Bearer ck-old" {
		t.Fatalf("complete=%d logout=%v", mock.completeCalls, mock.logoutAuth)
	}

	// Native poll returns the parsed auth and never exposes secrets in metadata.
	encoded, _ := json.Marshal(rpcAuthLoginPollRequest{
		AuthLoginPollRequest: pluginapi.AuthLoginPollRequest{Provider: AuthIdentifier, State: view.ID},
	})
	resp, err := m.handleLoginPoll(encoded)
	if err != nil {
		t.Fatalf("handleLoginPoll: %v", err)
	}
	ok, rawResult, _ := decodeTestEnvelope(t, resp)
	if !ok {
		t.Fatalf("login poll envelope failed: %s", resp)
	}
	var poll pluginapi.AuthLoginPollResponse
	if err := json.Unmarshal(rawResult, &poll); err != nil {
		t.Fatalf("decode poll: %v", err)
	}
	if poll.Status != pluginapi.AuthLoginStatusSuccess || poll.Auth.Provider != "claude" {
		t.Fatalf("native poll = %+v", poll)
	}
	assertNoSecretsInMetadata(t, poll.Auth.Metadata, "sk-amr-runtime-new", "ck-control-new")
	if poll.Auth.Attributes[apiKeyField] != "sk-amr-runtime-new" {
		t.Fatalf("poll auth attributes = %+v", poll.Auth.Attributes)
	}

	// A second poll does not repeat HTTP or saves.
	tokenCalls := mock.tokenCalls
	again := m.pollLogin("cb", view.ID)
	if again.View.State != loginStateApproved || mock.tokenCalls != tokenCalls || len(host.saveLog()) != 1 {
		t.Fatalf("repeat poll repeated work: view=%+v tokenCalls=%d saves=%d", again.View, mock.tokenCalls, len(host.saveLog()))
	}
}

func TestLoginSaveFailureRevokesAndDoesNotComplete(t *testing.T) {
	mock := newLoginMock()
	mock.tokenStatus = velaStatusApproved
	host := newFakeHost()
	host.httpFn = mock.handler
	host.saveErr = errFakeTransport
	m := newTestManager(host)
	m.now = newTestClock().Now

	view := startTestLogin(t, m, modeChat)
	result := m.pollLogin("cb", view.ID)
	if result.View.State != loginStateFailed || result.Auth != nil {
		t.Fatalf("failed save result = %+v", result)
	}
	if mock.completeCalls != 0 {
		t.Fatalf("complete called %d times after failed save", mock.completeCalls)
	}
	if mock.logoutCalls != 1 {
		t.Fatalf("logout calls = %d, want 1 revoke", mock.logoutCalls)
	}
	if len(mock.logoutAuth) != 1 || mock.logoutAuth[0] != "Bearer ck-control-new" {
		t.Fatalf("logout auth = %v", mock.logoutAuth)
	}
	if mock.logoutBodies[0]["controlKeyId"] != "ckid-new" || mock.logoutBodies[0]["expectedAppUserId"] != "user-1" {
		t.Fatalf("logout body = %+v", mock.logoutBodies[0])
	}
	// Native poll reports an error message, not a success auth.
	encoded, _ := json.Marshal(rpcAuthLoginPollRequest{
		AuthLoginPollRequest: pluginapi.AuthLoginPollRequest{Provider: AuthIdentifier, State: view.ID},
	})
	resp, _ := m.handleLoginPoll(encoded)
	_, rawResult, _ := decodeTestEnvelope(t, resp)
	var poll pluginapi.AuthLoginPollResponse
	_ = json.Unmarshal(rawResult, &poll)
	if poll.Status != pluginapi.AuthLoginStatusError || poll.Message == "" {
		t.Fatalf("native failed poll = %+v", poll)
	}
}

func TestLoginDeniedExpiredCancelledAndTransientFailures(t *testing.T) {
	t.Run("terminal token statuses", func(t *testing.T) {
		cases := []struct {
			status string
			want   string
		}{
			{velaStatusCancelled, loginStateCancelled},
			{velaStatusExpired, loginStateExpired},
			{velaStatusDenied, loginStateFailed},
			{velaStatusConsumed, loginStateFailed},
			{"unknown", loginStateFailed},
		}
		for _, tc := range cases {
			mock := newLoginMock()
			mock.tokenStatus = tc.status
			host := newFakeHost()
			host.httpFn = mock.handler
			m := newTestManager(host)
			m.now = newTestClock().Now
			view := startTestLogin(t, m, modeChat)
			result := m.pollLogin("cb", view.ID)
			if result.View.State != tc.want {
				t.Errorf("status %q -> state %q, want %q", tc.status, result.View.State, tc.want)
			}
			if result.View.Message == "" {
				t.Errorf("status %q has no message", tc.status)
			}
			if result.Auth != nil || len(host.saveLog()) != 0 {
				t.Errorf("status %q produced auth or save", tc.status)
			}
			if mock.completeCalls != 0 {
				t.Errorf("status %q called complete", tc.status)
			}
		}
	})

	t.Run("token 4xx fails, 5xx keeps waiting", func(t *testing.T) {
		mock := newLoginMock()
		mock.tokenHTTPStatus = http.StatusBadRequest
		host := newFakeHost()
		host.httpFn = mock.handler
		m := newTestManager(host)
		clock := newTestClock()
		m.now = clock.Now
		view := startTestLogin(t, m, modeChat)
		result := m.pollLogin("cb", view.ID)
		if result.View.State != loginStateFailed {
			t.Fatalf("4xx state = %q", result.View.State)
		}

		mock2 := newLoginMock()
		mock2.tokenHTTPStatus = http.StatusBadGateway
		host2 := newFakeHost()
		host2.httpFn = mock2.handler
		m2 := newTestManager(host2)
		clock2 := newTestClock()
		m2.now = clock2.Now
		view2 := startTestLogin(t, m2, modeChat)
		first := m2.pollLogin("cb", view2.ID)
		if first.View.State != loginStatePending {
			t.Fatalf("5xx first state = %q", first.View.State)
		}
		// Inside the poll interval no new HTTP is made.
		second := m2.pollLogin("cb", view2.ID)
		if second.View.State != loginStatePending || mock2.tokenCalls != 1 {
			t.Fatalf("interval not respected: state=%q tokenCalls=%d", second.View.State, mock2.tokenCalls)
		}
		// After the interval it retries and can still be approved.
		mock2.mu.Lock()
		mock2.tokenHTTPStatus = 0
		mock2.tokenStatus = velaStatusApproved
		mock2.mu.Unlock()
		clock2.Advance(2 * time.Second)
		third := m2.pollLogin("cb", view2.ID)
		if third.View.State != loginStateApproved {
			t.Fatalf("retry state = %q", third.View.State)
		}
	})

	t.Run("session expiry stops polling", func(t *testing.T) {
		mock := newLoginMock()
		host := newFakeHost()
		host.httpFn = mock.handler
		m := newTestManager(host)
		clock := newTestClock()
		m.now = clock.Now
		view := startTestLogin(t, m, modeChat)
		clock.Advance(16 * time.Minute)
		result := m.pollLogin("cb", view.ID)
		if result.View.State != loginStateExpired {
			t.Fatalf("expired state = %q", result.View.State)
		}
		if mock.tokenCalls != 0 {
			t.Fatalf("expired session polled upstream %d times", mock.tokenCalls)
		}
	})

	t.Run("cancel revokes device authorization", func(t *testing.T) {
		mock := newLoginMock()
		host := newFakeHost()
		host.httpFn = mock.handler
		m := newTestManager(host)
		m.now = newTestClock().Now
		view := startTestLogin(t, m, modeChat)
		cancelled := m.cancelLogin("cb", view.ID)
		if cancelled.State != loginStateCancelled {
			t.Fatalf("cancel state = %q", cancelled.State)
		}
		if mock.cancelCalls != 1 || mock.tokenCalls != 0 {
			t.Fatalf("cancel=%d token=%d", mock.cancelCalls, mock.tokenCalls)
		}
		after := m.pollLogin("cb", view.ID)
		if after.View.State != loginStateCancelled || mock.tokenCalls != 0 {
			t.Fatalf("poll after cancel = %+v tokenCalls=%d", after.View, mock.tokenCalls)
		}
	})

	t.Run("unknown session", func(t *testing.T) {
		m := newTestManager(newFakeHost())
		result := m.pollLogin("cb", "missing")
		if result.View.State != loginStateFailed || result.View.Message == "" {
			t.Fatalf("unknown session poll = %+v", result.View)
		}
		cancelled := m.cancelLogin("cb", "missing")
		if cancelled.State != loginStateFailed {
			t.Fatalf("unknown session cancel = %+v", cancelled)
		}
	})
}

func TestLoginDoesNotOverwriteWhenAccountsAreUnreadable(t *testing.T) {
	mock := newLoginMock()
	mock.tokenStatus = velaStatusApproved
	host := newFakeHost()
	host.httpFn = mock.handler
	m := NewManager(NewBridge(func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostAuthList {
			return nil, errFakeTransport
		}
		return host.handle(method, payload)
	}))
	m.now = newTestClock().Now
	view := startTestLogin(t, m, modeChat)
	if result := m.pollLogin("cb", view.ID); result.View.State != loginStateFailed {
		t.Fatalf("state = %q", result.View.State)
	}
	if len(host.saveLog()) != 0 || mock.logoutCalls != 1 {
		t.Fatalf("saves=%d logout=%d", len(host.saveLog()), mock.logoutCalls)
	}
}

func TestProxyBlockIsNotAnExpiredSignIn(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want bool
	}{
		{&velaError{Status: 401}, true},
		{&velaError{Status: 403}, true},
		{&velaError{Status: 403, Blocked: true}, false},
		{&velaError{Status: 500}, false},
	} {
		if got := velaAuthRejected(tc.err); got != tc.want {
			t.Errorf("velaAuthRejected(%v) = %v", tc.err, got)
		}
	}
}

func TestFirstLoginModeAndAbandonedSessions(t *testing.T) {
	mock := newLoginMock()
	mock.tokenStatus = velaStatusApproved
	host := newFakeHost()
	host.httpFn = mock.handler
	m := newTestManager(host)
	clock := newTestClock()
	m.now = clock.Now
	for i := 0; i < maxLogins; i++ {
		m.logins[newLoginID()] = &loginSession{state: loginStatePending, expiresAt: clock.Now().Add(time.Minute)}
	}
	clock.Advance(2 * time.Minute)
	view := startTestLogin(t, m, modeMessages)
	result := m.pollLogin("cb", view.ID)
	if result.Auth == nil || result.Auth.Provider != "claude" {
		t.Fatal("first login ignored the selected mode")
	}
}
