package plugin

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config is one immutable plugin configuration snapshot.
type Config struct {
	BaseURL       string
	AccountAPIURL string
}

func defaultConfig() Config {
	return Config{
		BaseURL:       DefaultBaseURL,
		AccountAPIURL: DefaultAccountAPIURL,
	}
}

type rawConfig struct {
	BaseURL       string    `yaml:"base-url"`
	AccountAPIURL string    `yaml:"account-api-url"`
	Enabled       *bool     `yaml:"enabled"`
	Priority      *int      `yaml:"priority"`
	Store         yaml.Node `yaml:"store"`
}

// parseConfig decodes and validates the lifecycle config YAML. Host-owned keys
// (enabled, priority, store) are tolerated and ignored; unknown keys fail closed.
func parseConfig(configYAML []byte) (Config, error) {
	cfg := defaultConfig()
	trimmed := bytes.TrimSpace(configYAML)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("{}")) {
		return cfg, nil
	}
	var raw rawConfig
	dec := yaml.NewDecoder(bytes.NewReader(configYAML))
	dec.KnownFields(true)
	if err := dec.Decode(&raw); err != nil {
		return Config{}, errors.New("invalid config yaml")
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return Config{}, errors.New("invalid config yaml")
	}
	if value := strings.TrimSpace(raw.BaseURL); value != "" {
		normalized, err := validateOriginURL(value, "base-url")
		if err != nil {
			return Config{}, err
		}
		cfg.BaseURL = normalized
	}
	if value := strings.TrimSpace(raw.AccountAPIURL); value != "" {
		normalized, err := validateOriginURL(value, "account-api-url")
		if err != nil {
			return Config{}, err
		}
		cfg.AccountAPIURL = normalized
	}
	return cfg, nil
}

// validateOriginURL accepts https origins (optionally with a path prefix) and
// plain http only for loopback hosts used by local tests.
func validateOriginURL(raw, field string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.Opaque != "" {
		return "", fmt.Errorf("%s must be an absolute URL", field)
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", fmt.Errorf("%s must not contain userinfo, query or fragment", field)
	}
	scheme := strings.ToLower(parsed.Scheme)
	host := strings.ToLower(parsed.Hostname())
	if scheme != "https" {
		if scheme != "http" || !isLoopbackHost(host) {
			return "", fmt.Errorf("%s must use https (http is only allowed for loopback hosts)", field)
		}
	}
	if host == "" {
		return "", fmt.Errorf("%s must include a host", field)
	}
	parsed.Scheme = scheme
	parsed.Host = strings.ToLower(parsed.Host)
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return strings.TrimRight(parsed.String(), "/"), nil
}

func isLoopbackHost(host string) bool {
	switch strings.ToLower(strings.Trim(host, "[]")) {
	case "localhost", "127.0.0.1", "::1":
		return true
	default:
		return false
	}
}

// providerForMode maps an account mode to the CPA runtime provider key.
func providerForMode(mode string) string {
	switch mode {
	case modeResponses:
		return "codex"
	case modeMessages:
		return "claude"
	default:
		return ProviderID
	}
}

// modelBaseURL is the auth base_url attribute for one account mode.
func modelBaseURL(cfg Config, mode string) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	if mode == modeMessages {
		return base
	}
	return base + "/v1"
}

// modelsURL is the model catalog endpoint.
func modelsURL(cfg Config) string {
	base := strings.TrimRight(strings.TrimSpace(cfg.BaseURL), "/")
	if base == "" {
		base = DefaultBaseURL
	}
	return base + "/v1/models"
}

func accountAPIURL(cfg Config, stored string) string {
	if stored = strings.TrimSpace(stored); stored != "" {
		if _, err := validateOriginURL(stored, "api_url"); err == nil {
			return stored
		}
	}
	if value := strings.TrimSpace(cfg.AccountAPIURL); value != "" {
		return value
	}
	return DefaultAccountAPIURL
}

func urlParse(raw string) (*url.URL, error) {
	return url.Parse(raw)
}

func originString(parsed *url.URL) string {
	if parsed == nil || parsed.Scheme == "" || parsed.Host == "" {
		return ""
	}
	return strings.ToLower(parsed.Scheme) + "://" + strings.ToLower(parsed.Host)
}
