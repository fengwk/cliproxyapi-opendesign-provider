package plugin

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	maxCatalogBytes    = 4 << 20
	maxModelEntries    = 1000
	catalogHTTPTimeout = 10 * time.Second
	catalogInterval    = 60 * time.Minute
	catalogRetryMin    = 15 * time.Second
	catalogTicker      = 30 * time.Second
)

// accountCatalog is the last-good model list of one account.
type accountCatalog struct {
	fetchMu    sync.Mutex
	authID     string
	models     []pluginapi.ModelInfo
	digest     string
	hasFetched bool
	nextCheck  time.Time
	backoff    time.Duration
	// registered is the digest of the list last handed to CPA. It is empty until
	// CPA has received a list, so a recovered startup failure is published too.
	registered string
}

type rpcAuthModelRequest struct {
	pluginapi.AuthModelRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (m *Manager) catalogEntry(authID string) *accountCatalog {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	if m.catalogs == nil {
		m.catalogs = map[string]*accountCatalog{}
	}
	entry := m.catalogs[authID]
	if entry == nil {
		entry = &accountCatalog{authID: authID}
		m.catalogs[authID] = entry
	}
	return entry
}

func (m *Manager) catalogSnapshot(authID string) ([]pluginapi.ModelInfo, bool) {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	entry := m.catalogs[authID]
	if entry == nil || !entry.hasFetched {
		return nil, false
	}
	return append([]pluginapi.ModelInfo(nil), entry.models...), true
}

func (m *Manager) handleModelsForAuth(request []byte) ([]byte, error) {
	var req rpcAuthModelRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed model discovery request", 0))
	}
	if !requestIsOurs(req.Metadata, req.Attributes, req.StorageJSON) {
		// Deliberately non-matching provider: CPA keeps native models for other providers.
		return okEnvelope(pluginapi.ModelResponse{Provider: modelNoneProvider})
	}
	authID := strings.TrimSpace(req.AuthID)
	if authID == "" {
		return okEnvelope(pluginapi.ModelResponse{Provider: strings.TrimSpace(req.AuthProvider)})
	}
	entry := m.catalogEntry(authID)
	if apiKey, err := apiKeyFromRequest(req.Attributes, req.StorageJSON); err == nil {
		m.refreshCatalog(req.HostCallbackID, entry, apiKey)
	}
	m.catalogMu.Lock()
	models := append([]pluginapi.ModelInfo(nil), entry.models...)
	entry.registered = entry.digest
	m.catalogMu.Unlock()
	provider := strings.TrimSpace(req.AuthProvider)
	if provider == "" {
		provider = providerForMode(modeFromRequestMetadata(req.Metadata))
	}
	return okEnvelope(pluginapi.ModelResponse{Provider: provider, Models: models})
}

func modeFromRequestMetadata(meta map[string]any) string {
	if mode, ok := modeFromMetadata(meta); ok {
		return mode
	}
	return modeChat
}

// refreshCatalog fetches the model list if the entry is due. fetchMu
// keeps concurrent callers from fetching the same list twice.
func (m *Manager) refreshCatalog(callbackID string, entry *accountCatalog, apiKey string) {
	entry.fetchMu.Lock()
	defer entry.fetchMu.Unlock()
	m.catalogMu.Lock()
	due := !m.now().Before(entry.nextCheck)
	m.catalogMu.Unlock()
	if due {
		_ = m.fetchCatalog(callbackID, entry, apiKey)
	}
}

// fetchCatalog reads the model list now and records the outcome.
func (m *Manager) fetchCatalog(callbackID string, entry *accountCatalog, apiKey string) error {
	resp, err := m.doHTTP(callbackID, http.MethodGet, modelsURL(m.config()), modelRequestHeaders(apiKey), nil, catalogHTTPTimeout)
	if err == nil && resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("model list HTTP %d", resp.StatusCode)
	}
	var models []pluginapi.ModelInfo
	if err == nil {
		models, err = parseModelsResponse(resp.Body)
	}
	if err != nil {
		m.recordCatalogFailure(entry, m.now())
		return err
	}
	m.catalogMu.Lock()
	entry.models = models
	entry.digest = catalogDigest(models)
	entry.hasFetched = true
	entry.nextCheck = m.now().Add(catalogInterval)
	entry.backoff = 0
	m.catalogMu.Unlock()
	return nil
}

func modelRequestHeaders(apiKey string) http.Header {
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+apiKey)
	headers.Set("Accept", "application/json")
	return headers
}

