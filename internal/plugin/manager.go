package plugin

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

type rpcQuotaRequest struct {
	pluginapi.QuotaFetchRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

// Manager owns the immutable config snapshot, the account catalogs, the quota
// cache, the login sessions and every RPC method. It is safe for concurrent use.
type Manager struct {
	bridge *Bridge
	now    func() time.Time

	mu  sync.RWMutex
	cfg Config

	// importMu serializes account-file check-and-save mutations.
	importMu sync.Mutex

	catalogMu sync.Mutex
	catalogs  map[string]*accountCatalog

	quotaMu    sync.Mutex
	quotaCache map[string]*quotaCacheEntry

	loginMu sync.Mutex
	logins  map[string]*loginSession

	tickMu   sync.Mutex
	tickStop chan struct{}
	tickWG   sync.WaitGroup
}

// NewManager returns a dispatcher whose host callbacks flow through bridge.
func NewManager(bridge *Bridge) *Manager {
	return &Manager{
		bridge:     bridge,
		now:        time.Now,
		cfg:        defaultConfig(),
		catalogs:   map[string]*accountCatalog{},
		quotaCache: map[string]*quotaCacheEntry{},
		logins:     map[string]*loginSession{},
	}
}

func (m *Manager) config() Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg
}

func (m *Manager) setConfig(cfg Config) {
	m.mu.Lock()
	m.cfg = cfg
	m.mu.Unlock()
}

func (m *Manager) log(level, message string, fields map[string]any) {
	if m == nil || m.bridge == nil {
		return
	}
	m.bridge.Log(level, message, fields)
}

// HandleCall dispatches one host RPC method and returns the response envelope.
func (m *Manager) HandleCall(method string, request []byte) (resp []byte, err error) {
	defer func() {
		if recover() != nil {
			resp, err = mustEnvelope(errorResult("plugin_error", "internal error handling "+method, 0))
			err = nil
		}
	}()
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure:
		return m.handleLifecycle(request)
	case pluginabi.MethodPluginQuiesce:
		return okEnvelope(struct{}{})
	case pluginabi.MethodPluginShutdown:
		m.shutdown()
		return okEnvelope(struct{}{})
	case pluginabi.MethodAuthIdentifier:
		return okEnvelope(map[string]any{
			"identifier":           AuthIdentifier,
			"credential_providers": []string{ProviderID, "codex", "claude"},
		})
	case pluginabi.MethodAuthParse:
		var req pluginapi.AuthParseRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return mustEnvelope(errorResult("invalid_request", "malformed auth parse request", 0))
		}
		parsed, errParse := parseAuth(req, m.config())
		if errParse != nil {
			return mustEnvelope(errorResult("auth_failure", errParse.Error(), 0))
		}
		return okEnvelope(parsed)
	case pluginabi.MethodAuthRefresh:
		var req pluginapi.AuthRefreshRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return mustEnvelope(errorResult("invalid_request", "malformed auth refresh request", 0))
		}
		return okEnvelope(refreshAuth(req))
	case pluginabi.MethodAuthLoginStart:
		return m.handleLoginStart(request)
	case pluginabi.MethodAuthLoginPoll:
		return m.handleLoginPoll(request)
	case pluginabi.MethodModelStatic:
		return okEnvelope(pluginapi.ModelResponse{})
	case pluginabi.MethodModelForAuth:
		return m.handleModelsForAuth(request)
	case pluginabi.MethodQuotaIdentifier:
		return okEnvelope(map[string]string{"identifier": QuotaIdentifier})
	case pluginabi.MethodQuotaDescribe:
		return okEnvelope(quotaDescription())
	case pluginabi.MethodQuotaFetch:
		var req rpcQuotaRequest
		if err := json.Unmarshal(request, &req); err != nil {
			return mustEnvelope(errorResult("invalid_request", "malformed quota fetch request", 0))
		}
		result, errQuota := m.fetchQuota(req)
		if errQuota != nil {
			return mustEnvelope(resultError(errQuota))
		}
		return okEnvelope(result)
	case pluginabi.MethodQuotaReset:
		return mustEnvelope(errorResult("unsupported", "OpenDesign quota reset is unsupported", http.StatusNotImplemented))
	case pluginabi.MethodManagementRegister:
		return okEnvelope(managementRegistration())
	case pluginabi.MethodManagementHandle:
		return m.handleManagement(request)
	default:
		return mustEnvelope(errorResult("unknown_method", "unknown method: "+method, http.StatusBadRequest))
	}
}

