package opendesign

import (
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

type reply struct {
	status int
	body   string
}

// clientFor answers each path from replies and records the requests.
func clientFor(replies map[string]reply, seen *[]string) Client {
	return NewClient(func(method, target string, headers http.Header, body []byte) (int, []byte, error) {
		path := strings.TrimPrefix(target, "https://api.test")
		if seen != nil {
			*seen = append(*seen, fmt.Sprintf("%s %s auth=%q workspace=%q %s", method, path, headers.Get("Authorization"), headers.Get("x-vela-workspace-id"), body))
		}
		answer, ok := replies[path]
		if !ok {
			return http.StatusNotFound, []byte(`{}`), nil
		}
		return answer.status, []byte(answer.body), nil
	}, "https://api.test/")
}

func TestDeviceSignInRequests(t *testing.T) {
	var seen []string
	client := clientFor(map[string]reply{
		"/api/v1/cli/device-authorizations":                {200, `{"deviceId":"d/1","userCode":"AB","deviceSecret":"s","activationUrl":"https://x","pollIntervalSeconds":2}`},
		"/api/v1/cli/device-authorizations/d%2F1/token":    {200, `{"status":"approved","runtimeKey":"rk","controlKey":"ck","controlKeyId":"id","user":{"id":"u"}}`},
		"/api/v1/cli/device-authorizations/d%2F1/complete": {200, ``},
		"/api/v1/cli/logout":                               {200, `{}`},
	}, &seen)
	device, err := client.StartDeviceAuthorization("host")
	if err != nil || device.DeviceID != "d/1" || device.PollIntervalSeconds != 2 {
		t.Fatalf("device = %+v err=%v", device, err)
	}
	token, err := client.PollToken(device.DeviceID, device.DeviceSecret)
	if err != nil || token.Status != StatusApproved || token.RuntimeKey != "rk" || token.User.ID != "u" {
		t.Fatalf("token = %+v err=%v", token, err)
	}
	if err := client.CompleteDeviceAuthorization(device.DeviceID, device.DeviceSecret); err != nil {
		t.Fatal(err)
	}
	if err := client.Logout("ck", "id", "u"); err != nil {
		t.Fatal(err)
	}
	want := []string{
		`POST /api/v1/cli/device-authorizations auth="" workspace="" {"capabilities":{"completionReceipt":true},"cliVersion":"0.1.10","host":"host","profile":"prod"}`,
		`POST /api/v1/cli/device-authorizations/d%2F1/token auth="" workspace="" {"deviceSecret":"s","claimRegistrationInvite":false}`,
		`POST /api/v1/cli/device-authorizations/d%2F1/complete auth="" workspace="" {"deviceSecret":"s"}`,
		`POST /api/v1/cli/logout auth="Bearer ck" workspace="" {"controlKeyId":"id","expectedAppUserId":"u"}`,
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("requests:\n%s", strings.Join(seen, "\n"))
	}
	incomplete := clientFor(map[string]reply{"/api/v1/cli/device-authorizations": {200, `{"deviceId":"d"}`}}, nil)
	if _, err := incomplete.StartDeviceAuthorization("host"); err == nil {
		t.Fatal("incomplete device authorization accepted")
	}
}

func TestErrorClassification(t *testing.T) {
	const html = `<html>blocked secret</html>`
	for _, tc := range []struct {
		reply                                         reply
		rejected, unauthorized, notFound, isPermanent bool
	}{
		{reply{401, `{}`}, true, true, false, true},
		{reply{403, `{}`}, true, false, false, true},
		{reply{404, `{}`}, false, false, true, true},
		{reply{429, `{}`}, false, false, false, false},
		{reply{500, `{}`}, false, false, false, false},
		// A proxy page says nothing about the key or the endpoint.
		{reply{401, html}, false, false, false, false},
		{reply{403, html}, false, false, false, false},
	} {
		_, err := clientFor(map[string]reply{"/api/v1/workspaces": tc.reply}, nil).Workspaces("ck")
		if err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("%+v: err = %v", tc.reply, err)
		}
		if IsAuthRejected(err) != tc.rejected || IsUnauthorized(err) != tc.unauthorized || IsNotFound(err) != tc.notFound || IsPermanent(err) != tc.isPermanent {
			t.Errorf("%+v misclassified", tc.reply)
		}
	}
	if IsPermanent(errors.New("network")) || IsPermanent(nil) {
		t.Error("transport error treated as permanent")
	}
}