func (m *Manager) recordCatalogFailure(entry *accountCatalog, now time.Time) {
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	if entry.backoff <= 0 {
		entry.backoff = catalogRetryMin
	} else {
		entry.backoff *= 2
		if entry.backoff > catalogInterval {
			entry.backoff = catalogInterval
		}
	}
	entry.nextCheck = now.Add(entry.backoff)
}

// publishCatalog makes CPA register the current list when it differs from the
// one CPA has. Saving a new model_revision re-runs model registration, which
// then updates entry.registered, so an unchanged list never causes a save.
func (m *Manager) publishCatalog(entry *accountCatalog, apiKey string) (bool, error) {
	m.importMu.Lock()
	defer m.importMu.Unlock()
	m.catalogMu.Lock()
	changed := m.catalogs[entry.authID] == entry && entry.hasFetched && entry.digest != entry.registered
	m.catalogMu.Unlock()
	if !changed {
		return false, nil
	}
	// CPA may have edited, replaced or deleted the credential during discovery.
	raw, fileName, found, err := m.authRecord(entry.authID)
	if err != nil {
		return false, err
	}
	if !found || apiKeyFromStorage(raw) != apiKey {
		m.recordCatalogFailure(entry, m.now())
		return false, errors.New("account changed during model discovery")
	}
	if !safeAuthFileName(fileName) {
		return false, errors.New("auth file name is unavailable")
	}
	fields, err := decodeRawObject(raw)
	if err != nil {
		return false, err
	}
	if err := setRawField(fields, modelRevisionField, max(rawIntField(fields, modelRevisionField), 0)+1); err != nil {
		return false, err
	}
	updated, err := marshalRawObject(fields)
	if err != nil {
		return false, err
	}
	if err := m.bridge.AuthSave(fileName, updated); err != nil {
		m.log("warn", "opendesign: cannot save model revision", map[string]any{"error": safeLogError(err)})
		return false, err
	}
	return true, nil
}

func catalogDigest(models []pluginapi.ModelInfo) string {
	hash := sha256.New()
	for _, model := range models {
		_, _ = fmt.Fprintf(hash, "%s\x00%d\x00%d\x00%s\x00", model.ID, model.ContextLength, model.MaxCompletionTokens, strings.Join(model.SupportedInputModalities, ","))
		if model.Thinking != nil {
			_, _ = fmt.Fprintf(hash, "thinking:%s", strings.Join(model.Thinking.Levels, ","))
		}
		_, _ = io.WriteString(hash, "\n")
	}
	return hex.EncodeToString(hash.Sum(nil))[:16]
}

type modelEntry struct {
	ID           string `json:"id"`
	Created      int64  `json:"created"`
	OwnedBy      string `json:"owned_by"`
	Architecture *struct {
		InputModalities  []string `json:"input_modalities"`
		OutputModalities []string `json:"output_modalities"`
	} `json:"architecture"`
	Metadata *struct {
		ContextLimit      int64 `json:"context_limit"`
		OutputBudget      int64 `json:"output_budget"`
		SupportsReasoning *bool `json:"supports_reasoning"`
	} `json:"metadata"`
	ContextLength       int64    `json:"context_length"`
	MaxCompletionTokens int64    `json:"max_completion_tokens"`
	InputModalities     []string `json:"input_modalities"`
	SupportsReasoning   *bool    `json:"supports_reasoning"`
	Enabled             *bool    `json:"enabled"`
}

