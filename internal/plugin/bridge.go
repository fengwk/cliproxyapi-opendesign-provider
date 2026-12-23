package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// RawCaller issues one host callback RPC and returns the raw envelope bytes.
// It is satisfied by the C ABI shim in main.go and by fakes in tests.
type RawCaller func(method string, payload []byte) ([]byte, error)

// HostError is a decoded host callback failure. Host-provided text is never
// retained: only the plugin-owned method name and HTTP status survive.
type HostError struct {
	Method     string
	Code       string
	Message    string
	Retryable  bool
	HTTPStatus int
}

func (e *HostError) Error() string {
	if e == nil {
		return ""
	}
	if e.Method == "" {
		return "host callback failed"
	}
	return fmt.Sprintf("host callback %s failed", e.Method)
}

// Bridge wraps the host callback ABI with typed helpers. A single Bridge is
// safe for concurrent use.
type Bridge struct {
	call RawCaller
}

// NewBridge returns a bridge over the supplied raw caller.
func NewBridge(call RawCaller) *Bridge {
	return &Bridge{call: call}
}

func (b *Bridge) invoke(method string, request any, out any) error {
	if b == nil || b.call == nil {
		return fmt.Errorf("host bridge is unavailable")
	}
	var payload []byte
	if request != nil {
		encoded, errMarshal := json.Marshal(request)
		if errMarshal != nil {
			return fmt.Errorf("encode %s request", method)
		}
		payload = encoded
	}
	raw, errCall := b.call(method, payload)
	if errCall != nil {
		return &HostError{Method: method, Code: "host_call_failed", Message: "host callback failed"}
	}
	var env pluginabi.Envelope
	if errUnmarshal := json.Unmarshal(raw, &env); errUnmarshal != nil {
		return fmt.Errorf("decode %s response", method)
	}
	if !env.OK {
		hostErr := &HostError{Method: method, Code: "host_call_failed", Message: "host callback failed"}
		if env.Error != nil {
			hostErr.Retryable = env.Error.Retryable
			hostErr.HTTPStatus = env.Error.HTTPStatus
			hostErr.Code = env.Error.Code
		}
		return hostErr
	}
	if out != nil && len(env.Result) > 0 {
		if errUnmarshal := json.Unmarshal(env.Result, out); errUnmarshal != nil {
			return fmt.Errorf("decode %s result", method)
		}
	}
	return nil
}

// OperationOpen registers one cancellable host HTTP operation.
func (b *Bridge) OperationOpen(callbackID string) (string, error) {
	req := struct {
		HostCallbackID string `json:"host_callback_id,omitempty"`
	}{HostCallbackID: callbackID}
	var resp struct {
		OperationID string `json:"operation_id"`
	}
	if err := b.invoke(pluginabi.MethodHostHTTPOperationOpen, req, &resp); err != nil {
		return "", err
	}
	return resp.OperationID, nil
}

// Cancel interrupts a blocked host HTTP operation.
func (b *Bridge) Cancel(callbackID, operationID string) {
	if operationID == "" {
		return
	}
	req := struct {
		HostCallbackID string `json:"host_callback_id,omitempty"`
		OperationID    string `json:"operation_id"`
	}{HostCallbackID: callbackID, OperationID: operationID}
	_ = b.invoke(pluginabi.MethodHostHTTPCancel, req, nil)
}

type httpDoRequest struct {
	HostCallbackID string      `json:"host_callback_id,omitempty"`
	OperationID    string      `json:"operation_id,omitempty"`
	Method         string      `json:"method,omitempty"`
	URL            string      `json:"url,omitempty"`
	Headers        http.Header `json:"headers,omitempty"`
	Body           []byte      `json:"body,omitempty"`
}

// HTTPDo performs a non-streaming upstream HTTP request through the host.
func (b *Bridge) HTTPDo(method, targetURL string, headers http.Header, body []byte, callbackID, operationID string) (pluginapi.HTTPResponse, error) {
	req := httpDoRequest{
		Method:         method,
		URL:            targetURL,
		Headers:        headers,
		Body:           body,
		HostCallbackID: callbackID,
		OperationID:    operationID,
	}
	var resp pluginapi.HTTPResponse
	err := b.invoke(pluginabi.MethodHostHTTPDo, req, &resp)
	return resp, err
}

// Log forwards a structured log line to the host. Key material must never be
// placed in message or fields.
func (b *Bridge) Log(level, message string, fields map[string]any) {
	req := map[string]any{"level": level, "message": message}
	if len(fields) > 0 {
		req["fields"] = fields
	}
	_ = b.invoke(pluginabi.MethodHostLog, req, nil)
}

// AuthList returns every credential known to the host.
func (b *Bridge) AuthList() ([]pluginapi.HostAuthFileEntry, error) {
	var resp struct {
		Files []pluginapi.HostAuthFileEntry `json:"files"`
	}
	if err := b.invoke(pluginabi.MethodHostAuthList, struct{}{}, &resp); err != nil {
		return nil, err
	}
	return resp.Files, nil
}

// AuthGet reads one physical auth file through the host callback.
func (b *Bridge) AuthGet(authIndex string) (pluginapi.HostAuthGetResponse, error) {
	var resp pluginapi.HostAuthGetResponse
	err := b.invoke(pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: authIndex}, &resp)
	return resp, err
}

// AuthSave persists one physical auth file. jsonBody must be a raw JSON object.
func (b *Bridge) AuthSave(name string, jsonBody json.RawMessage) error {
	req := struct {
		Name string          `json:"name"`
		JSON json.RawMessage `json:"json"`
	}{Name: name, JSON: jsonBody}
	return b.invoke(pluginabi.MethodHostAuthSave, req, nil)
}

// AuthModels returns the models registered in CPA for each credential.
func (b *Bridge) AuthModels() ([]pluginapi.HostAuthModels, error) {
	var resp pluginapi.HostAuthModelsResponse
	err := b.invoke(pluginabi.MethodHostAuthModels, pluginapi.HostAuthModelsRequest{}, &resp)
	return resp.Credentials, err
}
