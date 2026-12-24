//go:build integration

package integration

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestKeysStayOutOfResponsesAndLogs(t *testing.T) {
	api := newAccountAPI(t)
	api.setTokenStatuses("approved")
	h := startTestHost(t, hostOptions{accountAPI: api, modelGW: newModelGateway(t)})
	waitOAuthCompleted(t, h, startOAuthLogin(t, h, false).State, 20*time.Second)
	waitHostLoginCompletion(t, api, 1)
	h.waitFor(20*time.Second, "model", func() (bool, error) { return containsString(h.models(), "od-model-a"), nil })
	h.client(http.MethodPost, "/v1/chat/completions", chatPayload("od-model-a", false))

	secrets := []string{"sk-amr-runtime-1", "ck-control-1", "device-secret-1"}
	for _, path := range []string{authFilesRoute, "/v8/management/plugins"} {
		status, raw := h.mgmt(http.MethodGet, path, nil)
		if status != http.StatusOK {
			t.Fatalf("GET %s status=%d", path, status)
		}
		assertNoSecretsInBody(t, path, raw, secrets...)
	}
	// Earlier releases served a page and an account API here.
	for _, path := range []string{"/v0/resource/plugins/" + pluginID + "/ui", "/v0/management/plugins/" + pluginID + "/accounts"} {
		if status, _ := h.mgmt(http.MethodGet, path, nil); status != http.StatusNotFound {
			t.Errorf("GET %s status=%d, want 404", path, status)
		}
	}
	h.stop()
	for _, secret := range secrets {
		if strings.Contains(h.logText(), secret) {
			t.Errorf("host log contains %s", secret)
		}
	}
}
