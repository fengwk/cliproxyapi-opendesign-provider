package plugin

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/opendesign"
)

const maintenanceInterval = 10 * time.Second

// Manager dispatches CPA's plugin calls and owns the plugin's runtime state.
// It is safe for concurrent use.
type Manager struct {
	bridge *Bridge
	now    func() time.Time

	cfgMu sync.RWMutex
	cfg   Config

	// accountMu serializes the plugin's own changes to account files.
	accountMu sync.Mutex
	// legacyFound is set while account files still need a saved upgrade.
	legacyFound atomic.Bool

	catalogMu sync.Mutex
	catalogs  map[string]*accountCatalog

	loginMu          sync.Mutex
	logins           map[string]*loginSession
	loginSaveTimeout time.Duration

	backgroundMu sync.Mutex
	background   sync.WaitGroup
	stop         chan struct{}
}

// NewManager returns a dispatcher whose host callbacks flow through bridge.
func NewManager(bridge *Bridge) *Manager {
	return &Manager{
		bridge:           bridge,
		now:              time.Now,
		cfg:              defaultConfig(),
		catalogs:         map[string]*accountCatalog{},
		logins:           map[string]*loginSession{},
		loginSaveTimeout: loginSaveTimeout,
	}
}

func (m *Manager) config() Config {
	m.cfgMu.RLock()
	defer m.cfgMu.RUnlock()
	return m.cfg
}

func (m *Manager) log(level, message string, fields map[string]any) {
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
		return m.handleAuthIdentifier()
	case pluginabi.MethodAuthParse:
		return m.handleAuthParse(request)
	case pluginabi.MethodAuthRefresh:
		return m.handleAuthRefresh()
	case pluginabi.MethodAuthLoginStart:
		return m.handleLoginStart(request)
	case pluginabi.MethodAuthLoginPoll:
		return m.handleLoginPoll(request)
	case pluginabi.MethodModelStatic:
		return okEnvelope(pluginapi.ModelResponse{})
	case pluginabi.MethodModelForAuth:
		return m.handleModelsForAuth(request)
	case pluginabi.MethodQuotaIdentifier:
		return m.handleQuotaIdentifier()
	case pluginabi.MethodQuotaDescribe:
		return m.handleQuotaDescribe()
	case pluginabi.MethodQuotaFetch:
		return m.handleQuotaFetch(request)
	case pluginabi.MethodQuotaReset:
		return m.handleQuotaReset()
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

// applyConfig installs cfg. A changed gateway makes every model list outdated.
func (m *Manager) applyConfig(cfg Config) {
	m.cfgMu.Lock()
	changed := m.cfg != cfg
	m.cfg = cfg
	m.cfgMu.Unlock()
	if !changed {
		return
	}
	m.catalogMu.Lock()
	defer m.catalogMu.Unlock()
	for _, catalog := range m.catalogs {
		catalog.nextFetch = time.Time{}
	}
}

// startMaintenance starts the background loop once; reconfigure calls it again.
func (m *Manager) startMaintenance() {
	m.backgroundMu.Lock()
	running := m.stop != nil
	if !running {
		m.stop = make(chan struct{})
	}
	m.backgroundMu.Unlock()
	if !running {
		m.goBackground(m.maintain)
	}
}

func (m *Manager) maintain(stop <-chan struct{}) {
	ticker := time.NewTicker(maintenanceInterval)
	defer ticker.Stop()
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
			m.upgradeLegacyFiles()
			m.refreshDueCatalogs()
		}
	}
}

// goBackground runs task until it returns; shutdown closes stop and waits, so
// no plugin code is running when CPA unloads the library.
func (m *Manager) goBackground(task func(stop <-chan struct{})) {
	m.backgroundMu.Lock()
	defer m.backgroundMu.Unlock()
	stop := m.stop
	m.background.Add(1)
	go func() {
		defer m.background.Done()
		task(stop)
	}()
}

func (m *Manager) shutdown() {
	m.backgroundMu.Lock()
	stop := m.stop
	m.stop = nil
	m.backgroundMu.Unlock()
	if stop != nil {
		close(stop)
	}
	m.background.Wait()
}

func (m *Manager) httpDoer(callbackID string, timeout time.Duration) opendesign.Doer {
	return func(method, targetURL string, headers http.Header, body []byte) (int, []byte, error) {
		resp, err := m.doHTTP(callbackID, method, targetURL, headers, body, timeout)
		return resp.StatusCode, resp.Body, err
	}
}

// doHTTP performs one bounded host HTTP request through host.http.do. The host
// callback applies CPA's transport policy; a timer cancels a stuck operation.
func (m *Manager) doHTTP(callbackID, method, targetURL string, headers http.Header, body []byte, timeout time.Duration) (pluginapi.HTTPResponse, error) {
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
