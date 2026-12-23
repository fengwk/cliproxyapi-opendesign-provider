//go:build integration

package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	pluginID       = "fengwk-cliproxyapi-opendesign-provider"
	managementKey  = "test-mgmt"
	clientKey      = "test-client"
	pluginRoute    = "/v0/management/plugins/" + pluginID
	resourceRoute  = "/v0/resource/plugins/" + pluginID
	managementBase = "/v0/management"
	authFilesRoute = "/v0/management/auth-files"
	quotaFetchPath = "/v0/management/quota/fetch"
	pluginVersion  = "0.1.0"
)

var (
	cpaBinary      string
	pluginArtifact string
)

func TestMain(m *testing.M) {
	cpaBinary = strings.TrimSpace(os.Getenv("CPA_BINARY"))
	if cpaBinary == "" {
		fmt.Fprintln(os.Stderr, "integration: CPA_BINARY is required; refusing to skip")
		os.Exit(2)
	}
	absBinary, errAbs := filepath.Abs(cpaBinary)
	if errAbs != nil {
		fmt.Fprintf(os.Stderr, "integration: invalid CPA_BINARY %q: %v\n", cpaBinary, errAbs)
		os.Exit(2)
	}
	info, errStat := os.Stat(absBinary)
	if errStat != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		fmt.Fprintf(os.Stderr, "integration: CPA_BINARY %q is not an executable file; refusing to skip\n", absBinary)
		os.Exit(2)
	}
	cpaBinary = absBinary

	tmpDir, errTemp := os.MkdirTemp("", "opendesign-plugin-*")
	if errTemp != nil {
		fmt.Fprintf(os.Stderr, "integration: create temp dir: %v\n", errTemp)
		os.Exit(1)
	}
	pluginArtifact = filepath.Join(tmpDir, pluginLibraryName())
	build := exec.Command("go", "build", "-trimpath", "-buildmode=c-shared", "-o", pluginArtifact, ".")
	build.Dir = repoRoot()
	build.Env = append(os.Environ(), "CGO_ENABLED=1")
	if out, errBuild := build.CombinedOutput(); errBuild != nil {
		fmt.Fprintf(os.Stderr, "integration: build plugin: %v\n%s\n", errBuild, out)
		os.RemoveAll(tmpDir)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(tmpDir)
	os.Exit(code)
}

func repoRoot() string {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		return "."
	}
	return filepath.Dir(filepath.Dir(filepath.Dir(self)))
}

func pluginLibraryName() string {
	ext := ".so"
	if runtime.GOOS == "darwin" {
		ext = ".dylib"
	}
	return pluginID + "-v" + pluginVersion + ext
}

type testHost struct {
	t          *testing.T
	dir        string
	authDir    string
	pluginsDir string
	configPath string
	logPath    string
	port       int
	baseURL    string
	modelGW    *modelGateway
	accountAPI *accountAPI
	cmd        *exec.Cmd
	logFile    *os.File
	exited     chan error
	stopped    bool
}

type hostOptions struct {
	authFiles  map[string][]byte
	modelGW    *modelGateway
	accountAPI *accountAPI
}

