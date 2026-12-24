package plugin

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestParseModelsResponseFiltersAndMaps(t *testing.T) {
	body := `{"data":[
		{"id":"b-model","enabled":true,"context_length":128000,"max_completion_tokens":4096,"input_modalities":["text","image"],"supports_reasoning":true,"owned_by":"od"},
		{"id":"a-model","enabled":false},
		{"id":"image-only","architecture":{"output_modalities":["image"]}},
		{"id":"arch-model","architecture":{"input_modalities":["text"],"output_modalities":["text"]},"metadata":{"context_limit":1000,"output_budget":200,"supports_reasoning":true}},
		{"id":"b-model","enabled":true,"context_length":1},
		{"id":"","enabled":true},
		{"id":"bad\u0001id"},
		{"id":"audio-model","architecture":{"input_modalities":["audio"]},"enabled":null}
	]}`
	models, err := parseModelsResponse([]byte(body))
	if err != nil {
		t.Fatalf("parseModelsResponse: %v", err)
	}
	if len(models) != 3 {
		t.Fatalf("models = %d (%+v), want 3", len(models), models)
	}
	gotIDs := make([]string, 0, len(models))
	for _, model := range models {
		gotIDs = append(gotIDs, model.ID)
	}
	if strings.Join(gotIDs, ",") != "arch-model,audio-model,b-model" {
		t.Fatalf("sorted ids = %v", gotIDs)
	}
	byID := map[string]pluginapi.ModelInfo{}
	for _, model := range models {
		byID[model.ID] = model
	}
	b := byID["b-model"]
	if b.ContextLength != 128000 || b.MaxCompletionTokens != 4096 || b.OwnedBy != "od" {
		t.Fatalf("b-model fields = %+v", b)
	}
	if strings.Join(b.SupportedInputModalities, ",") != "text,image" || strings.Join(b.SupportedOutputModalities, ",") != "text" {
		t.Fatalf("b-model modalities = %+v", b)
	}
	if b.Thinking == nil || strings.Join(b.Thinking.Levels, ",") != "low,medium,high" {
		t.Fatalf("b-model thinking = %+v", b.Thinking)
	}
	arch := byID["arch-model"]
	if arch.ContextLength != 1000 || arch.MaxCompletionTokens != 200 || arch.Thinking == nil || arch.OwnedBy != AuthIdentifier {
		t.Fatalf("arch-model fallbacks = %+v", arch)
	}
	audio := byID["audio-model"]
	if strings.Join(audio.SupportedInputModalities, ",") != "audio" || audio.Thinking != nil {
		t.Fatalf("audio-model = %+v", audio)
	}

	if _, err := parseModelsResponse([]byte(`{"object":"list"}`)); err == nil {
		t.Fatal("missing data accepted")
	}
	if _, err := parseModelsResponse([]byte(`not json`)); err == nil {
		t.Fatal("invalid json accepted")
	}
	tooMany := `{"data":[` + strings.Repeat(`{"id":"m"},`, maxModelEntries+1) + `{"id":"last"}]}`
	if _, err := parseModelsResponse([]byte(tooMany)); err == nil {
		t.Fatal("too many model entries accepted")
	}
	huge := `{"data":[{"id":"m"}],"pad":"` + strings.Repeat("x", maxCatalogBytes) + `"}`
	if _, err := parseModelsResponse([]byte(huge)); err == nil {
		t.Fatal("oversized model body accepted")
	}
}

func TestCatalogDigestTracksChanges(t *testing.T) {
	one, _ := parseModelsResponse([]byte(`{"data":[{"id":"m1"}]}`))
	two, _ := parseModelsResponse([]byte(`{"data":[{"id":"m2"}]}`))
	same, _ := parseModelsResponse([]byte(`{"data":[{"id":"m1"}]}`))
	if catalogDigest(one) == catalogDigest(two) {
		t.Fatal("digest did not change when model list changed")
	}
	if catalogDigest(one) != catalogDigest(same) {
		t.Fatal("digest unstable for identical lists")
	}
}

