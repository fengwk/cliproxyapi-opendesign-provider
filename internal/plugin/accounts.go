package plugin

import (
	"errors"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
)

var errAccountNotFound = errors.New("account not found")

// readAccount reads the current file of one account by auth ID or file name. It
// returns errAccountNotFound only when CPA answered and has no such account.
func (m *Manager) readAccount(id string) (accountfile.Record, error) {
	entries, err := m.bridge.AuthList()
	if err != nil {
		return accountfile.Record{}, err
	}
	for _, entry := range entries {
		if entry.ID != id && entry.Name != id {
			continue
		}
		file, err := m.bridge.AuthGet(entry.AuthIndex)
		if err != nil {
			return accountfile.Record{}, err
		}
		return accountfile.Parse(entry.Name, file.JSON)
	}
	return accountfile.Record{}, errAccountNotFound
}
