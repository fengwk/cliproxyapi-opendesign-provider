package plugin

import (
	"errors"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/opendesign"
)

const (
	loginSaveTimeout = 5 * time.Second
	loginSavePoll    = 50 * time.Millisecond
)

// acceptLogin turns the issued keys into an account for CPA to save. Signing in
// again as the same user updates that user's file and keeps its settings.
func (m *Manager) acceptLogin(session *loginSession, client opendesign.Client, token opendesign.Token) pluginapi.AuthLoginPollResponse {
	if !accountfile.IsSafeKey(token.RuntimeKey) || !accountfile.IsSafeKey(token.ControlKey) || token.User == nil || token.User.ID == "" {
		return loginFailed("OpenDesign 登录返回的凭据无效")
	}
	fileName := accountfile.UserFileName(token.User.ID)
	previous, err := m.readAccount(fileName)
	if errors.Is(err, errAccountNotFound) {
		previous, err = accountfile.New(fileName), nil
	}
	if err != nil {
		m.revokeSignIn(client, token.ControlKey, token.ControlKeyID, token.User.ID)
		return loginFailed("无法读取 CPA 中的原账号，请重试")
	}
	record, err := previous.ApplySignIn(m.signInFields(client, token, previous.WorkspaceID()))
	if err != nil {
		m.revokeSignIn(client, token.ControlKey, token.ControlKeyID, token.User.ID)
		return loginFailed("无法保存 OpenDesign 账号")
	}
	m.goBackground(func(stop <-chan struct{}) { m.confirmLogin(stop, session, token, previous) })
	return pluginapi.AuthLoginPollResponse{
		Status: pluginapi.AuthLoginStatusSuccess,
		Auth:   record.LoginAuthData(m.config().ModelBaseURL()),
	}
}

func (m *Manager) signInFields(client opendesign.Client, token opendesign.Token, workspaceID string) accountfile.SignIn {
	fields := accountfile.SignIn{
		APIKey:       token.RuntimeKey,
		ControlKey:   token.ControlKey,
		ControlKeyID: token.ControlKeyID,
		UserID:       token.User.ID,
		Email:        token.User.Email,
		UserName:     token.User.Name,
		APIURL:       m.config().TrustedAccountURL(token.APIURL),
		LoggedInAt:   m.now().UTC().Format(time.RFC3339),
	}
	// Optional: the quota query picks a workspace itself when none is stored.
	if workspaces, err := client.Workspaces(token.ControlKey); err == nil {
		if workspace, ok := opendesign.PickWorkspace(workspaces, workspaceID); ok {
			fields.WorkspaceID, fields.WorkspaceName = workspace.ID, workspace.Name
		}
	}
	return fields
}

// confirmLogin runs after the poll answered, because CPA saves the account only
// then. A saved sign-in is confirmed and the one it replaced is revoked; if CPA
// did not save it, the new keys are revoked instead.
func (m *Manager) confirmLogin(stop <-chan struct{}, session *loginSession, token opendesign.Token, previous accountfile.Record) {
	client := session.client.WithTransport(m.httpDoer("", loginHTTPTimeout))
	saved, stopped := m.waitForSavedKey(stop, previous.FileName(), token.RuntimeKey)
	if stopped {
		return
	}
	if !saved {
		m.log("warn", "opendesign: CPA did not save the sign-in", nil)
		m.revokeSignIn(client, token.ControlKey, token.ControlKeyID, token.User.ID)
		return
	}
	if err := client.CompleteDeviceAuthorization(session.deviceID, session.deviceSecret); err != nil {
		m.log("warn", "opendesign: cannot confirm sign-in", map[string]any{"error": safeLogError(err)})
	}
	if old := previous.ControlKey(); old != "" && old != token.ControlKey {
		oldClient := opendesign.NewClient(m.httpDoer("", loginHTTPTimeout), m.config().ResolveAccountAPIURL(previous.AccountAPIURL()))
		m.revokeSignIn(oldClient, old, previous.ControlKeyID(), token.User.ID)
	}
}

func (m *Manager) waitForSavedKey(stop <-chan struct{}, fileName, apiKey string) (saved, stopped bool) {
	timeout := time.NewTimer(m.loginSaveTimeout)
	defer timeout.Stop()
	poll := time.NewTicker(loginSavePoll)
	defer poll.Stop()
	for {
		if record, err := m.readAccount(fileName); err == nil && record.APIKey() == apiKey {
			return true, false
		}
		select {
		case <-stop:
			return false, true
		case <-timeout.C:
			return false, false
		case <-poll.C:
		}
	}
}

func (m *Manager) revokeSignIn(client opendesign.Client, controlKey, controlKeyID, userID string) {
	if err := client.Logout(controlKey, controlKeyID, userID); err != nil && !opendesign.IsAuthRejected(err) {
		m.log("warn", "opendesign: cannot revoke sign-in", map[string]any{"error": safeLogError(err)})
	}
}
