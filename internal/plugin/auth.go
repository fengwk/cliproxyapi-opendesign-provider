package plugin

import (
	"encoding/json"
	"errors"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/legacy"
)

// handleAuthIdentifier declares the sign-in entry and the credential provider.
// Files that older releases left typed "codex" or "claude" still arrive in
// auth.parse, because CPA routes a file by its oauth_provider field first.
func (m *Manager) handleAuthIdentifier() ([]byte, error) {
	return okEnvelope(map[string]any{
		"identifier":           AuthIdentifier,
		"credential_providers": []string{ProviderID, accountfile.LegacyProviderType},
		"entries": []map[string]string{
			{"identifier": AuthIdentifier, "name": PluginName},
		},
	})
}

func (m *Manager) handleAuthParse(request []byte) ([]byte, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed auth parse request", 0))
	}
	raw, upgraded := legacy.Upgrade(req.RawJSON)
	if upgraded {
		m.legacyFound.Store(true)
	}
	record, err := accountfile.Parse(req.FileName, raw)
	switch {
	case err == nil:
		return okEnvelope(pluginapi.AuthParseResponse{Handled: true, Auth: record.AuthData(m.config().ModelBaseURL())})
	case errors.Is(err, accountfile.ErrNotOpenDesign),
		errors.Is(err, accountfile.ErrInvalidJSON) && strings.TrimSpace(req.Provider) != AuthIdentifier:
		return okEnvelope(pluginapi.AuthParseResponse{})
	default:
		return mustEnvelope(errorResult("auth_failure", err.Error(), 0))
	}
}

// handleAuthRefresh leaves the credential unchanged: OpenDesign keys have no
// refresh token, and an expired sign-in needs a new one.
func (m *Manager) handleAuthRefresh() ([]byte, error) {
	return okEnvelope(pluginapi.AuthRefreshResponse{})
}
