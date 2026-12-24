// Package opendesign is the client for the OpenDesign API and model
// catalog. It returns plain values and knows nothing about CLIProxyAPI.
package opendesign

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
)

const maxBodyBytes = 4 << 20

// Doer executes one bounded HTTP request through the caller's transport.
type Doer func(method, targetURL string, headers http.Header, body []byte) (status int, responseBody []byte, err error)

// Client talks to one OpenDesign origin.
type Client struct {
	do      Doer
	baseURL string
}

// NewClient returns a client for baseURL. Trailing slashes are ignored.
func NewClient(do Doer, baseURL string) Client {
	return Client{do: do, baseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/")}
}

// WithTransport returns a client for the same origin that sends through do.
func (c Client) WithTransport(do Doer) Client {
	c.do = do
	return c
}

// APIError is a non-2xx answer of the OpenDesign API. It never carries upstream
// body text, so credentials echoed by a server cannot leak into errors or logs.
type APIError struct {
	Status  int
	Blocked bool
}

func (e *APIError) Error() string {
	if e == nil {
		return ""
	}
	if e.Blocked {
		return fmt.Sprintf("OpenDesign API blocked the request (HTTP %d)", e.Status)
	}
	return fmt.Sprintf("OpenDesign API HTTP %d", e.Status)
}

// statusOf returns the HTTP status of an API answer, or 0. An HTML page comes
// from a proxy in front of the API and does not count as an answer.
func statusOf(err error) int {
	var apiErr *APIError
	if errors.As(err, &apiErr) && !apiErr.Blocked {
		return apiErr.Status
	}
	return 0
}

// IsAuthRejected reports whether the API refused the key (401 or 403).
func IsAuthRejected(err error) bool {
	status := statusOf(err)
	return status == http.StatusUnauthorized || status == http.StatusForbidden
}

// IsUnauthorized reports whether the API does not accept the key at all (401).
func IsUnauthorized(err error) bool { return statusOf(err) == http.StatusUnauthorized }

// IsNotFound reports whether the API does not have the endpoint or resource.
func IsNotFound(err error) bool { return statusOf(err) == http.StatusNotFound }

// IsPermanent reports whether repeating the same request cannot succeed.
func IsPermanent(err error) bool {
	status := statusOf(err)
	return status >= 400 && status < 500 && status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func looksLikeHTML(body []byte) bool {
	trimmed := bytes.TrimSpace(body)
	return len(trimmed) > 0 && trimmed[0] == '<'
}

func (c Client) request(method, path, key, workspaceID string, body any, out any) error {
	if c.do == nil {
		return errors.New("OpenDesign API transport is unavailable")
	}
	var rawBody []byte
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return errors.New("encode OpenDesign API request")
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
	status, respBody, err := c.do(method, c.baseURL+path, headers, rawBody)
	if err != nil {
		return err
	}
	if len(respBody) > maxBodyBytes {
		return errors.New("OpenDesign API response is too large")
	}
	if status < 200 || status > 299 {
		return &APIError{Status: status, Blocked: looksLikeHTML(respBody)}
	}
	if out != nil && len(bytes.TrimSpace(respBody)) > 0 {
		if err := json.Unmarshal(respBody, out); err != nil {
			return errors.New("decode OpenDesign API response")
		}
	}
	return nil
}