func TestWorkspaces(t *testing.T) {
	row := func(id, kind, member, lifecycle string) string {
		return fmt.Sprintf(`{"workspaceId":%q,"workspaceName":"n","workspaceType":%q,"workspaceMemberId":"m","role":"owner","memberStatus":%q,"lifecycleState":%q}`, id, kind, member, lifecycle)
	}
	list := func(rows ...string) ([]Workspace, error) {
		return clientFor(map[string]reply{"/api/v1/workspaces": {200, `{"items":[` + strings.Join(rows, ",") + `]}`}}, nil).Workspaces("ck")
	}
	items, err := list(row("left", "personal", "removed", "active"), row("gone", "personal", "active", "deleted"),
		row("due", "team", "active", "billing_past_due"), row("team", "team", "active", "active"), row("me", "personal", "active", "active"))
	if err != nil {
		t.Fatal(err)
	}
	for preferred, want := range map[string]string{"": "me", "team": "team", "due": "due", "gone": "me", "left": "me", "unknown": "me"} {
		if got, ok := PickWorkspace(items, preferred); !ok || got.ID != want {
			t.Errorf("preferred %q picked %q, want %q", preferred, got.ID, want)
		}
	}
	if got, ok := PickWorkspace(items[:3], ""); ok {
		t.Errorf("picked unusable workspace %q", got.ID)
	}
	if _, err := list(row("ok", "team", "active", "active"), row("bad", "planet", "active", "active")); err == nil {
		t.Error("malformed row was dropped silently")
	}
	if _, err := clientFor(map[string]reply{"/api/v1/workspaces": {200, `{}`}}, nil).Workspaces("ck"); err == nil {
		t.Error("missing directory accepted")
	}
}

const (
	fundingPath  = "/api/v1/workspaces/ws/billing/funding-check"
	snapshotPath = "/api/v1/workspaces/ws/billing/snapshot"
)

func funding(windows string) string {
	return `{"schemaVersion":1,"workspaceId":"ws","workspaceMemberId":"m","balanceUsd":"12.50","codingPlan":{"workspaceId":"ws","tier":"pro","windows":[` + windows + `]}}`
}

func TestBillingFromFundingCheck(t *testing.T) {
	var seen []string
	// 2^53 of 2^53+1 credits is not full, although both are equal as float64.
	body := funding(`{"durationSeconds":604800,"remainingCredits":"9007199254740992","limitCredits":"9007199254740993","resetsAt":null},
		{"durationSeconds":3600,"remainingCredits":"1","limitCredits":"2"},
		{"durationSeconds":18000,"remainingCredits":"9","limitCredits":"10","resetsAt":"2026-01-01T07:00:00+02:00"}`)
	got, err := clientFor(map[string]reply{fundingPath: {200, body}}, &seen).Billing("ck", "ws")
	if err != nil {
		t.Fatal(err)
	}
	if got.Plan != "pro" || got.BalanceUSD == nil || *got.BalanceUSD != 12.5 || len(got.Windows) != 2 {
		t.Fatalf("billing = %+v", got)
	}
	five, seven := got.Windows[0], got.Windows[1]
	if five.Kind != WindowFiveHours || five.RemainingFraction != 0.9 || !five.ResetsAt.Equal(time.Date(2026, 1, 1, 5, 0, 0, 0, time.UTC)) {
		t.Errorf("5h window = %+v", five)
	}
	if seven.Kind != WindowSevenDays || seven.RemainingFraction >= 1 || !seven.ResetsAt.IsZero() {
		t.Errorf("7d window = %+v", seven)
	}
	if len(seen) != 1 || !strings.Contains(seen[0], `auth="Bearer ck" workspace="ws"`) {
		t.Errorf("requests = %v", seen)
	}
	minimal, err := clientFor(map[string]reply{fundingPath: {200, `{"schemaVersion":1,"workspaceId":"ws","workspaceMemberId":"m"}`}}, nil).Billing("ck", "ws")
	if err != nil || !reflect.DeepEqual(minimal, Billing{}) {
		t.Errorf("unreported values were invented: %+v err=%v", minimal, err)
	}
}