func startTestHost(t *testing.T, opts hostOptions) *testHost {
	t.Helper()
	if opts.modelGW == nil {
		opts.modelGW = newModelGateway(t)
	}
	if opts.accountAPI == nil {
		opts.accountAPI = newAccountAPI(t)
	}
	h := &testHost{
		t:          t,
		dir:        t.TempDir(),
		modelGW:    opts.modelGW,
		accountAPI: opts.accountAPI,
	}
	h.authDir = filepath.Join(h.dir, "auths")
	h.pluginsDir = filepath.Join(h.dir, "plugins")
	h.configPath = filepath.Join(h.dir, "config.yaml")
	h.logPath = filepath.Join(h.dir, "host.log")
	h.port = freePort(t)
	h.baseURL = fmt.Sprintf("http://127.0.0.1:%d", h.port)

	if err := os.MkdirAll(h.authDir, 0o700); err != nil {
		t.Fatalf("create auth dir: %v", err)
	}
	for name, raw := range opts.authFiles {
		h.writeAuthFile(name, raw)
	}
	libDir := filepath.Join(h.pluginsDir, runtime.GOOS, runtime.GOARCH)
	if err := os.MkdirAll(libDir, 0o755); err != nil {
		t.Fatalf("create plugin dir: %v", err)
	}
	artifact, errRead := os.ReadFile(pluginArtifact)
	if errRead != nil {
		t.Fatalf("read plugin artifact: %v", errRead)
	}
	if errWrite := os.WriteFile(filepath.Join(libDir, pluginLibraryName()), artifact, 0o755); errWrite != nil {
		t.Fatalf("copy plugin artifact: %v", errWrite)
	}
	config := fmt.Sprintf(`config-version: 8
server:
  host: "127.0.0.1"
  port: %d
management:
  allow-remote: false
  secret-key: %q
  disable-control-panel: true
  disable-auto-update-panel: true
access:
  api-keys:
    - %q
oauth:
  auth-dir: %q
plugins:
  enabled: true
  dir: %q
  configs:
    %s:
      enabled: true
      base-url: %q
      account-api-url: %q
`, h.port, managementKey, clientKey, h.authDir, h.pluginsDir, pluginID, opts.modelGW.URL(), opts.accountAPI.URL())
	if err := os.WriteFile(h.configPath, []byte(config), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	h.start()
	t.Cleanup(h.stop)
	return h
}

func (h *testHost) writeAuthFile(name string, raw []byte) {
	h.t.Helper()
	if err := os.WriteFile(filepath.Join(h.authDir, name), raw, 0o600); err != nil {
		h.t.Fatalf("write auth file %s: %v", name, err)
	}
}

func (h *testHost) start() {
	h.t.Helper()
	logFile, errOpen := os.OpenFile(h.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if errOpen != nil {
		h.t.Fatalf("open host log: %v", errOpen)
	}
	cmd := exec.Command(cpaBinary, "--config", h.configPath, "--local-model")
	cmd.Dir = h.dir
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	if err := cmd.Start(); err != nil {
		logFile.Close()
		h.t.Fatalf("start host: %v", err)
	}
	h.cmd = cmd
	h.logFile = logFile
	h.exited = make(chan error, 1)
	go func() { h.exited <- cmd.Wait() }()
	h.stopped = false
	deadline := time.Now().Add(25 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case errExit := <-h.exited:
			h.exited <- errExit
			h.t.Fatalf("host exited during startup: %v\n%s", errExit, h.logTail())
		default:
		}
		resp, errGet := http.Get(h.baseURL + "/healthz")
		if errGet == nil {
			io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.stop()
	h.t.Fatalf("host did not become healthy at %s\n%s", h.baseURL, h.logTail())
}

func (h *testHost) stop() {
	if h == nil || h.stopped {
		return
	}
	h.stopped = true
	if h.cmd != nil && h.cmd.Process != nil {
		_ = h.cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-h.exited:
		case <-time.After(5 * time.Second):
			_ = h.cmd.Process.Kill()
			<-h.exited
		}
	}
	if h.logFile != nil {
		_ = h.logFile.Close()
		h.logFile = nil
	}
}

func (h *testHost) restart() {
	h.t.Helper()
	h.stop()
	// Wait briefly for the listener to be released.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		conn, errDial := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", h.port), 100*time.Millisecond)
		if errDial != nil {
			break
		}
		conn.Close()
		time.Sleep(50 * time.Millisecond)
	}
	h.start()
}

func (h *testHost) logTail() string {
	raw, err := os.ReadFile(h.logPath)
	if err != nil {
		return ""
	}
	text := string(raw)
	if len(text) > 4000 {
		return text[len(text)-4000:]
	}
	return text
}

func (h *testHost) logText() string {
	raw, err := os.ReadFile(h.logPath)
	if err != nil {
		return ""
	}
	return string(raw)
}

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("allocate port: %v", err)
	}
	defer listener.Close()
	return listener.Addr().(*net.TCPAddr).Port
}

