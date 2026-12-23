package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func parseRaw(t *testing.T, fileName string, raw map[string]any) pluginapi.AuthParseResponse {
	t.Helper()
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal raw: %v", err)
	}
	resp, err := parseAuth(pluginapi.AuthParseRequest{FileName: fileName, RawJSON: encoded}, defaultConfig())
	if err != nil {
		t.Fatalf("parseAuth(%s): %v", fileName, err)
	}
	return resp
}

func TestParseAuthClaimsOnlyOpenDesignRecords(t *testing.T) {
	t.Run("native chat record", func(t *testing.T) {
		resp := parseRaw(t, "opendesign-abc.json", map[string]any{
			"type":        AuthIdentifier,
			"api_key":     "sk-amr-key",
			"control_key": "ck-secret",
			"disabled":    true,
			"prefix":      "od/",
			"proxy_url":   "http://127.0.0.1:8080",
			"weight":      7,
			"priority":    3,
			"note":        "team",
			"label":       "Work",
		})
		if !resp.Handled {
			t.Fatal("native opendesign record not handled")
		}
		auth := resp.Auth
		if auth.Provider != ProviderID || auth.ID != "opendesign-abc.json" || auth.FileName != "opendesign-abc.json" {
			t.Fatalf("auth identity = %+v", auth)
		}
		if !auth.Disabled || auth.Prefix != "od/" || auth.ProxyURL != "http://127.0.0.1:8080" || auth.Label != "Work" {
			t.Fatalf("preserved top-level fields = %+v", auth)
		}
		if auth.Metadata[oauthProviderField] != AuthIdentifier || auth.Metadata[modeField] != modeChat {
			t.Fatalf("metadata mode/oauth = %+v", auth.Metadata)
		}
		for _, preserved := range []string{"disabled", "prefix", "proxy_url", "weight", "priority", "note", "label"} {
			if _, ok := auth.Metadata[preserved]; !ok {
				t.Fatalf("metadata lost preserved field %q: %+v", preserved, auth.Metadata)
			}
		}
		if auth.Attributes[apiKeyField] != "sk-amr-key" || auth.Attributes["auth_kind"] != authKindAPIKeyValue {
			t.Fatalf("attributes = %+v", auth.Attributes)
		}
		if auth.Attributes["base_url"] != "https://amr-link.open-design.ai/v1" ||
			auth.Attributes["compat_name"] != CompatName ||
			auth.Attributes["provider_key"] != ProviderID {
			t.Fatalf("chat attributes = %+v", auth.Attributes)
		}
		assertNoSecretsInMetadata(t, auth.Metadata, "sk-amr-key", "ck-secret")
		if !strings.Contains(string(auth.StorageJSON), "ck-secret") {
			t.Fatalf("storage JSON lost control key: %s", auth.StorageJSON)
		}
	})

	t.Run("rewritten responses record stays claimed", func(t *testing.T) {
		resp := parseRaw(t, "opendesign-abc.json", map[string]any{
			"type":           "codex",
			"oauth_provider": AuthIdentifier,
			"mode":           modeResponses,
			"api_key":        "sk-amr-key",
		})
		if !resp.Handled {
			t.Fatal("host-rewritten codex record not claimed")
		}
		if resp.Auth.Provider != "codex" {
			t.Fatalf("provider = %q, want codex", resp.Auth.Provider)
		}
		if resp.Auth.Attributes["base_url"] != "https://amr-link.open-design.ai/v1" {
			t.Fatalf("responses base_url = %q", resp.Auth.Attributes["base_url"])
		}
		if _, ok := resp.Auth.Attributes["compat_name"]; ok {
			t.Fatalf("responses mode must not set compat_name: %+v", resp.Auth.Attributes)
		}
		if _, ok := resp.Auth.Attributes["provider_key"]; ok {
			t.Fatalf("responses mode must not set provider_key: %+v", resp.Auth.Attributes)
		}
	})

	t.Run("rewritten messages record stays claimed without v1", func(t *testing.T) {
		resp := parseRaw(t, "opendesign-abc.json", map[string]any{
			"type":           "claude",
			"oauth_provider": AuthIdentifier,
			"mode":           modeMessages,
			"api_key":        "sk-amr-key",
		})
		if !resp.Handled || resp.Auth.Provider != "claude" {
			t.Fatalf("messages record = handled=%v provider=%q", resp.Handled, resp.Auth.Provider)
		}
		if resp.Auth.Attributes["base_url"] != "https://amr-link.open-design.ai" {
			t.Fatalf("messages base_url = %q, want origin without /v1", resp.Auth.Attributes["base_url"])
		}
	})

	t.Run("missing mode defaults to chat", func(t *testing.T) {
		resp := parseRaw(t, "opendesign-abc.json", map[string]any{
			"type": AuthIdentifier, "api_key": "sk-amr-key",
		})
		if !resp.Handled || resp.Auth.Provider != ProviderID || resp.Auth.Metadata[modeField] != modeChat {
			t.Fatalf("default mode parse = %+v", resp.Auth)
		}
	})

	t.Run("foreign providers are untouched", func(t *testing.T) {
		foreign := []map[string]any{
			{"type": "codex", "access_token": "codex-token", "refresh_token": "codex-refresh"},
			{"type": "claude", "access_token": "claude-token", "refresh_token": "claude-refresh"},
			{"type": "openai-compatible-opendesign-other", "api_key": "other"},
			{"api_key": "no-type"},
		}
		for _, raw := range foreign {
			resp := parseRaw(t, "other.json", raw)
			if resp.Handled {
				t.Fatalf("foreign record claimed: %+v", raw)
			}
			if resp.Auth.Provider != "" || resp.Auth.ID != "" || len(resp.Auth.StorageJSON) != 0 {
				t.Fatalf("foreign record mutated: %+v", resp.Auth)
			}
		}
	})

	t.Run("invalid records for ours fail", func(t *testing.T) {
		cases := []map[string]any{
			{"type": AuthIdentifier, "api_key": "sk-amr-key", "mode": "bogus"},
			{"type": AuthIdentifier, "api_key": "sk-amr-key", "mode": 1},
			{"type": AuthIdentifier},
			{"type": AuthIdentifier, "api_key": "sk amr key"},
			{"type": AuthIdentifier, "api_key": ""},
		}
		for _, raw := range cases {
			encoded, _ := json.Marshal(raw)
			if _, err := parseAuth(pluginapi.AuthParseRequest{FileName: "x.json", RawJSON: encoded}, defaultConfig()); err == nil {
				t.Fatalf("invalid record accepted: %+v", raw)
			}
		}
	})

	t.Run("malformed JSON only errors for opendesign provider hint", func(t *testing.T) {
		resp, err := parseAuth(pluginapi.AuthParseRequest{Provider: "codex", RawJSON: []byte("{")}, defaultConfig())
		if err != nil || resp.Handled {
			t.Fatalf("foreign malformed JSON = %+v err=%v", resp, err)
		}
		if _, err := parseAuth(pluginapi.AuthParseRequest{Provider: AuthIdentifier, RawJSON: []byte("{")}, defaultConfig()); err == nil {
			t.Fatal("malformed opendesign JSON did not error")
		}
	})

	t.Run("missing filename uses embedded id", func(t *testing.T) {
		resp := parseRaw(t, "", map[string]any{"id": "opendesign-id.json", "type": AuthIdentifier, "api_key": "sk-amr-key"})
		if !resp.Handled || resp.Auth.ID != "opendesign-id.json" {
			t.Fatalf("embedded id = %+v", resp.Auth)
		}
	})
}