func parseModelsResponse(body []byte) ([]pluginapi.ModelInfo, error) {
	if len(body) > maxCatalogBytes {
		return nil, errors.New("model list response is too large")
	}
	var envelope struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		return nil, errors.New("invalid model list response")
	}
	if envelope.Data == nil {
		return nil, errors.New("model list response has no data")
	}
	if len(envelope.Data) > maxModelEntries {
		return nil, errors.New("model list has too many entries")
	}
	seen := map[string]bool{}
	models := make([]pluginapi.ModelInfo, 0, len(envelope.Data))
	for _, raw := range envelope.Data {
		var item modelEntry
		if err := json.Unmarshal(raw, &item); err != nil {
			continue
		}
		if item.Enabled != nil && !*item.Enabled {
			continue
		}
		id := strings.TrimSpace(item.ID)
		if id == "" || len(id) > 256 || strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			continue
		}
		if seen[id] {
			continue
		}
		var outputs []string
		if item.Architecture != nil {
			outputs = normalizeModalities(item.Architecture.OutputModalities)
		}
		if len(outputs) > 0 && !containsString(outputs, "text") {
			continue
		}
		seen[id] = true
		var inputs []string
		if item.Architecture != nil && len(item.Architecture.InputModalities) > 0 {
			inputs = normalizeModalities(item.Architecture.InputModalities)
		} else {
			inputs = normalizeModalities(item.InputModalities)
		}
		if len(inputs) == 0 {
			inputs = []string{"text"}
		}
		contextLength := item.ContextLength
		if contextLength <= 0 && item.Metadata != nil {
			contextLength = item.Metadata.ContextLimit
		}
		maxCompletion := item.MaxCompletionTokens
		if maxCompletion <= 0 && item.Metadata != nil {
			maxCompletion = item.Metadata.OutputBudget
		}
		supportsReasoning := false
		if item.SupportsReasoning != nil && *item.SupportsReasoning {
			supportsReasoning = true
		}
		if item.Metadata != nil && item.Metadata.SupportsReasoning != nil && *item.Metadata.SupportsReasoning {
			supportsReasoning = true
		}
		ownedBy := strings.TrimSpace(item.OwnedBy)
		if ownedBy == "" {
			ownedBy = AuthIdentifier
		}
		info := pluginapi.ModelInfo{
			ID:                        id,
			Object:                    "model",
			Created:                   item.Created,
			OwnedBy:                   ownedBy,
			DisplayName:               id,
			Name:                      id,
			ContextLength:             contextLength,
			MaxCompletionTokens:       maxCompletion,
			SupportedInputModalities:  inputs,
			SupportedOutputModalities: []string{"text"},
		}
		if supportsReasoning {
			info.Thinking = &pluginapi.ThinkingSupport{Levels: []string{"low", "medium", "high"}}
		}
		models = append(models, info)
	}
	sort.Slice(models, func(i, j int) bool { return models[i].ID < models[j].ID })
	return models, nil
}

func normalizeModalities(raw []string) []string {
	have := map[string]bool{}
	for _, value := range raw {
		value = strings.ToLower(strings.TrimSpace(value))
		switch {
		case value == "text" || strings.HasPrefix(value, "text/"):
			have["text"] = true
		case value == "image" || strings.HasPrefix(value, "image/"):
			have["image"] = true
		case value == "audio" || strings.HasPrefix(value, "audio/"):
			have["audio"] = true
		case value == "video" || strings.HasPrefix(value, "video/"):
			have["video"] = true
		case value == "file" || value == "pdf" || value == "application/pdf":
			have["file"] = true
		}
	}
	out := make([]string, 0, len(have))
	for _, kind := range []string{"text", "image", "audio", "video", "file"} {
		if have[kind] {
			out = append(out, kind)
		}
	}
	return out
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

// tickCatalogs refreshes due account catalogs (60-minute light check and
// failed-startup retry backoff).
func (m *Manager) tickCatalogs() {
	now := m.now()
	m.catalogMu.Lock()
	due := make([]*accountCatalog, 0)
	for _, entry := range m.catalogs {
		if entry.nextCheck.IsZero() || now.Before(entry.nextCheck) {
			continue
		}
		due = append(due, entry)
	}
	m.catalogMu.Unlock()
	for _, entry := range due {
		m.refreshCatalogBackground(entry)
	}
}

// refreshCatalogBackground always works from the current auth file: a deleted
// account is forgotten and its key is never used again.
func (m *Manager) refreshCatalogBackground(entry *accountCatalog) {
	raw, _, found, err := m.authRecord(entry.authID)
	if err != nil {
		m.recordCatalogFailure(entry, m.now())
		return
	}
	if !found {
		m.catalogMu.Lock()
		if m.catalogs[entry.authID] == entry {
			delete(m.catalogs, entry.authID)
		}
		m.catalogMu.Unlock()
		return
	}
	apiKey := apiKeyFromStorage(raw)
	if apiKey == "" {
		m.recordCatalogFailure(entry, m.now())
		return
	}
	m.refreshCatalog("", entry, apiKey)
	if _, err := m.publishCatalog(entry, apiKey); err != nil {
		m.recordCatalogFailure(entry, m.now())
	}
}

// authRecord reads the current file of one OpenDesign account by auth ID or
// file name. found is false only when CPA answered and has no such account.
func (m *Manager) authRecord(id string) (raw []byte, fileName string, found bool, err error) {
	entries, err := m.bridge.AuthList()
	if err != nil {
		return nil, "", false, err
	}
	for _, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if strings.TrimSpace(entry.ID) != id && name != id {
			continue
		}
		if strings.TrimSpace(entry.AuthIndex) == "" {
			return nil, "", false, errors.New("account has no auth index")
		}
		got, err := m.bridge.AuthGet(entry.AuthIndex)
		if err != nil {
			return nil, "", false, err
		}
		if !isOursStorage(got.JSON) {
			return nil, "", false, errors.New("account file belongs to another provider")
		}
		return append([]byte(nil), got.JSON...), name, true, nil
	}
	return nil, "", false, nil
}
