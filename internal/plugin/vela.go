// Portions adapted from github.com/berry-shake/cpa-opendesign-plugin
// (internal/vela/vela.go), Copyright (c) 2026 berry-shake, MIT License.
// See THIRD_PARTY_NOTICES.md.

package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	velaCLIVersion   = "0.1.10"
	velaProfile      = "prod"
	velaMaxBodyBytes = 1 << 20

	velaStatusPending   = "pending"
	velaStatusApproved  = "approved"
	velaStatusDenied    = "denied"
	velaStatusCancelled = "cancelled"
	velaStatusExpired   = "expired"
	velaStatusConsumed  = "consumed"
)

type velaDoer func(method, targetURL string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error)

type velaClient struct {
	do     velaDoer
	apiURL string
}

func newVelaClient(do velaDoer, apiURL string) velaClient {
	base := strings.TrimRight(strings.TrimSpace(apiURL), "/")
	if base == "" {
		base = DefaultAccountAPIURL
	}
	return velaClient{do: do, apiURL: base}
}

// velaError is a non-2xx answer of the account API. It never carries upstream
// body text, so credentials echoed by a server cannot leak into errors or logs.
type velaError struct {
	Status  int
	Blocked bool
}

func (e *velaError) Error() string {
	if e == nil {
		return ""
	}
	if e.Blocked {
		return fmt.Sprintf("OpenDesign account API blocked the request (HTTP %d)", e.Status)
	}
	return fmt.Sprintf("OpenDesign account API HTTP %d", e.Status)
}

func velaStatusOf(err error) (int, bool) {
	var apiErr *velaError
	if errors.As(err, &apiErr) {
		return apiErr.Status, true
	}
	return 0, false
}

// velaAuthRejected reports whether the API itself rejected the key. An HTML
// answer comes from the proxy in front of it and says nothing about the key.
func velaAuthRejected(err error) bool {
	var apiErr *velaError
	return errors.As(err, &apiErr) && !apiErr.Blocked &&
		(apiErr.Status == http.StatusUnauthorized || apiErr.Status == http.StatusForbidden)
}

func velaUnauthorized(err error) bool {
	var apiErr *velaError
	return errors.As(err, &apiErr) && !apiErr.Blocked && apiErr.Status == http.StatusUnauthorized
}

func velaNotFound(err error) bool {
	status, ok := velaStatusOf(err)
	return ok && status == http.StatusNotFound
}

func looksLikeHTML(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && trimmed[0] == '<'
}

func (c velaClient) request(method, path, key, workspaceID string, body any, out any) ([]byte, error) {
	if c.do == nil {
		return nil, errors.New("account API transport is unavailable")
	}
	var rawBody []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, errors.New("encode account API request")
		}
		rawBody = encoded
	}
	headers := http.Header{}
	if body != nil {
		headers.Set("Content-Type", "application/json")
	}
	if key = strings.TrimSpace(key); key != "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	if workspaceID = strings.TrimSpace(workspaceID); workspaceID != "" {
		headers.Set("x-vela-workspace-id", workspaceID)
	}
	resp, err := c.do(method, c.apiURL+path, headers, rawBody)
	if err != nil {
		return nil, err
	}
	if len(resp.Body) > velaMaxBodyBytes {
		return nil, errors.New("account API response is too large")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, &velaError{Status: resp.StatusCode, Blocked: looksLikeHTML(resp.Body)}
	}
	if out != nil && len(bytes.TrimSpace(resp.Body)) > 0 {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return nil, errors.New("decode account API response")
		}
	}
	return resp.Body, nil
}

type deviceAuthorizationRequest struct {
	Capabilities deviceCapabilities `json:"capabilities"`
	CLIVersion   string             `json:"cliVersion"`
	Host         string             `json:"host"`
	Profile      string             `json:"profile"`
}

type deviceCapabilities struct {
	CompletionReceipt bool `json:"completionReceipt"`
}

type deviceAuthorization struct {
	DeviceID            string    `json:"deviceId"`
	UserCode            string    `json:"userCode"`
	DeviceSecret        string    `json:"deviceSecret"`
	ActivationURL       string    `json:"activationUrl"`
	PollIntervalSeconds int       `json:"pollIntervalSeconds"`
	Status              string    `json:"status"`
	ExpiresAt           time.Time `json:"expiresAt"`
}