func modelsForAuthCall(t *testing.T, m *Manager, authID, provider string, raw []byte, metadata, attributes map[string]string) (pluginapi.ModelResponse, bool, string) {
	t.Helper()
	if metadata == nil {
		metadata = map[string]string{}
	}
	if attributes == nil {
		attributes = map[string]string{}
	}
	req := rpcAuthModelRequest{
		AuthModelRequest: pluginapi.AuthModelRequest{
			AuthID:       authID,
			AuthProvider: provider,
			StorageJSON:  raw,
			Metadata:     map[string]any{"mode": modeChat, "oauth_provider": AuthIdentifier},
			Attributes:   map[string]string{"api_key": "sk-amr-key", "oauth_provider": AuthIdentifier, "path": "/auth/" + authID},
		},
		HostCallbackID: "cb",
	}
	for key, value := range metadata {
		req.Metadata[key] = value
	}
	for key, value := range attributes {
		req.Attributes[key] = value
	}
	encoded, _ := json.Marshal(req)
	resp, err := m.handleModelsForAuth(encoded)
	if err != nil {
		t.Fatalf("handleModelsForAuth: %v", err)
	}
	ok, result, code := decodeTestEnvelope(t, resp)
	if !ok {
		return pluginapi.ModelResponse{}, false, code
	}
	var out pluginapi.ModelResponse
	if err := json.Unmarshal(result, &out); err != nil {
		t.Fatalf("decode model response: %v", err)
	}
	return out, true, ""
}

func TestModelsForAuthForeignReturnsNonMatchingProvider(t *testing.T) {
	host := newFakeHost()
	host.httpFn = func(string, string, http.Header, []byte) (pluginapi.HTTPResponse, error) {
		t.Fatal("foreign auth triggered model discovery")
		return pluginapi.HTTPResponse{}, nil
	}
	m := newTestManager(host)
	encoded, _ := json.Marshal(rpcAuthModelRequest{AuthModelRequest: pluginapi.AuthModelRequest{
		AuthID:       "real-codex.json",
		AuthProvider: "codex",
		StorageJSON:  []byte(`{"type":"codex","access_token":"tok"}`),
		Metadata:     map[string]any{"type": "codex"},
		Attributes:   map[string]string{"base_url": "https://chatgpt.com/backend-api/codex"},
	}})
	resp, err := m.handleModelsForAuth(encoded)
	if err != nil {
		t.Fatalf("handleModelsForAuth: %v", err)
	}
	ok, result, _ := decodeTestEnvelope(t, resp)
	if !ok {
		t.Fatal("foreign model discovery returned error")
	}
	var out pluginapi.ModelResponse
	if err := json.Unmarshal(result, &out); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if out.Provider != modelNoneProvider {
		t.Fatalf("foreign provider = %q, want non-matching %q", out.Provider, modelNoneProvider)
	}
	if len(out.Models) != 0 {
		t.Fatalf("foreign auth got models: %+v", out.Models)
	}
	if len(host.saveLog()) != 0 {
		t.Fatal("foreign auth triggered auth save")
	}
}

// catalogHarness mirrors CPA: saving an auth file re-registers its models.
type catalogHarness struct {
	t      *testing.T
	m      *Manager
	host   *fakeHost
	clock  *testClock
	mu     sync.Mutex
	status int
	body   string
	calls  int
}

const catalogTestAuth = "opendesign-a.json"

func newCatalogHarness(t *testing.T) *catalogHarness {
	h := &catalogHarness{t: t, host: newFakeHost(), clock: newTestClock(), status: http.StatusOK, body: `{"data":[{"id":"a"}]}`}
	h.host.httpFn = func(method, target string, headers http.Header, _ []byte) (pluginapi.HTTPResponse, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.calls++
		if method != http.MethodGet || target != "https://amr-link.open-design.ai/v1/models" || bearerOf(headers) != "Bearer sk-amr-key" {
			t.Errorf("unexpected catalog request %s %s", method, target)
		}
		return pluginapi.HTTPResponse{StatusCode: h.status, Body: []byte(h.body)}, nil
	}
	h.host.setFiles([]pluginapi.HostAuthFileEntry{{AuthIndex: "idx-1", ID: catalogTestAuth, Name: catalogTestAuth, Provider: ProviderID}},
		map[string][]byte{"idx-1": []byte(`{"type":"opendesign","oauth_provider":"opendesign","mode":"chat","api_key":"sk-amr-key"}`)})
	h.m = newTestManager(h.host)
	h.m.now = h.clock.Now
	return h
}