func (m *Manager) handleLifecycle(request []byte) ([]byte, error) {
	var req struct {
		ConfigYAML    []byte `json:"config_yaml"`
		SchemaVersion uint32 `json:"schema_version"`
	}
	if len(bytes.TrimSpace(request)) > 0 {
		if err := json.Unmarshal(request, &req); err != nil {
			return mustEnvelope(errorResult("invalid_request", "malformed lifecycle request", http.StatusBadRequest))
		}
	}
	cfg, errConfig := parseConfig(req.ConfigYAML)
	if errConfig != nil {
		return mustEnvelope(errorResult("invalid_config", errConfig.Error(), http.StatusBadRequest))
	}
	reg, errRegister := registrationResponse(req.SchemaVersion)
	if errRegister != nil {
		return mustEnvelope(errorResult("unsupported_schema", errRegister.Error(), http.StatusBadRequest))
	}
	m.applyConfig(cfg)
	m.startMaintenance()
	return okEnvelope(reg)
}

func (m *Manager) applyConfig(cfg Config) {
	m.mu.Lock()
	previous := m.cfg
	m.cfg = cfg
	m.mu.Unlock()
	if previous != cfg {
		m.quotaMu.Lock()
		m.quotaCache = map[string]*quotaCacheEntry{}
		m.quotaMu.Unlock()
		m.catalogMu.Lock()
		for _, entry := range m.catalogs {
			entry.hasFetched = false
			entry.models = nil
			entry.digest = ""
			entry.nextCheck = m.now()
			entry.backoff = 0
		}
		m.catalogMu.Unlock()
	}
}

func (m *Manager) startMaintenance() {
	m.tickMu.Lock()
	if m.tickStop != nil {
		m.tickMu.Unlock()
		return
	}
	stop := make(chan struct{})
	m.tickStop = stop
	m.tickWG.Add(1)
	m.tickMu.Unlock()
	go func() {
		defer m.tickWG.Done()
		ticker := time.NewTicker(catalogTicker)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				m.loginMu.Lock()
				m.pruneLoginsLocked(m.now())
				m.loginMu.Unlock()
				m.tickCatalogs()
			}
		}
	}()
}

func (m *Manager) shutdown() {
	m.tickMu.Lock()
	stop := m.tickStop
	m.tickStop = nil
	m.tickMu.Unlock()
	if stop == nil {
		return
	}
	close(stop)
	m.tickWG.Wait()
}

// doHTTP performs one bounded host HTTP request through host.http.do. The host
// callback applies CPA's transport policy; a timer cancels a stuck operation.
func (m *Manager) doHTTP(callbackID, method, targetURL string, headers http.Header, body []byte, timeout time.Duration) (pluginapi.HTTPResponse, error) {
	if m == nil || m.bridge == nil {
		return pluginapi.HTTPResponse{}, fmt.Errorf("host bridge is unavailable")
	}
	operationID, errOpen := m.bridge.OperationOpen(callbackID)
	if errOpen != nil {
		return pluginapi.HTTPResponse{}, errOpen
	}
	if timeout > 0 {
		cancelDone := make(chan struct{})
		timer := time.AfterFunc(timeout, func() {
			defer close(cancelDone)
			m.bridge.Cancel(callbackID, operationID)
		})
		defer func() {
			if !timer.Stop() {
				<-cancelDone
			}
		}()
	}
	return m.bridge.HTTPDo(method, targetURL, headers, body, callbackID, operationID)
}
