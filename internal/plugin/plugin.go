// Package plugin implements the fengwk-cliproxyapi-opendesign-provider native
// plugin. It registers OpenDesign Cloud accounts with CLIProxyAPI and never
// forwards model traffic itself: CPA's built-in executors handle inference.
package plugin

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	// PluginID is the host-local plugin identifier and resource route prefix.
	PluginID = "fengwk-cliproxyapi-opendesign-provider"
	// PluginName is the human-readable name shown by the host store and menu.
	PluginName = "OpenDesign"
	// ProviderID is the OpenAI-compatible provider key used by chat-mode accounts.
	ProviderID = "openai-compatible-opendesign"
	// AuthIdentifier is the provider identifier used by CPA's native login flow.
	AuthIdentifier = "opendesign"
	// QuotaIdentifier is the quota provider identifier.
	QuotaIdentifier = "opendesign"
	// GitHubRepository is the project repository reported in plugin metadata.
	GitHubRepository = "https://github.com/fengwk/fengwk-cliproxyapi-opendesign-provider"
	// DefaultBaseURL is the default OpenDesign model gateway origin.
	DefaultBaseURL = "https://amr-link.open-design.ai"
	// DefaultAccountAPIURL is the default OpenDesign account API origin.
	DefaultAccountAPIURL = "https://amr-api.open-design.ai"
	// CompatName is the compatibility entry name for the OpenAI-compatible provider.
	CompatName = "opendesign"
	// modelNoneProvider is a deliberately non-matching provider key returned for
	// auth records owned by other providers so CPA keeps their native models.
	modelNoneProvider = "opendesign-none"
)

// Version is overridden at build time through -ldflags.
var Version = "0.1.0"

// minimumHostSchema is the oldest host plugin schema this plugin supports.
const minimumHostSchema uint32 = 6

// Metadata returns the plugin registration metadata.
func Metadata() pluginapi.Metadata {
	return pluginapi.Metadata{
		Name:             PluginName,
		Version:          Version,
		Author:           "fengwk",
		GitHubRepository: GitHubRepository,
		ConfigFields: []pluginapi.ConfigField{
			{
				Name:        "base-url",
				Type:        pluginapi.ConfigFieldTypeString,
				Description: "OpenDesign model gateway origin (default: " + DefaultBaseURL + "). /v1 is appended for chat/responses modes and model discovery; messages mode uses the origin without /v1.",
			},
			{
				Name:        "account-api-url",
				Type:        pluginapi.ConfigFieldTypeString,
				Description: "OpenDesign account API origin used for sign-in, quota and logout (default: " + DefaultAccountAPIURL + ").",
			},
		},
	}
}

type registrationCapabilities struct {
	AuthProvider  bool `json:"auth_provider"`
	ModelProvider bool `json:"model_provider"`
	QuotaProvider bool `json:"quota_provider"`
	ManagementAPI bool `json:"management_api"`
}

type registration struct {
	SchemaVersion uint32                   `json:"schema_version"`
	Metadata      pluginapi.Metadata       `json:"metadata"`
	Capabilities  registrationCapabilities `json:"capabilities"`
}

func registrationResponse(hostSchema uint32) (registration, error) {
	if hostSchema != 0 && hostSchema < minimumHostSchema {
		return registration{}, fmt.Errorf("host plugin schema v%d is unsupported; requires v%d or newer", hostSchema, minimumHostSchema)
	}
	schema := pluginabi.SchemaVersion
	if hostSchema != 0 && hostSchema < schema {
		schema = hostSchema
	}
	return registration{
		SchemaVersion: schema,
		Metadata:      Metadata(),
		Capabilities: registrationCapabilities{
			AuthProvider:  true,
			ModelProvider: true,
			QuotaProvider: true,
			ManagementAPI: true,
		},
	}, nil
}

// PluginError is a dispatch failure with a safe plugin-owned message.
type PluginError struct {
	Code       string
	Message    string
	HTTPStatus int
	Retryable  bool
}

func (e *PluginError) Error() string {
	if e == nil {
		return ""
	}
	return e.Message
}

func pluginError(code, message string, status int) *PluginError {
	return &PluginError{Code: code, Message: message, HTTPStatus: status}
}

func safeLogError(err error) string {
	if err == nil {
		return ""
	}
	if pe, ok := err.(*PluginError); ok {
		return pe.Code
	}
	if he, ok := err.(*HostError); ok {
		return "host_" + he.Code
	}
	return "upstream_error"
}

type envelopeError struct {
	Code       string `json:"code"`
	Message    string `json:"message"`
	HTTPStatus int    `json:"http_status,omitempty"`
	Retryable  bool   `json:"retryable,omitempty"`
}

type envelopeResult struct {
	OK    bool           `json:"ok"`
	Error *envelopeError `json:"error,omitempty"`
}

func errorResult(code, message string, status int) envelopeResult {
	return envelopeResult{OK: false, Error: &envelopeError{Code: code, Message: message, HTTPStatus: status}}
}

func resultError(err error) envelopeResult {
	if err == nil {
		return errorResult("plugin_error", "unknown error", 0)
	}
	if he, ok := err.(*HostError); ok {
		return envelopeResult{OK: false, Error: &envelopeError{
			Code:       "host_call_failed",
			Message:    "host callback failed",
			HTTPStatus: he.HTTPStatus,
			Retryable:  he.Retryable,
		}}
	}
	if pe, ok := err.(*PluginError); ok {
		return envelopeResult{OK: false, Error: &envelopeError{
			Code:       pe.Code,
			Message:    pe.Message,
			HTTPStatus: pe.HTTPStatus,
			Retryable:  pe.Retryable,
		}}
	}
	return errorResult("plugin_error", "internal error", http.StatusInternalServerError)
}

func mustEnvelope(result envelopeResult) ([]byte, error) {
	raw, err := json.Marshal(result)
	if err != nil {
		return []byte(`{"ok":false,"error":{"code":"plugin_error","message":"internal error"}}`), nil
	}
	return raw, nil
}

func okEnvelope(value any) ([]byte, error) {
	var result json.RawMessage
	if value != nil {
		encoded, errMarshal := json.Marshal(value)
		if errMarshal != nil {
			return nil, fmt.Errorf("encode response")
		}
		result = encoded
	}
	if len(result) == 0 {
		result = json.RawMessage("{}")
	}
	return json.Marshal(pluginabi.Envelope{OK: true, Result: result})
}