func (h *catalogHarness) register() []pluginapi.ModelInfo {
	h.t.Helper()
	raw, _, _, _ := h.m.authRecord(catalogTestAuth)
	out, ok, code := modelsForAuthCall(h.t, h.m, catalogTestAuth, ProviderID, raw, nil, nil)
	if !ok {
		h.t.Fatalf("model discovery failed: %s", code)
	}
	return out.Models
}

func (h *catalogHarness) expect(step string, calls, saves int) {
	h.t.Helper()
	if h.calls != calls || len(h.host.saveLog()) != saves {
		h.t.Fatalf("%s: calls=%d saves=%d, want %d/%d", step, h.calls, len(h.host.saveLog()), calls, saves)
	}
}

func TestCatalogSavesOnlyWhenRegisteredListChanges(t *testing.T) {
	h := newCatalogHarness(t)
	if got := h.register(); len(got) != 1 {
		t.Fatalf("models = %+v", got)
	}
	h.register()
	h.expect("registration never saves", 1, 0)

	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	h.expect("unchanged hourly check", 2, 0)

	h.body = `{"data":[{"id":"a"},{"id":"b"}]}`
	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	h.expect("changed list", 3, 1)
	save, _ := h.host.lastSave()
	fields, _ := decodeRawObject(save.JSON)
	if rawIntField(fields, modelRevisionField) != 1 || rawStringValue(fields, apiKeyField) != "sk-amr-key" {
		t.Fatalf("saved record = %s", save.JSON)
	}
	if got := h.register(); len(got) != 2 {
		t.Fatalf("re-registered models = %+v", got)
	}
	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	h.expect("no save loop", 4, 1)
}

func TestCatalogRecoversFromFailedStartup(t *testing.T) {
	h := newCatalogHarness(t)
	h.status = http.StatusBadGateway
	if got := h.register(); len(got) != 0 {
		t.Fatalf("models = %+v", got)
	}
	h.clock.Advance(10 * time.Second)
	h.m.tickCatalogs()
	h.expect("inside backoff", 1, 0)

	h.status = http.StatusOK
	h.clock.Advance(10 * time.Second)
	h.m.tickCatalogs()
	h.expect("recovered list must be published", 2, 1)
	if got := h.register(); len(got) != 1 {
		t.Fatalf("models after recovery = %+v", got)
	}

	h.status = http.StatusBadGateway
	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	if got := h.register(); len(got) != 1 {
		t.Fatal("later failure dropped the last good list")
	}
	h.expect("failure never saves", 3, 1)
}

func TestCatalogForgetsDeletedAccount(t *testing.T) {
	h := newCatalogHarness(t)
	h.register()
	h.host.setFiles(nil, nil)
	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	h.clock.Advance(61 * time.Minute)
	h.m.tickCatalogs()
	h.expect("deleted account", 1, 0)
	if len(h.m.catalogs) != 0 {
		t.Fatal("deleted account is still tracked")
	}
}

func TestCatalogRefreshDoesNotUndoConcurrentEdits(t *testing.T) {
	for _, deleted := range []bool{false, true} {
		h := newCatalogHarness(t)
		h.register()
		h.clock.Advance(61 * time.Minute)
		h.host.httpFn = func(string, string, http.Header, []byte) (pluginapi.HTTPResponse, error) {
			if deleted {
				h.host.setFiles(nil, nil)
			} else {
				h.host.setFiles([]pluginapi.HostAuthFileEntry{{AuthIndex: "idx-1", ID: catalogTestAuth, Name: catalogTestAuth}}, map[string][]byte{"idx-1": []byte(`{"type":"opendesign","api_key":"sk-amr-key","mode":"messages","disabled":true}`)})
			}
			return pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"new"}]}`)}, nil
		}
		h.m.tickCatalogs()
		save, ok := h.host.lastSave()
		if deleted {
			if ok {
				t.Error("refresh recreated deleted account")
			}
			continue
		}
		fields, _ := decodeRawObject(save.JSON)
		if !ok || !rawBoolValue(fields, disabledField) || rawStringValue(fields, modeField) != modeMessages {
			t.Error("refresh overwrote concurrent changes")
		}
	}
}
