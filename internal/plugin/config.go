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

// DefaultBaseURL is the default OpenDesign model gateway origin.
const DefaultBaseURL = "https://amr-link.open-design.ai"

// DefaultAccountAPIURL is the default OpenDesign account API origin.
const DefaultAccountAPIURL = "https://amr-api.open-design.ai"

// Config is one immutable plugin configuration snapshot.
type Config struct {
	BaseURL       string
	AccountAPIURL string
}

func defaultConfig() Config {
	return Config{BaseURL: DefaultBaseURL, AccountAPIURL: DefaultAccountAPIURL}
}

type rawConfig struct {
	BaseURL       string    `yaml:"base-url"`
	AccountAPIURL string    `yaml:"account-api-url"`
	Enabled       *bool     `yaml:"enabled"`
	Priority      *int      `yaml:"priority"`
	Store         yaml.Node `yaml:"store"`
	// Mode is a leftover key from earlier releases and is ignored.
	Mode yaml.Node `yaml:"mode"`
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

// ModelBaseURL is the chat base_url attribute for every account.
func (c Config) ModelBaseURL() string {
	return c.BaseURL + "/v1"
}

// ResolveAccountAPIURL returns the account API of a stored account: its own URL
// when trusted, otherwise the configured one.
func (c Config) ResolveAccountAPIURL(stored string) string {
	if trusted := c.TrustedAccountURL(stored); trusted != "" {
		return trusted
	}
	return c.AccountAPIURL
}

// TrustedAccountURL returns raw when account keys may be sent to it: an
// official OpenDesign host or a configured origin. Otherwise it returns "".
func (c Config) TrustedAccountURL(raw string) string {
	normalized, err := validateOriginURL(raw, "url")
	if err != nil {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return ""
	}
	if host := parsed.Hostname(); parsed.Scheme == "https" && (host == "open-design.ai" || strings.HasSuffix(host, ".open-design.ai")) {
		return normalized
	}
	for _, configured := range []string{c.AccountAPIURL, c.BaseURL} {
		if trusted, err := url.Parse(configured); err == nil && trusted.Scheme == parsed.Scheme && trusted.Host == parsed.Host {
			return normalized
		}
	}
	return ""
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
