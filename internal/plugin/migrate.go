package plugin

import (
	"strings"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/legacy"
)

// upgradeLegacyFiles rewrites the files auth.parse reported as legacy. CPA
// already runs them correctly; saving matters because a file still typed
// "codex" or "claude" would send its key to that vendor without this plugin.
func (m *Manager) upgradeLegacyFiles() {
	if !m.legacyFound.Swap(false) {
		return
	}
	if err := m.saveUpgradedFiles(); err != nil {
		m.legacyFound.Store(true) // retried on the next maintenance tick
		m.log("warn", "opendesign: cannot upgrade account files", map[string]any{"error": safeLogError(err)})
	}
}

func (m *Manager) saveUpgradedFiles() error {
	m.accountMu.Lock()
	defer m.accountMu.Unlock()
	entries, err := m.bridge.AuthList()
	if err != nil {
		return err
	}
	for _, entry := range entries {
		// Other providers' credentials are never read.
		if !strings.EqualFold(entry.Provider, ProviderID) {
			continue
		}
		file, err := m.bridge.AuthGet(entry.AuthIndex)
		if err != nil {
			return err
		}
		upgraded, changed := legacy.Upgrade(file.JSON)
		if !changed {
			continue
		}
		if err := m.bridge.AuthSave(entry.Name, upgraded); err != nil {
			return err
		}
	}
	return nil
}
