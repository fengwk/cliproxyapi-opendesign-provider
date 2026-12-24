package opendesign

import (
	"errors"
	"net/http"
	"strings"
)

// Workspace is one membership row from the workspace directory.
type Workspace struct {
	ID             string `json:"workspaceId"`
	Name           string `json:"workspaceName"`
	Type           string `json:"workspaceType"`
	MemberID       string `json:"workspaceMemberId"`
	Role           string `json:"role"`
	MemberStatus   string `json:"memberStatus"`
	LifecycleState string `json:"lifecycleState"`
}

func (w Workspace) valid() bool {
	return strings.TrimSpace(w.ID) != "" && strings.TrimSpace(w.Name) != "" && strings.TrimSpace(w.MemberID) != "" &&
		oneOf(w.Type, "personal", "team") &&
		oneOf(w.Role, "owner", "admin", "member") &&
		oneOf(w.MemberStatus, "active", "removed") &&
		oneOf(w.LifecycleState, "active", "billing_past_due", "locked", "deleting", "deleted")
}

func oneOf(value string, allowed ...string) bool {
	for _, candidate := range allowed {
		if value == candidate {
			return true
		}
	}
	return false
}

// Workspaces reads the workspace membership directory. One malformed row
// invalidates the response, so a membership is never dropped silently.
func (c Client) Workspaces(controlKey string) ([]Workspace, error) {
	var directory struct {
		Items []Workspace `json:"items"`
	}
	if err := c.request(http.MethodGet, "/api/v1/workspaces", controlKey, "", nil, &directory); err != nil {
		return nil, err
	}
	if directory.Items == nil {
		return nil, errors.New("workspace directory response is invalid")
	}
	for _, item := range directory.Items {
		if !item.valid() {
			return nil, errors.New("workspace directory response is invalid")
		}
	}
	return directory.Items, nil
}

// PickWorkspace keeps the preferred workspace while it exists. Otherwise it
// selects like the official client: active workspaces only, personal first.
func PickWorkspace(items []Workspace, preferredID string) (Workspace, bool) {
	var fallback Workspace
	for _, item := range items {
		if item.MemberStatus != "active" || item.LifecycleState == "deleted" {
			continue
		}
		if preferredID != "" && item.ID == preferredID {
			return item, true
		}
		if item.LifecycleState != "active" {
			continue
		}
		if fallback.ID == "" || (fallback.Type != "personal" && item.Type == "personal") {
			fallback = item
		}
	}
	return fallback, fallback.ID != ""
}