func assertNoSecretsInMetadata(t *testing.T, meta map[string]any, secrets ...string) {
	t.Helper()
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("marshal metadata: %v", err)
	}
	text := string(raw)
	for _, secret := range secrets {
		if strings.Contains(text, secret) {
			t.Fatalf("secret %q leaked into metadata: %s", secret, text)
		}
	}
	for _, key := range []string{apiKeyField, controlKeyField} {
		if _, ok := meta[key]; ok {
			t.Fatalf("metadata contains secret field %q", key)
		}
	}
}

func TestRefreshAuthIsSafeNoOp(t *testing.T) {
	resp := refreshAuth(pluginapi.AuthRefreshRequest{
		AuthID:      "opendesign-abc.json",
		StorageJSON: []byte(`{"type":"opendesign","api_key":"sk-amr-key"}`),
	})
	if resp.Auth.Provider != "" || resp.Auth.ID != "" || len(resp.Auth.StorageJSON) != 0 || !resp.NextRefreshAfter.IsZero() {
		t.Fatalf("refresh response must be empty: %+v", resp)
	}
	foreign := refreshAuth(pluginapi.AuthRefreshRequest{
		AuthID:      "codex.json",
		StorageJSON: []byte(`{"type":"codex","access_token":"keep"}`),
	})
	if foreign.Auth.Provider != "" || len(foreign.Auth.StorageJSON) != 0 {
		t.Fatalf("foreign refresh mutated: %+v", foreign)
	}
}

func TestFileNamesAndSafety(t *testing.T) {
	first := stableUserFileName("user-1")
	if first != stableUserFileName("user-1") || !strings.HasPrefix(first, "opendesign-") || !strings.HasSuffix(first, ".json") {
		t.Fatalf("unstable user file name: %q", first)
	}
	if first == stableUserFileName("user-2") {
		t.Fatal("different users share a file name")
	}
	if !strings.HasPrefix(keyFileName("sk-amr-abc"), "opendesign-key-") || keyFileName("sk-amr-abc") == keyFileName("sk-amr-abd") {
		t.Fatal("key file names are not distinct")
	}
	valid := []string{"opendesign-abc.json", "opendesign-key-123.json", "a_b.c.json"}
	for _, name := range valid {
		if !safeAuthFileName(name) {
			t.Errorf("valid name rejected: %q", name)
		}
	}
	invalid := []string{"", ".hidden.json", "../x.json", "a/b.json", `a\b.json`, "noext", "a..b.json", "中文.json", strings.Repeat("a", 300) + ".json"}
	for _, name := range invalid {
		if safeAuthFileName(name) {
			t.Errorf("unsafe name accepted: %q", name)
		}
	}
}

func TestRequestIsOursAcrossSources(t *testing.T) {
	if !requestIsOurs(map[string]any{"oauth_provider": AuthIdentifier}, nil, nil) {
		t.Fatal("metadata marker not recognized")
	}
	if !requestIsOurs(nil, map[string]string{"oauth_provider": AuthIdentifier}, nil) {
		t.Fatal("attribute marker not recognized")
	}
	if !requestIsOurs(nil, nil, []byte(`{"type":"opendesign"}`)) {
		t.Fatal("storage marker not recognized")
	}
	if !requestIsOurs(nil, nil, []byte(`{"oauth_provider":"opendesign"}`)) {
		t.Fatal("storage oauth marker not recognized")
	}
	if requestIsOurs(map[string]any{"type": "codex"}, map[string]string{"base_url": "https://x"}, []byte(`{"type":"codex"}`)) {
		t.Fatal("foreign credential misclassified as ours")
	}
	if requestIsOurs(nil, nil, []byte(`not json`)) {
		t.Fatal("invalid storage misclassified as ours")
	}
}
