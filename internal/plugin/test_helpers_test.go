package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type savedAuthFile struct {
	Name string
	JSON []byte
}

type fakeHost struct {
	mu      sync.Mutex
	httpFn  func(method, target string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error)
	files   []pluginapi.HostAuthFileEntry
	raws    map[string][]byte
	saves   []savedAuthFile
	saveErr error
	calls   []string
}

func newFakeHost() *fakeHost {
	return &fakeHost{raws: map[string][]byte{}}
}

func (f *fakeHost) setFiles(entries []pluginapi.HostAuthFileEntry, raws map[string][]byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files = append([]pluginapi.HostAuthFileEntry(nil), entries...)
	f.raws = map[string][]byte{}
	for key, raw := range raws {
		f.raws[key] = append([]byte(nil), raw...)
	}
}

func (f *fakeHost) record(call string) {
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
}

func (f *fakeHost) callLog() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeHost) saveLog() []savedAuthFile {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]savedAuthFile(nil), f.saves...)
}

func (f *fakeHost) lastSave() (savedAuthFile, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.saves) == 0 {
		return savedAuthFile{}, false
	}
	return f.saves[len(f.saves)-1], true
}

func (f *fakeHost) setSaveError(err error) {
	f.mu.Lock()
	f.saveErr = err
	f.mu.Unlock()
}

func okResult(value any) ([]byte, error) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: raw})
}

func errorResultEnvelope(code, message string, status int) ([]byte, error) {
	return json.Marshal(map[string]any{
		"ok": false,
		"error": map[string]any{
			"code":        code,
			"message":     message,
			"http_status": status,
		},
	})
}

func (f *fakeHost) handle(method string, payload []byte) ([]byte, error) {
	switch method {
	case pluginabi.MethodHostHTTPOperationOpen:
		return okResult(map[string]string{"operation_id": "op-1"})
	case pluginabi.MethodHostHTTPCancel:
		return okResult(map[string]any{})
	case pluginabi.MethodHostHTTPDo:
		var req httpDoRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return errorResultEnvelope("invalid_request", "bad http request", 0)
		}
		f.record("http " + req.Method + " " + req.URL)
		if f.httpFn == nil {
			return okResult(pluginapi.HTTPResponse{StatusCode: http.StatusNotFound})
		}
		resp, err := f.httpFn(req.Method, req.URL, req.Headers, req.Body)
		if err != nil {
			return errorResultEnvelope("http_failed", "upstream failed", http.StatusBadGateway)
		}
		return okResult(resp)
	case pluginabi.MethodHostAuthList:
		f.mu.Lock()
		files := append([]pluginapi.HostAuthFileEntry(nil), f.files...)
		f.mu.Unlock()
		return okResult(map[string]any{"files": files})
	case pluginabi.MethodHostAuthGet:
		var req pluginapi.HostAuthGetRequest
		if err := json.Unmarshal(payload, &req); err != nil {
			return errorResultEnvelope("invalid_request", "bad get", 0)
		}
		f.mu.Lock()
		raw, ok := f.raws[req.AuthIndex]
		var name string
		for _, entry := range f.files {
			if entry.AuthIndex == req.AuthIndex {
				name = entry.Name
				break
			}
		}
		f.mu.Unlock()
		if !ok {
			return errorResultEnvelope("not_found", "auth not found", http.StatusNotFound)
		}
		return okResult(pluginapi.HostAuthGetResponse{
			AuthIndex: req.AuthIndex,
			Name:      name,
			JSON:      append([]byte(nil), raw...),
		})
	case pluginabi.MethodHostAuthSave:
		var req struct {
			Name string          `json:"name"`
			JSON json.RawMessage `json:"json"`
		}
		if err := json.Unmarshal(payload, &req); err != nil {
			return errorResultEnvelope("invalid_request", "bad save", 0)
		}
		f.record("save " + req.Name)
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.saveErr != nil {
			return errorResultEnvelope("save_failed", "save failed", 0)
		}
		f.saves = append(f.saves, savedAuthFile{Name: req.Name, JSON: append([]byte(nil), req.JSON...)})
		// Mirror the host: persist the file and update the in-memory listing.
		var savedFields map[string]any
		_ = json.Unmarshal(req.JSON, &savedFields)
		updated := false
		for i := range f.files {
			if f.files[i].Name == req.Name || f.files[i].ID == req.Name {
				f.raws[f.files[i].AuthIndex] = append([]byte(nil), req.JSON...)
				if authType, ok := savedFields["type"].(string); ok && authType != "" {
					f.files[i].Type = authType
					f.files[i].Provider = authType
				}
				updated = true
				break
			}
		}
		if !updated {
			authType, _ := savedFields["type"].(string)
			index := "saved-" + req.Name
			f.files = append(f.files, pluginapi.HostAuthFileEntry{
				AuthIndex: index, ID: req.Name, Name: req.Name, Type: authType, Provider: authType,
			})
			f.raws[index] = append([]byte(nil), req.JSON...)
		}
		return okResult(pluginapi.HostAuthSaveResponse{Name: req.Name, Path: "/auth/" + req.Name})
	case pluginabi.MethodHostLog:
		f.record("log")
		return okResult(map[string]any{})
	default:
		return errorResultEnvelope("unknown", "unknown callback", 0)
	}
}

func (f *fakeHost) rawCaller() RawCaller {
	return func(method string, payload []byte) ([]byte, error) {
		return f.handle(method, payload)
	}
}

func newTestManager(f *fakeHost) *Manager {
	return NewManager(NewBridge(f.rawCaller()))
}

func jsonResponse(status int, payload any) pluginapi.HTTPResponse {
	raw, _ := json.Marshal(payload)
	return pluginapi.HTTPResponse{StatusCode: status, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: raw}
}

func bearerOf(headers http.Header) string {
	return strings.TrimSpace(headers.Get("Authorization"))
}

var errFakeTransport = errors.New("fake transport error")

func decodeTestEnvelope(t *testing.T, raw []byte) (ok bool, result json.RawMessage, errCode string) {
	t.Helper()
	var env struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("decode envelope: %v (raw=%s)", err, raw)
	}
	if env.Error != nil {
		errCode = env.Error.Code
	}
	return env.OK, env.Result, errCode
}

type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func newTestClock() *testClock {
	return &testClock{now: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}
