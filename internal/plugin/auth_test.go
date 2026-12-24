package plugin

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func parseFile(t *testing.T, m *Manager, provider, raw string) (pluginapi.AuthParseResponse, string) {
	t.Helper()
	request, _ := json.Marshal(pluginapi.AuthParseRequest{Provider: provider, FileName: "account.json", RawJSON: []byte(raw)})
	response, err := m.HandleCall(pluginabi.MethodAuthParse, request)
	if err != nil {
		t.Fatal(err)
	}
	_, result, code := decodeTestEnvelope(t, response)
	var out pluginapi.AuthParseResponse
	_ = json.Unmarshal(result, &out)
	return out, code
}

func TestAuthParseLoadsEveryOpenDesignFileAsChat(t *testing.T) {
	for _, raw := range []string{
		`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-key","control_key":"ck","disabled":true,"prefix":"od"}`,
		`{"type":"codex","oauth_provider":"opendesign","mode":"responses","api_key":"sk-amr-key","control_key":"ck","disabled":true,"prefix":"od"}`,
		`{"type":"claude","oauth_provider":"opendesign","mode":"messages","api_key":"sk-amr-key","control_key":"ck","disabled":true,"prefix":"od"}`,
	} {
		out, code := parseFile(t, newTestManager(newFakeHost()), "", raw)
		auth := out.Auth
		if code != "" || !out.Handled || auth.Provider != ProviderID || auth.ID != "account.json" || !auth.Disabled || auth.Prefix != "od" {
			t.Fatalf("%s\nparsed as %+v code=%q", raw, auth, code)
		}
		if auth.Attributes["base_url"] != DefaultBaseURL+"/v1" || auth.Attributes["api_key"] != "sk-amr-key" || auth.Attributes["auth_kind"] != "oauth" {
			t.Fatalf("attributes = %v", auth.Attributes)
		}
		// CPA shows metadata in its API; keys must stay out of it.
		if metadata, _ := json.Marshal(auth.Metadata); strings.Contains(string(metadata), "sk-amr-key") || strings.Contains(string(metadata), `"ck"`) {
			t.Fatalf("metadata exposes keys: %s", metadata)
		}
	}
}

func TestAuthParseLeavesOtherProvidersAlone(t *testing.T) {
	m := newTestManager(newFakeHost())
	for _, raw := range []string{`{"type":"codex","access_token":"x"}`, `{"type":"claude","access_token":"x"}`, `{"api_key":"x"}`, `{`} {
		if out, code := parseFile(t, m, "codex", raw); out.Handled || code != "" {
			t.Errorf("claimed %s (code=%q)", raw, code)
		}
	}
	for _, raw := range []string{`{`, `{"type":"opendesign"}`, `{"type":"opendesign","api_key":"has space"}`} {
		if _, code := parseFile(t, m, AuthIdentifier, raw); code == "" {
			t.Errorf("invalid OpenDesign file accepted: %s", raw)
		}
	}
}

func TestLegacyFilesAreSavedAndRetried(t *testing.T) {
	const legacyFile = `{"type":"codex","oauth_provider":"opendesign","mode":"responses","api_key":"sk-amr-key","note":"keep"}`
	host := newFakeHost()
	host.setFiles([]pluginapi.HostAuthFileEntry{
		{AuthIndex: "native", Name: "codex.json", Provider: "codex"}, // reading it fails: no content
		{AuthIndex: "old", Name: "account.json", Provider: ProviderID},
	}, map[string][]byte{"old": []byte(legacyFile)})
	m := newTestManager(host)

	m.upgradeLegacyFiles()
	if len(host.callLog()) != 0 {
		t.Fatal("accounts were touched although no legacy file was seen")
	}
	parseFile(t, m, "", legacyFile)
	host.setSaveError(errFakeTransport)
	m.upgradeLegacyFiles()
	host.setSaveError(nil)
	m.upgradeLegacyFiles()
	m.upgradeLegacyFiles()
	saves := host.saveLog()
	if len(saves) != 1 || saves[0].Name != "account.json" {
		t.Fatalf("saves = %+v, want one successful retry", saves)
	}
	var fields map[string]any
	_ = json.Unmarshal(saves[0].JSON, &fields)
	if fields["type"] != ProviderID || fields["mode"] != nil || fields["note"] != "keep" {
		t.Fatalf("saved file = %s", saves[0].JSON)
	}
}

func TestKeyOnlyAccountIsNotOAuth(t *testing.T) {
	out, code := parseFile(t, newTestManager(newFakeHost()), ProviderID, `{"type":"opendesign","oauth_provider":"opendesign","api_key":"sk-amr-test"}`)
	if code != "" || !out.Handled || out.Auth.Attributes["auth_kind"] != "apikey" {
		t.Fatal("expected a key-only credential")
	}
}
