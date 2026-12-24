package plugin

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"

	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/accountfile"
	"github.com/fengwk/cliproxyapi-opendesign-provider/internal/opendesign"
)

const quotaHTTPTimeout = 15 * time.Second

var (
	errQuotaUnsupported   = pluginError("unsupported_auth", "该凭据不是 OpenDesign 账号", http.StatusBadRequest)
	errQuotaNotSignedIn   = pluginError("not_signed_in", "此账号只有 API Key，登录 OpenDesign 后才能查看额度", http.StatusBadRequest)
	errQuotaSignInExpired = pluginError("sign_in_expired", "OpenDesign 登录已失效，请重新登录", http.StatusUnauthorized)
	errQuotaUnavailable   = pluginError("quota_temporarily_unavailable", "OpenDesign 额度暂时无法获取，请稍后重试", http.StatusBadGateway)
)

type rpcQuotaRequest struct {
	pluginapi.QuotaFetchRequest
	HostCallbackID string `json:"host_callback_id,omitempty"`
}

func (m *Manager) handleQuotaIdentifier() ([]byte, error) {
	return okEnvelope(map[string]string{"identifier": AuthIdentifier})
}

func (m *Manager) handleQuotaDescribe() ([]byte, error) {
	return okEnvelope(pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{ProviderID},
		DisplayName:        PluginName,
	})
}

func (m *Manager) handleQuotaReset() ([]byte, error) {
	return mustEnvelope(errorResult("unsupported", "OpenDesign quota reset is unsupported", http.StatusNotImplemented))
}

func (m *Manager) handleQuotaFetch(request []byte) ([]byte, error) {
	var req rpcQuotaRequest
	if err := json.Unmarshal(request, &req); err != nil {
		return mustEnvelope(errorResult("invalid_request", "malformed quota fetch request", 0))
	}
	response, err := m.fetchQuota(req)
	if err != nil {
		return mustEnvelope(resultError(err))
	}
	return okEnvelope(response)
}

func (m *Manager) fetchQuota(req rpcQuotaRequest) (pluginapi.QuotaFetchResponse, error) {
	record, err := accountfile.Parse(req.AuthID, req.StorageJSON)
	if err != nil {
		return pluginapi.QuotaFetchResponse{}, errQuotaUnsupported
	}
	if record.ControlKey() == "" {
		return pluginapi.QuotaFetchResponse{}, errQuotaNotSignedIn
	}
	client := opendesign.NewClient(m.httpDoer(req.HostCallbackID, quotaHTTPTimeout), m.config().ResolveAccountAPIURL(record.AccountAPIURL()))
	billing, err := readBilling(client, record)
	if err != nil {
		m.log("warn", "opendesign: cannot read quota", map[string]any{"error": safeLogError(err)})
		if opendesign.IsUnauthorized(err) {
			return pluginapi.QuotaFetchResponse{}, errQuotaSignInExpired
		}
		return pluginapi.QuotaFetchResponse{}, errQuotaUnavailable
	}
	return quotaResponse(billing), nil
}

// readBilling returns an unauthorized error only when the sign-in itself is
// rejected. Billing endpoints also answer 401/403 for their own reasons, so the
// workspace directory decides.
func readBilling(client opendesign.Client, record accountfile.Record) (opendesign.Billing, error) {
	workspaces, err := client.Workspaces(record.ControlKey())
	if err != nil {
		return opendesign.Billing{}, err
	}
	// Never show a fallback workspace's quota for a different billing target.
	id := record.WorkspaceID()
	workspace, ok := opendesign.PickWorkspace(workspaces, id)
	if !ok || (id != "" && workspace.ID != id) || (id == "" && workspace.Type != "personal") {
		return opendesign.Billing{}, errors.New("account has no active workspace")
	}
	billing, err := client.Billing(record.ControlKey(), workspace.ID)
	if opendesign.IsAuthRejected(err) {
		if _, errProbe := client.Workspaces(record.ControlKey()); errProbe != nil {
			return opendesign.Billing{}, errProbe
		}
		return opendesign.Billing{}, errors.New("billing access was refused")
	}
	return billing, err
}

func quotaResponse(billing opendesign.Billing) pluginapi.QuotaFetchResponse {
	var response pluginapi.QuotaFetchResponse
	if billing.Plan != "" {
		response.Subscription = &pluginapi.QuotaSubscription{Plan: strings.ToUpper(billing.Plan[:1]) + billing.Plan[1:]}
	}
	if billing.BalanceUSD != nil {
		response.Summary = []pluginapi.QuotaMetric{{
			Key: "balance", Label: "Balance", Value: *billing.BalanceUSD,
			Unit: "USD", Format: "currency", Currency: "USD",
		}}
	}
	if len(billing.Windows) == 0 {
		return response
	}
	group := pluginapi.QuotaGroup{DisplayName: PluginName}
	for _, window := range billing.Windows {
		bucket := pluginapi.QuotaBucket{Window: window.Kind, RemainingFraction: window.RemainingFraction}
		if !window.ResetsAt.IsZero() {
			bucket.ResetTime = window.ResetsAt.Format(time.RFC3339)
		}
		group.Buckets = append(group.Buckets, bucket)
	}
	response.Groups = []pluginapi.QuotaGroup{group}
	return response
}
