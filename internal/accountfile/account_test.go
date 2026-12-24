package accountfile

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func decodeMap(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	return out
}

func TestParseClaimsAndRebuildsAccountData(t *testing.T) {
	raw := []byte(`{
		"type":"codex","oauth_provider":"opendesign","mode":"responses",
		"api_key":"sk-amr-key","control_key":"ck-secret",
		"label":"Work","prefix":"od/","weight":7,"priority":3,"disabled":true,
		"unknown":{"keep":true}
	}`)
	record, err := Parse("opendesign-user.json", raw)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if record.FileName() != "opendesign-user.json" || record.APIKey() != "sk-amr-key" || record.ControlKey() != "ck-secret" {
		t.Fatalf("record getters = %q %q %q", record.FileName(), record.APIKey(), record.ControlKey())
	}
	auth := record.AuthData("https://example.test/v1")
	if auth.Provider != ProviderType || auth.ID != "opendesign-user.json" || auth.FileName != "opendesign-user.json" {
		t.Fatalf("auth identity = %+v", auth)
	}
	if !auth.Disabled || auth.Label != "Work" || auth.Prefix != "od/" {
		t.Fatalf("auth preserved fields = %+v", auth)
	}
	if auth.Attributes["base_url"] != "https://example.test/v1" || auth.Attributes["compat_name"] != "opendesign" || auth.Attributes["provider_key"] != ProviderType {
		t.Fatalf("auth attributes = %+v", auth.Attributes)
	}
	if _, hasMode := auth.Metadata["mode"]; hasMode {
		t.Fatalf("mode leaked into metadata: %+v", auth.Metadata)
	}
	if _, hasKey := auth.Metadata["api_key"]; hasKey {
		t.Fatalf("api key leaked into parse metadata: %+v", auth.Metadata)
	}
	if !strings.Contains(string(auth.StorageJSON), `"unknown":{"keep":true}`) {
		t.Fatalf("unknown field not preserved: %s", auth.StorageJSON)
	}
}

func TestParseRejectsForeignAndInvalidRecords(t *testing.T) {
	if _, err := Parse("x.json", []byte(`{"type":"codex","access_token":"tok"}`)); !errors.Is(err, ErrNotOpenDesign) {
		t.Fatalf("foreign record error = %v", err)
	}
	for _, raw := range []string{`{`, `{"type":"openai-compatible-opendesign"}`, `{"type":"openai-compatible-opendesign","api_key":"bad key"}`} {
		if _, err := Parse("x.json", []byte(raw)); err == nil {
			t.Fatalf("invalid record accepted: %s", raw)
		}
	}
	record, err := Parse("", []byte(`{"id":"embedded.json","type":"opendesign","api_key":"sk-amr-key"}`))
	if err != nil || record.FileName() != "embedded.json" {
		t.Fatalf("embedded filename = %+v err=%v", record, err)
	}
}

func TestApplySignInPreservesFieldsAndSetsCredentialFields(t *testing.T) {
	existing, err := Parse("opendesign-user.json", []byte(`{
		"type":"codex","oauth_provider":"opendesign","api_key":"old","control_key":"old-ck",
		"label":"Work","priority":3,"disabled":true,"unknown":"keep"
	}`))
	if err != nil {
		t.Fatalf("Parse existing: %v", err)
	}
	updated, err := existing.ApplySignIn(SignIn{
		APIKey:        "sk-amr-new",
		ControlKey:    "ck-new",
		ControlKeyID:  "ckid-new",
		UserID:        "user-1",
		Email:         "u@example.com",
		UserName:      "User One",
		APIURL:        "https://amr-api.open-design.ai",
		WorkspaceID:   "ws-team",
		WorkspaceName: "Team WS",
		LoggedInAt:    "2026-01-01T00:00:00Z",
	})
	if err != nil {
		t.Fatalf("ApplySignIn: %v", err)
	}
	fields := decodeMap(t, updated.Raw())
	for key, want := range map[string]any{
		"type": ProviderType, "oauth_provider": OAuthProvider,
		"api_key": "sk-amr-new", "control_key": "ck-new", "control_key_id": "ckid-new",
		"user_id": "user-1", "email": "u@example.com", "user_name": "User One",
		"api_url":      "https://amr-api.open-design.ai",
		"workspace_id": "ws-team", "workspace_name": "Team WS",
		"logged_in_at": "2026-01-01T00:00:00Z",
		"label":        "Work", "priority": float64(3), "disabled": true, "unknown": "keep",
	} {
		if fields[key] != want {
			t.Fatalf("field %s = %v, want %v", key, fields[key], want)
		}
	}
	loginAuth := updated.LoginAuthData("https://example.test/v1")
	if loginAuth.Metadata["api_key"] != "sk-amr-new" || loginAuth.Metadata["control_key"] != "ck-new" {
		t.Fatalf("login metadata must override existing secrets: %+v", loginAuth.Metadata)
	}
	if loginAuth.Metadata["label"] != "Work" || loginAuth.Metadata["disabled"] != true {
		t.Fatalf("login metadata lost user fields: %+v", loginAuth.Metadata)
	}

	fresh, err := New("opendesign-new.json").ApplySignIn(SignIn{
		APIKey: "sk-amr-fresh", ControlKey: "ck-fresh", UserID: "user-2", LoggedInAt: "now",
	})
	if err != nil {
		t.Fatalf("fresh ApplySignIn: %v", err)
	}
	freshFields := decodeMap(t, fresh.Raw())
	if freshFields["type"] != ProviderType || freshFields["api_key"] != "sk-amr-fresh" || freshFields["control_key"] != "ck-fresh" {
		t.Fatalf("fresh record fields = %+v", freshFields)
	}
}

func TestNextModelRevisionKeepsOtherFields(t *testing.T) {
	raw := []byte(`{"type":"openai-compatible-opendesign","api_key":"sk-amr-key","label":"Work"}`)
	for want := 1; want <= 2; want++ {
		record, err := Parse("a.json", raw)
		if err != nil {
			t.Fatal(err)
		}
		if raw, err = record.WithNextModelRevision(); err != nil {
			t.Fatal(err)
		}
		if fields := decodeMap(t, raw); fields["model_revision"] != float64(want) || fields["label"] != "Work" {
			t.Fatalf("file = %s, want revision %d", raw, want)
		}
	}
}

func TestUserFileNameIsStablePerUser(t *testing.T) {
	// The name must never change: it is how a new sign-in finds the old file.
	if got := UserFileName("user-1"); got != "opendesign-3786fab17edad16fc198a79d326199db.json" {
		t.Fatalf("file name = %q", got)
	}
}

func TestWorkspaceCannotReferenceCallerHeaders(t *testing.T) {
	_, err := New("login.json").ApplySignIn(SignIn{APIKey: "sk-amr-test", WorkspaceID: "$Authorization"})
	if err == nil {
		t.Fatal("accepted a dynamic workspace header")
	}
}