func TestBillingRejectsInvalidFundingCheck(t *testing.T) {
	for name, body := range map[string]string{
		"schema":                `{"schemaVersion":2,"workspaceId":"ws","workspaceMemberId":"m"}`,
		"workspace":             `{"schemaVersion":1,"workspaceId":"other","workspaceMemberId":"m"}`,
		"member":                `{"schemaVersion":1,"workspaceId":"ws"}`,
		"balance":               `{"schemaVersion":1,"workspaceId":"ws","workspaceMemberId":"m","balanceUsd":"1e3"}`,
		"plan workspace":        `{"schemaVersion":1,"workspaceId":"ws","workspaceMemberId":"m","codingPlan":{"workspaceId":"other"}}`,
		"missing duration":      funding(`{"remainingCredits":"1","limitCredits":"2"}`),
		"zero limit":            funding(`{"durationSeconds":18000,"remainingCredits":"0","limitCredits":"0"}`),
		"fractional credits":    funding(`{"durationSeconds":18000,"remainingCredits":"1.5","limitCredits":"2"}`),
		"remaining above limit": funding(`{"durationSeconds":18000,"remainingCredits":"9007199254740993","limitCredits":"9007199254740992"}`),
	} {
		if got, err := clientFor(map[string]reply{fundingPath: {200, body}}, nil).Billing("ck", "ws"); err == nil {
			t.Errorf("%s accepted: %+v", name, got)
		}
	}
}

func TestBillingFallsBackToSnapshotOnlyWhenUnsupported(t *testing.T) {
	snapshot := reply{200, `{"schemaVersion":1,"workspaceId":"ws","billing":{"planId":"go"},"wallet":{"balanceUsd":"5"},"designPlanWindows":[{"kind":"5h","remainingCredits":"1","limitCredits":"2"}]}`}
	got, err := clientFor(map[string]reply{snapshotPath: snapshot}, nil).Billing("ck", "ws")
	if err != nil || got.Plan != "go" || *got.BalanceUSD != 5 || len(got.Windows) != 1 || got.Windows[0].RemainingFraction != 0.5 {
		t.Fatalf("snapshot billing = %+v err=%v", got, err)
	}
	for _, status := range []int{403, 500} {
		if _, err := clientFor(map[string]reply{fundingPath: {status, `{}`}, snapshotPath: snapshot}, nil).Billing("ck", "ws"); err == nil {
			t.Errorf("HTTP %d was hidden by the snapshot", status)
		}
	}
}

func TestModels(t *testing.T) {
	list := func(body string) ([]Model, error) {
		return clientFor(map[string]reply{"/v1/models": {200, body}}, nil).Models("rk")
	}
	got, err := list(`{"data":[
		{"id":"vision","owned_by":"od","context_length":128,"max_completion_tokens":4,"input_modalities":["text","image/png","pdf","smell"],"supports_reasoning":true},
		{"id":"nested","architecture":{"input_modalities":["text"],"output_modalities":["text"]},"metadata":{"context_limit":9,"output_budget":3,"supports_reasoning":true}},
		{"id":"unknown-inputs"},
		{"id":"vision"},
		{"id":"off","enabled":false},
		{"id":"painter","output_modalities":["image"]},
		{"id":"bad\u0001id"},
		{"id":7}
	]}`)
	if err != nil {
		t.Fatal(err)
	}
	want := []Model{
		{ID: "nested", ContextLength: 9, MaxOutputTokens: 3, Reasoning: true, InputModalities: []string{"text"}, OutputModalities: []string{"text"}},
		{ID: "unknown-inputs", OutputModalities: []string{"text"}},
		{ID: "vision", OwnedBy: "od", ContextLength: 128, MaxOutputTokens: 4, Reasoning: true, InputModalities: []string{"text", "image", "file"}, OutputModalities: []string{"text"}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("models = %+v", got)
	}
	tooMany := `{"data":[` + strings.Repeat(`{"id":"m"},`, maxModels) + `{"id":"m"}]}`
	for _, body := range []string{`{"object":"list"}`, `not json`, tooMany, `{"data":[],"pad":"` + strings.Repeat("x", maxBodyBytes) + `"}`} {
		if _, err := list(body); err == nil {
			t.Errorf("accepted invalid list %.30s", body)
		}
	}
}
