package plugin

import (
	"strings"
	"testing"
)

func TestParseConfigDefaultsAndValidation(t *testing.T) {
	for _, input := range []string{"", "null", "{}"} {
		cfg, err := parseConfig([]byte(input))
		if err != nil {
			t.Fatalf("parseConfig(%q): %v", input, err)
		}
		if cfg != defaultConfig() {
			t.Fatalf("parseConfig(%q) = %+v, want defaults", input, cfg)
		}
	}

	cfg, err := parseConfig([]byte(`
base-url: "https://Example.COM/prefix/"
account-api-url: "http://127.0.0.1:48387"
enabled: true
priority: 3
store:
  type: github
`))
	if err != nil {
		t.Fatalf("parseConfig valid yaml: %v", err)
	}
	if cfg.BaseURL != "https://example.com/prefix" || cfg.AccountAPIURL != "http://127.0.0.1:48387" {
		t.Fatalf("normalized config = %+v", cfg)
	}

	rejected := []string{
		"base-url: http://example.com",
		"base-url: ftp://example.com",
		"base-url: https://user:pass@example.com",
		"base-url: https://example.com?x=1",
		"base-url: https://example.com#frag",
		"base-url: /relative",
		"account-api-url: http://192.168.1.5:8080",
		"unknown-key: 1",
		"base-url: [",
		"base-url: https://a.example\n---\nbase-url: https://b.example",
	}
	for _, input := range rejected {
		if _, err := parseConfig([]byte(input)); err == nil {
			t.Errorf("parseConfig(%q) accepted invalid config", input)
		}
	}

	for _, loopback := range []string{"http://localhost:1234", "http://127.0.0.1:1234", "http://[::1]:1234"} {
		if _, err := parseConfig([]byte("base-url: " + loopback)); err != nil {
			t.Errorf("loopback %q rejected: %v", loopback, err)
		}
	}
}

func TestModeURLMapping(t *testing.T) {
	cfg := Config{BaseURL: "https://amr-link.open-design.ai/", AccountAPIURL: DefaultAccountAPIURL}
	cases := []struct {
		mode     string
		provider string
		baseURL  string
	}{
		{modeChat, ProviderID, "https://amr-link.open-design.ai/v1"},
		{modeResponses, "codex", "https://amr-link.open-design.ai/v1"},
		{modeMessages, "claude", "https://amr-link.open-design.ai"},
	}
	for _, tc := range cases {
		if got := providerForMode(tc.mode); got != tc.provider {
			t.Errorf("providerForMode(%q) = %q, want %q", tc.mode, got, tc.provider)
		}
		if got := modelBaseURL(cfg, tc.mode); got != tc.baseURL {
			t.Errorf("modelBaseURL(%q) = %q, want %q", tc.mode, got, tc.baseURL)
		}
	}
	if got := modelsURL(cfg); got != "https://amr-link.open-design.ai/v1/models" {
		t.Fatalf("modelsURL = %q", got)
	}
	if got := accountAPIURL(cfg, ""); got != DefaultAccountAPIURL {
		t.Fatalf("accountAPIURL default = %q", got)
	}
	if got := accountAPIURL(cfg, "https://custom.open-design.ai"); got != "https://custom.open-design.ai" {
		t.Fatalf("accountAPIURL stored = %q", got)
	}
	if got := accountAPIURL(cfg, "https://evil.example"); got != DefaultAccountAPIURL {
		t.Fatal("untrusted HTTPS account origin")
	}
	if got := accountAPIURL(cfg, "http://evil.example"); got != DefaultAccountAPIURL {
		t.Fatalf("accountAPIURL accepted untrusted stored URL: %q", got)
	}
}

func TestSanitizeAccountURL(t *testing.T) {
	cfg := Config{BaseURL: "https://amr-link.open-design.ai", AccountAPIURL: "https://amr-api.open-design.ai"}
	accepted := []string{
		"https://open-design.ai",
		"https://amr-api.open-design.ai",
		"https://sub.open-design.ai/path",
		"https://amr-api.open-design.ai/",
	}
	for _, raw := range accepted {
		if got := sanitizeAccountURL(cfg, raw); got == "" {
			t.Errorf("sanitizeAccountURL(%q) rejected", raw)
		}
	}
	rejected := []string{
		"",
		"http://amr-api.open-design.ai",
		"https://open-design.ai.evil.com",
		"https://evil-open-design.ai",
		"https://example.com",
		"javascript:alert(1)",
	}
	for _, raw := range rejected {
		if got := sanitizeAccountURL(cfg, raw); got != "" {
			t.Errorf("sanitizeAccountURL(%q) = %q, want empty", raw, got)
		}
	}
	loopbackCfg := Config{BaseURL: "http://127.0.0.1:48387", AccountAPIURL: "http://127.0.0.1:48387"}
	if got := sanitizeAccountURL(loopbackCfg, "http://127.0.0.1:48387"); got != "http://127.0.0.1:48387" {
		t.Errorf("configured loopback origin rejected: %q", got)
	}
	if got := sanitizeAccountURL(loopbackCfg, "http://localhost:48387"); got != "" {
		t.Errorf("unconfigured loopback origin accepted: %q", got)
	}
	if !strings.HasPrefix(sanitizeAccountURL(cfg, "https://open-design.ai/"), "https://open-design.ai") {
		t.Fatal("official origin was not normalized")
	}
}
