package opendesign

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	cliVersion = "0.1.10"
	profile    = "prod"
)

// Device authorization states reported by PollToken.
const (
	StatusPending   = "pending"
	StatusApproved  = "approved"
	StatusDenied    = "denied"
	StatusCancelled = "cancelled"
	StatusExpired   = "expired"
	StatusConsumed  = "consumed"
)

type deviceAuthorizationRequest struct {
	Capabilities deviceCapabilities `json:"capabilities"`
	CLIVersion   string             `json:"cliVersion"`
	Host         string             `json:"host"`
	Profile      string             `json:"profile"`
}

type deviceCapabilities struct {
	CompletionReceipt bool `json:"completionReceipt"`
}

// DeviceAuthorization is the device-code login challenge returned by OpenDesign.
type DeviceAuthorization struct {
	DeviceID            string    `json:"deviceId"`
	UserCode            string    `json:"userCode"`
	DeviceSecret        string    `json:"deviceSecret"`
	ActivationURL       string    `json:"activationUrl"`
	PollIntervalSeconds int       `json:"pollIntervalSeconds"`
	Status              string    `json:"status"`
	ExpiresAt           time.Time `json:"expiresAt"`
}

// StartDeviceAuthorization begins a device-code login.
func (c Client) StartDeviceAuthorization(host string) (DeviceAuthorization, error) {
	var out DeviceAuthorization
	body := deviceAuthorizationRequest{
		Capabilities: deviceCapabilities{CompletionReceipt: true},
		CLIVersion:   cliVersion,
		Host:         host,
		Profile:      profile,
	}
	if err := c.request(http.MethodPost, "/api/v1/cli/device-authorizations", "", "", body, &out); err != nil {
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

// User is the signed-in OpenDesign user identity.
type User struct {
	ID    string `json:"id"`
	Email string `json:"email"`
	Name  string `json:"name,omitempty"`
}

// Token is the credential bundle issued by a confirmed device authorization.
type Token struct {
	Status       string `json:"status"`
	ControlKey   string `json:"controlKey"`
	ControlKeyID string `json:"controlKeyId"`
	RuntimeKey   string `json:"runtimeKey"`
	User         *User  `json:"user"`
	APIURL       string `json:"apiUrl"`
}

type tokenRequestBody struct {
	DeviceSecret            string `json:"deviceSecret"`
	ClaimRegistrationInvite bool   `json:"claimRegistrationInvite"`
}

// PollToken asks whether the user confirmed the sign-in.
func (c Client) PollToken(deviceID, deviceSecret string) (Token, error) {
	var token Token
	body := tokenRequestBody{DeviceSecret: deviceSecret, ClaimRegistrationInvite: false}
	err := c.request(http.MethodPost, devicePath(deviceID, "token"), "", "", body, &token)
	return token, err
}

func devicePath(deviceID, action string) string {
	return "/api/v1/cli/device-authorizations/" + url.PathEscape(deviceID) + "/" + action
}

type deviceSecretBody struct {
	DeviceSecret string `json:"deviceSecret"`
}

// CompleteDeviceAuthorization confirms that the issued credentials were persisted.
func (c Client) CompleteDeviceAuthorization(deviceID, deviceSecret string) error {
	return c.request(http.MethodPost, devicePath(deviceID, "complete"), "", "", deviceSecretBody{DeviceSecret: deviceSecret}, nil)
}

type logoutRequest struct {
	ControlKeyID      string `json:"controlKeyId"`
	ExpectedAppUserID string `json:"expectedAppUserId"`
}

// Logout revokes one CLI sign-in identified by its control key.
func (c Client) Logout(controlKey, controlKeyID, userID string) error {
	return c.request(http.MethodPost, "/api/v1/cli/logout", controlKey, "", logoutRequest{
		ControlKeyID:      controlKeyID,
		ExpectedAppUserID: userID,
	}, nil)
}
