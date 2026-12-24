// Package legacy upgrades account files written by plugin releases up to
// v0.1.2, which stored a protocol mode and could be typed "codex" or "claude".
// Delete it together with plugin/migrate.go once those files are gone.
package legacy

import (
	"encoding/json"
	"strings"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
)

// Upgrade returns raw as a current OpenDesign account file, keeping every other
// field. changed is false for current files and for other providers' files.
func Upgrade(raw []byte) (upgraded []byte, changed bool) {
	if !accountfile.IsOpenDesign(raw) {
		return raw, false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw, false
	}
	if _, hasMode := fields["mode"]; hasMode {
		delete(fields, "mode")
		changed = true
	}
	for name, want := range map[string]string{
		"type":           accountfile.ProviderType,
		"oauth_provider": accountfile.OAuthProvider,
	} {
		var current string
		_ = json.Unmarshal(fields[name], &current)
		if !strings.EqualFold(strings.TrimSpace(current), want) {
			fields[name], _ = json.Marshal(want)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	upgraded, err := json.Marshal(fields)
	if err != nil {
		return raw, false
	}
	return upgraded, true
}
