package plugin

import (
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/opendesign"
)

const (
	catalogHTTPTimeout = 10 * time.Second
	catalogInterval    = 60 * time.Minute
	catalogRetryMin    = 5 * time.Second
)

// accountCatalog is the last good model list of one account. fetchMu
// serializes upstream requests; Manager.catalogMu guards the other fields.
type accountCatalog struct {
	fetchMu sync.Mutex

	apiKey    string
	models    []opendesign.Model
	nextFetch time.Time
	backoff   time.Duration
	// registered is the list CPA has. It differs from models when a background
	// fetch found a change or recovered from a failed startup.
	registered []opendesign.Model
}

type rpcAuthModelRequest struct {
	pluginapi.AuthModelRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// handleModelsForAuth answers CPA's model registration of one credential. CPA
// asks on startup and whenever the credential changes.
func (m *Manager) handleModelsForAuth(request []byte) ([]byte, error) {
	var req rpcAuthModelRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed model discovery request", 0))
	}
	record, err := accountfile.Parse(req.AuthID, req.StorageJSON)
	if err != nil {
		// CPA also asks for other providers' credentials; a provider that does
		// not match makes it keep their native models.
		return okEnvelope(pluginapi.ModelResponse{Provider: noModelsProvider})
	}
	catalog := m.catalogFor(req.AuthID)
	m.refreshCatalog(req.HostCallbackID, catalog, record.APIKey())
	m.catalogMu.Lock()
	models := catalog.models
	catalog.registered = models
	m.catalogMu.Unlock()
	return okEnvelope(pluginapi.ModelResponse{Provider: ProviderID, Models: modelInfos(models)})
}

func (m *Manager) catalogFor(authID string) *accountCatalog {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	catalog := m.catalogs[authID]
	if catalog == nil {
		catalog = &accountCatalog{}
		m.catalogs[authID] = catalog
	}
	return catalog
}

// refreshCatalog fetches the list when it is due or the key changed. A failure
// keeps the last good list and retries with backoff.
func (m *Manager) refreshCatalog(callbackID string, catalog *accountCatalog, apiKey string) {
	catalog.fetchMu.Lock()
	defer catalog.fetchMu.Unlock()
	m.catalogMu.Lock()
	due := catalog.apiKey != apiKey || !m.now().Before(catalog.nextFetch)
	m.catalogMu.Unlock()
	if !due {
		return
	}
	client := opendesign.NewClient(m.httpDoer(callbackID, catalogHTTPTimeout), m.config().BaseURL)
	models, err := client.Models(apiKey)
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	catalog.apiKey = apiKey
	if err != nil {
		m.log("warn", "opendesign: cannot load models", map[string]any{"error": safeLogError(err)})
		catalog.retryLater(m.now())
		return
	}
	catalog.models = models
	catalog.backoff = 0
	catalog.nextFetch = m.now().Add(catalogInterval)
}

func (c *accountCatalog) retryLater(now time.Time) {
	c.backoff = min(max(2*c.backoff, catalogRetryMin), catalogInterval)
	c.nextFetch = now.Add(c.backoff)
}

// refreshDueCatalogs is the background check that finds changed lists.
func (m *Manager) refreshDueCatalogs() {
	now := m.now()
	due := map[string]*accountCatalog{}
	m.catalogMu.Lock()
	for authID, catalog := range m.catalogs {
		if !now.Before(catalog.nextFetch) {
			due[authID] = catalog
		}
	}
	m.catalogMu.Unlock()
	for authID, catalog := range due {
		if err := m.updateRegisteredModels(authID, catalog); err != nil {
			m.log("warn", "opendesign: cannot update models", map[string]any{"error": safeLogError(err)})
			m.catalogMu.Lock()
			catalog.retryLater(m.now())
			m.catalogMu.Unlock()
		}
	}
}

// updateRegisteredModels refreshes one list and, when it changed, saves a new
// model revision: the changed file makes CPA register the models again.
func (m *Manager) updateRegisteredModels(authID string, catalog *accountCatalog) error {
	record, err := m.readAccount(authID)
	if errors.Is(err, errAccountNotFound) {
		m.catalogMu.Lock()
		delete(m.catalogs, authID)
		m.catalogMu.Unlock()
		return nil
	}
	if err != nil {
		return err
	}
	m.refreshCatalog("", catalog, record.APIKey())
	m.catalogMu.Lock()
	changed := !reflect.DeepEqual(catalog.models, catalog.registered)
	m.catalogMu.Unlock()
	if !changed {
		return nil
	}
	m.accountMu.Lock()
	defer m.accountMu.Unlock()
	// Read again: the account may have been edited or deleted meanwhile.
	record, err = m.readAccount(authID)
	if errors.Is(err, errAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := record.WithNextModelRevision()
	if err != nil {
		return err
	}
	return m.bridge.AuthSave(record.FileName(), raw)
}

func modelInfos(models []opendesign.Model) []pluginapi.ModelInfo {
	infos := make([]pluginapi.ModelInfo, 0, len(models))
	for _, model := range models {
		info := pluginapi.ModelInfo{
			ID:                        model.ID,
			Object:                    "model",
			Created:                   model.Created,
			OwnedBy:                   model.OwnedBy,
			DisplayName:               model.ID,
			Name:                      model.ID,
			ContextLength:             model.ContextLength,
			MaxCompletionTokens:       model.MaxOutputTokens,
			SupportedInputModalities:  model.InputModalities,
			SupportedOutputModalities: model.OutputModalities,
		}
		if info.OwnedBy == "" {
			info.OwnedBy = AuthIdentifier
		}
		if model.Reasoning {
			info.Thinking = &pluginapi.ThinkingSupport{Levels: []string{"low", "medium", "high"}}
		}
		infos = append(infos, info)
	}
	return infos
}