func (h *testHost) do(method, path string, body any, headers map[string]string, timeout time.Duration) (int, []byte, http.Header) {
	h.t.Helper()
	var reader io.Reader
	if body != nil {
		switch value := body.(type) {
		case []byte:
			reader = bytes.NewReader(value)
		case string:
			reader = strings.NewReader(value)
		default:
			encoded, err := json.Marshal(value)
			if err != nil {
				h.t.Fatalf("marshal request body: %v", err)
			}
			reader = bytes.NewReader(encoded)
		}
	}
	req, err := http.NewRequest(method, h.baseURL+path, reader)
	if err != nil {
		h.t.Fatalf("build request %s %s: %v", method, path, err)
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	if body != nil && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	client := &http.Client{Timeout: timeout}
	resp, err := client.Do(req)
	if err != nil {
		h.t.Fatalf("%s %s failed: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, errRead := io.ReadAll(resp.Body)
	if errRead != nil {
		h.t.Fatalf("read %s %s: %v", method, path, errRead)
	}
	return resp.StatusCode, raw, resp.Header.Clone()
}

func (h *testHost) mgmt(method, path string, body any) (int, []byte) {
	h.t.Helper()
	status, raw, _ := h.do(method, path, body, map[string]string{
		"Authorization": "Bearer " + managementKey,
		"Accept":        "application/json",
	}, 30*time.Second)
	return status, raw
}

func (h *testHost) mgmtJSON(method, path string, body any, out any) int {
	h.t.Helper()
	status, raw := h.mgmt(method, path, body)
	if out != nil && len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, out); err != nil {
			h.t.Fatalf("%s %s returned non-JSON (status %d): %s (%v)", method, path, status, raw, err)
		}
	}
	return status
}

func (h *testHost) client(method, path string, body any) (int, []byte, http.Header) {
	h.t.Helper()
	return h.do(method, path, body, map[string]string{
		"Authorization": "Bearer " + clientKey,
	}, 60*time.Second)
}

type accountInfo struct {
	AuthIndex     string `json:"auth_index"`
	Name          string `json:"name"`
	ID            string `json:"id"`
	Label         string `json:"label"`
	Mode          string `json:"mode"`
	ModeValid     bool   `json:"mode_valid"`
	Provider      string `json:"provider"`
	Disabled      bool   `json:"disabled"`
	Status        string `json:"status"`
	SignedIn      bool   `json:"signed_in"`
	Email         string `json:"email"`
	UserName      string `json:"user_name"`
	WorkspaceID   string `json:"workspace_id"`
	WorkspaceName string `json:"workspace_name"`
	ModelCount    int    `json:"model_count"`
	ModelRevision int64  `json:"model_revision"`
}

func (h *testHost) accounts() []accountInfo {
	h.t.Helper()
	var payload struct {
		Accounts []accountInfo `json:"accounts"`
	}
	status := h.mgmtJSON(http.MethodGet, pluginRoute+"/accounts", nil, &payload)
	if status != http.StatusOK {
		h.t.Fatalf("list accounts status = %d", status)
	}
	return payload.Accounts
}

func (h *testHost) accountByName(name string) accountInfo {
	h.t.Helper()
	for _, account := range h.accounts() {
		if account.Name == name {
			return account
		}
	}
	h.t.Fatalf("account %q not found; accounts=%+v", name, h.accounts())
	return accountInfo{}
}

func (h *testHost) waitAccount(name string, timeout time.Duration, cond func(accountInfo) bool) accountInfo {
	h.t.Helper()
	var last accountInfo
	h.waitFor(timeout, "account "+name, func() (bool, error) {
		for _, account := range h.accounts() {
			if account.Name == name {
				last = account
				return cond(account), nil
			}
		}
		return false, nil
	})
	return last
}

func (h *testHost) authFiles() []map[string]any {
	h.t.Helper()
	var payload struct {
		Files []map[string]any `json:"files"`
	}
	status := h.mgmtJSON(http.MethodGet, authFilesRoute, nil, &payload)
	if status != http.StatusOK {
		h.t.Fatalf("auth-files status = %d", status)
	}
	return payload.Files
}

func (h *testHost) authIndexByName(name string) string {
	h.t.Helper()
	for _, file := range h.authFiles() {
		if file["name"] == name {
			index, _ := file["auth_index"].(string)
			return index
		}
	}
	h.t.Fatalf("auth file %q not found; files=%+v", name, h.authFiles())
	return ""
}

func (h *testHost) models() []string {
	h.t.Helper()
	status, raw, _ := h.client(http.MethodGet, "/v1/models", nil)
	if status != http.StatusOK {
		h.t.Fatalf("GET /v1/models status = %d: %s", status, raw)
	}
	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		h.t.Fatalf("decode /v1/models: %v", err)
	}
	ids := make([]string, 0, len(payload.Data))
	for _, item := range payload.Data {
		ids = append(ids, item.ID)
	}
	return ids
}

func (h *testHost) credentialModels(name string) []string {
	h.t.Helper()
	status, raw := h.mgmt(http.MethodGet, authFilesRoute+"/models?name="+name, nil)
	if status != http.StatusOK {
		h.t.Fatalf("credential models %q status = %d: %s", name, status, raw)
	}
	var payload struct {
		Models []struct {
			ID string `json:"id"`
		} `json:"models"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		h.t.Fatalf("decode credential models: %v", err)
	}
	ids := make([]string, 0, len(payload.Models))
	for _, item := range payload.Models {
		ids = append(ids, item.ID)
	}
	return ids
}

func (h *testHost) waitFor(timeout time.Duration, description string, cond func() (bool, error)) {
	h.t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ok, err := cond()
		if err != nil {
			lastErr = err
		} else if ok {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	h.t.Fatalf("timed out waiting for %s (last error: %v)\n%s", description, lastErr, h.logTail())
}

func containsString(list []string, want string) bool {
	for _, item := range list {
		if item == want {
			return true
		}
	}
	return false
}

func readFileBytes(t *testing.T, path string) []byte {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return raw
}