func (c velaClient) startDeviceAuthorization(host string) (deviceAuthorization, error) {
	var out deviceAuthorization
	body := deviceAuthorizationRequest{
		Capabilities: deviceCapabilities{CompletionReceipt: true},
		CLIVersion:   velaCLIVersion,
		Host:         host,
		Profile:      velaProfile,
	}
	if _, err := c.request(http.MethodPost, "/api/v1/cli/device-authorizations", "", "", body, &out); err != nil {
		return out, err
	}
	if strings.TrimSpace(out.DeviceID) == "" || strings.TrimSpace(out.UserCode) == "" ||
		strings.TrimSpace(out.DeviceSecret) == "" || strings.TrimSpace(out.ActivationURL) == "" {
		return out, errors.New("device authorization response is incomplete")
	}
	if out.PollIntervalSeconds <= 0 {
		return out, errors.New("device authorization poll interval is invalid")
	}
	return out, nil
}

type velaUser struct {
	ID         string `json:"id"`
	AuthUserID string `json:"authUserId,omitempty"`
	Email      string `json:"email"`
	Name       string `json:"name,omitempty"`
}

type velaToken struct {
	Status       string    `json:"status"`
	ControlKey   string    `json:"controlKey"`
	ControlKeyID string    `json:"controlKeyId"`
	RuntimeKey   string    `json:"runtimeKey"`
	User         *velaUser `json:"user"`
	APIURL       string    `json:"apiUrl"`
	LinkURL      string    `json:"linkUrl"`
}

type deviceSecretBody struct {
	DeviceSecret string `json:"deviceSecret"`
}

type tokenRequestBody struct {
	DeviceSecret            string `json:"deviceSecret"`
	ClaimRegistrationInvite bool   `json:"claimRegistrationInvite"`
}

// pollToken asks whether the user confirmed the sign-in. It also returns any
// non-secret top-level expiry fields reported by the API.
func (c velaClient) pollToken(deviceID, deviceSecret string) (velaToken, map[string]string, error) {
	var token velaToken
	body := tokenRequestBody{DeviceSecret: deviceSecret, ClaimRegistrationInvite: false}
	raw, err := c.request(http.MethodPost, "/api/v1/cli/device-authorizations/"+url.PathEscape(deviceID)+"/token", "", "", body, &token)
	if err != nil {
		return token, nil, err
	}
	return token, extractExpiryFields(raw), nil
}

func extractExpiryFields(raw []byte) map[string]string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var top map[string]any
	if err := dec.Decode(&top); err != nil {
		return nil
	}
	var out map[string]string
	for key, value := range top {
		if !strings.Contains(strings.ToLower(key), "expir") || len(key) > 64 {
			continue
		}
		var text string
		switch v := value.(type) {
		case string:
			text = strings.TrimSpace(v)
		case json.Number:
			text = v.String()
		case bool:
			text = fmt.Sprintf("%t", v)
		default:
			continue
		}
		if text == "" || len(text) > 128 {
			continue
		}
		if out == nil {
			out = make(map[string]string)
		}
		out[key] = text
		if len(out) >= 8 {
			break
		}
	}
	return out
}

func (c velaClient) completeDeviceAuthorization(deviceID, deviceSecret string) error {
	_, err := c.request(http.MethodPost, "/api/v1/cli/device-authorizations/"+url.PathEscape(deviceID)+"/complete", "", "", deviceSecretBody{DeviceSecret: deviceSecret}, nil)
	return err
}

func (c velaClient) cancelDeviceAuthorization(deviceID, deviceSecret string) error {
	_, err := c.request(http.MethodPost, "/api/v1/cli/device-authorizations/"+url.PathEscape(deviceID)+"/cancel", "", "", deviceSecretBody{DeviceSecret: deviceSecret}, nil)
	return err
}

type logoutRequest struct {
	ControlKeyID      string `json:"controlKeyId"`
	ExpectedAppUserID string `json:"expectedAppUserId"`
}

