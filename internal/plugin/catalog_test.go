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

func registerModels(t *testing.T, m *Manager, authID string, file []byte) pluginapi.ModelResponse {
	t.Helper()
	request, _ := json.Marshal(pluginapi.AuthModelRequest{AuthID: authID, StorageJSON: file})
	response, err := m.handleModelsForAuth(request)
	if err != nil {
		t.Fatal(err)
	}
	ok, result, code := decodeTestEnvelope(t, response)
	if !ok {
		t.Fatalf("model discovery failed: %s", code)
	}
	var out pluginapi.ModelResponse
	if err := json.Unmarshal(result, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestModelsOfOtherProvidersAreLeftToCPA(t *testing.T) {
	host := newFakeHost()
	out := registerModels(t, newTestManager(host), "codex.json", []byte(`{"type":"codex","access_token":"tok"}`))
	if out.Provider != noModelsProvider || len(out.Models) != 0 || len(host.callLog()) != 0 {
		t.Fatalf("response = %+v calls=%v", out, host.callLog())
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
		map[string][]byte{"idx-1": []byte(`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-key"}`)})
	h.m = newTestManager(h.host)
	h.m.now = h.clock.Now
	return h
}

func (h *catalogHarness) register() []pluginapi.ModelInfo {
	h.t.Helper()
	record, err := h.m.readAccount(catalogTestAuth)
	if err != nil {
		h.t.Fatal(err)
	}
	return registerModels(h.t, h.m, catalogTestAuth, record.Raw()).Models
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
	h.m.refreshDueCatalogs()
	h.expect("unchanged hourly check", 2, 0)

	h.body = `{"data":[{"id":"a"},{"id":"b"}]}`
	h.clock.Advance(61 * time.Minute)
	h.m.refreshDueCatalogs()
	h.expect("changed list", 3, 1)
	save, _ := h.host.lastSave()
	if !strings.Contains(string(save.JSON), `"model_revision":1`) || !strings.Contains(string(save.JSON), `"api_key":"sk-amr-key"`) {
		t.Fatalf("saved file = %s", save.JSON)
	}
	if got := h.register(); len(got) != 2 {
		t.Fatalf("re-registered models = %+v", got)
	}
	h.clock.Advance(61 * time.Minute)
	h.m.refreshDueCatalogs()
	h.expect("no save loop", 4, 1)
}

func TestCatalogRecoversFromFailedStartup(t *testing.T) {
	h := newCatalogHarness(t)
	h.status = http.StatusBadGateway
	if got := h.register(); len(got) != 0 {
		t.Fatalf("models = %+v", got)
	}
	h.status = http.StatusOK
	h.clock.Advance(10 * time.Second)
	h.m.refreshDueCatalogs()
	h.expect("failed recovery publishes list", 2, 1)
	if got := h.register(); len(got) != 1 {
		t.Fatalf("models after recovery = %+v", got)
	}

	h.status = http.StatusBadGateway
	h.clock.Advance(61 * time.Minute)
	h.m.refreshDueCatalogs()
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
	h.m.refreshDueCatalogs()
	h.clock.Advance(61 * time.Minute)
	h.m.refreshDueCatalogs()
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
				h.host.setFiles([]pluginapi.HostAuthFileEntry{{AuthIndex: "idx-1", ID: catalogTestAuth, Name: catalogTestAuth}}, map[string][]byte{"idx-1": []byte(`{"type":"openai-compatible-opendesign","oauth_provider":"opendesign","api_key":"sk-amr-key","disabled":true}`)})
			}
			return pluginapi.HTTPResponse{StatusCode: 200, Body: []byte(`{"data":[{"id":"new"}]}`)}, nil
		}
		h.m.refreshDueCatalogs()
		save, ok := h.host.lastSave()
		if deleted {
			if ok {
				t.Error("refresh recreated deleted account")
			}
			continue
		}
		var fields map[string]any
		_ = json.Unmarshal(save.JSON, &fields)
		if !ok || fields["disabled"] != true {
			t.Error("refresh overwrote concurrent changes")
		}
	}
}

func TestCatalogRetriesWhenCPACannotSaveTheChange(t *testing.T) {
	h := newCatalogHarness(t)
	h.register()
	h.body = `{"data":[{"id":"b"}]}`
	h.host.setSaveError(errFakeTransport)
	h.clock.Advance(61 * time.Minute)
	h.m.refreshDueCatalogs()
	h.host.setSaveError(nil)
	h.clock.Advance(10 * time.Second)
	h.m.refreshDueCatalogs()
	h.expect("retry after failed save", 3, 1)
}