func (c velaClient) logout(controlKey, controlKeyID, userID string) error {
	_, err := c.request(http.MethodPost, "/api/v1/cli/logout", controlKey, "", logoutRequest{
		ControlKeyID:      controlKeyID,
		ExpectedAppUserID: userID,
	}, nil)
	return err
}

type velaWorkspace struct {
	WorkspaceID       string `json:"workspaceId"`
	WorkspaceName     string `json:"workspaceName"`
	WorkspaceType     string `json:"workspaceType"`
	WorkspaceMemberID string `json:"workspaceMemberId"`
	Role              string `json:"role"`
	MemberStatus      string `json:"memberStatus"`
	LifecycleState    string `json:"lifecycleState"`
	IsDefault         bool   `json:"isDefault"`
}

var (
	validWorkspaceTypes     = map[string]bool{"personal": true, "team": true}
	validWorkspaceRoles     = map[string]bool{"owner": true, "admin": true, "member": true}
	validWorkspaceStatuses  = map[string]bool{"active": true, "removed": true}
	validWorkspaceLifecycle = map[string]bool{"active": true, "billing_past_due": true, "locked": true, "deleting": true, "deleted": true}
)

// workspaces reads the workspace membership directory. The whole directory is
// an authority snapshot: a malformed row invalidates the response instead of
// silently dropping memberships.
func (c velaClient) workspaces(controlKey string) ([]velaWorkspace, error) {
	var envelope struct {
		Items []json.RawMessage `json:"items"`
	}
	if _, err := c.request(http.MethodGet, "/api/v1/workspaces", controlKey, "", nil, &envelope); err != nil {
		return nil, err
	}
	if envelope.Items == nil {
		return nil, errors.New("workspace directory response is invalid")
	}
	items := make([]velaWorkspace, 0, len(envelope.Items))
	for _, raw := range envelope.Items {
		var item velaWorkspace
		if err := json.Unmarshal(raw, &item); err != nil {
			return nil, errors.New("workspace directory response is invalid")
		}
		item.WorkspaceID = strings.TrimSpace(item.WorkspaceID)
		item.WorkspaceName = strings.TrimSpace(item.WorkspaceName)
		item.WorkspaceMemberID = strings.TrimSpace(item.WorkspaceMemberID)
		if item.WorkspaceID == "" || item.WorkspaceName == "" || item.WorkspaceMemberID == "" ||
			!validWorkspaceTypes[item.WorkspaceType] || !validWorkspaceRoles[item.Role] ||
			!validWorkspaceStatuses[item.MemberStatus] || !validWorkspaceLifecycle[item.LifecycleState] {
			return nil, errors.New("workspace directory response is invalid")
		}
		items = append(items, item)
	}
	return items, nil
}

// Keep an existing non-deleted membership. For a new selection follow
// OpenDesign's selectDefaultCandidate: only active workspaces are eligible.
func pickWorkspace(items []velaWorkspace, preferredID string) (velaWorkspace, bool) {
	preferredID = strings.TrimSpace(preferredID)
	var fallback velaWorkspace
	for _, item := range items {
		if item.MemberStatus != "active" || item.LifecycleState == "deleted" {
			continue
		}
		if preferredID != "" && item.WorkspaceID == preferredID {
			return item, true
		}
		if item.LifecycleState == "active" && (fallback.WorkspaceID == "" || (fallback.WorkspaceType != "personal" && item.WorkspaceType == "personal")) {
			fallback = item
		}
	}
	return fallback, fallback.WorkspaceID != ""
}

func (c velaClient) fundingCheckRaw(controlKey, workspaceID string) ([]byte, error) {
	if strings.TrimSpace(workspaceID) == "" {
		return nil, errors.New("workspace id is required")
	}
	path := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/billing/funding-check"
	return c.request(http.MethodGet, path, controlKey, workspaceID, nil, nil)
}

func (c velaClient) snapshotRaw(controlKey, workspaceID string) ([]byte, error) {
	if strings.TrimSpace(workspaceID) == "" {
		return nil, errors.New("workspace id is required")
	}
	path := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/billing/snapshot"
	return c.request(http.MethodGet, path, controlKey, workspaceID, nil, nil)
}
