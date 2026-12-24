package plugin

import (
	"bytes"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const (
	quotaDisplayName = "OpenDesign"
	quotaCacheTTL    = 30 * time.Second
	quotaHTTPTimeout = 15 * time.Second

	quotaErrNotSignedIn        = "not_signed_in"
	quotaErrSignInExpired      = "sign_in_expired"
	quotaErrTemporarilyUnavail = "quota_temporarily_unavailable"
	quotaErrUnsupportedAuth    = "unsupported_auth"

	quotaMsgNotSignedIn   = "未登录 OpenDesign 账号；仅导入 API key 的账号没有配额信息"
	quotaMsgSignInExpired = "OpenDesign 登录已过期或被撤销，请重新登录"
	quotaMsgUnavailable   = "OpenDesign 配额暂时不可用"
	quotaMsgUnsupported   = "该凭据不是 OpenDesign 账号"

	staleDescription = "last known value; quota temporarily unavailable"
)

var (
	creditDigitsPattern = regexp.MustCompile(`^\d+$`)
	usdPattern          = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
)

type quotaIdentity struct {
	AuthID        string
	AuthIndex     string
	FileName      string
	Provider      string
	Metadata      map[string]any
	Attributes    map[string]string
	StorageJSON   []byte
	ControlKey    string
	AccountAPIURL string
	WorkspaceID   string
}

type quotaSuccess struct {
	Response      pluginapi.QuotaFetchResponse
	WorkspaceID   string
	WorkspaceName string
	FetchedAt     time.Time
}

type quotaResult struct {
	Response      pluginapi.QuotaFetchResponse
	HasValue      bool
	Stale         bool
	WorkspaceID   string
	WorkspaceName string
	ErrorCode     string
	ErrorMessage  string
	FetchedAt     time.Time
}

type quotaCacheEntry struct {
	lastGood    *quotaSuccess
	lastAttempt time.Time
	lastResult  quotaResult
}

type quotaFailure struct {
	code    string
	message string
}

func (m *Manager) quotaClient(callbackID, accountAPIURL string) velaClient {
	return newVelaClient(func(method, targetURL string, headers http.Header, body []byte) (pluginapi.HTTPResponse, error) {
		return m.doHTTP(callbackID, method, targetURL, headers, body, quotaHTTPTimeout)
	}, accountAPIURL)
}

func quotaIdentityFromRequest(req rpcQuotaRequest, cfg Config) quotaIdentity {
	fields, _ := decodeRawObject(req.StorageJSON)
	apiURL := accountAPIURL(cfg, storedAccountAPIURL(fields))
	workspaceID := storedWorkspaceID(fields)
	if workspaceID == "" {
		workspaceID = metadataString(req.Metadata, workspaceIDField)
	}
	return quotaIdentity{
		AuthID:        strings.TrimSpace(req.AuthID),
		AuthIndex:     strings.TrimSpace(req.AuthIndex),
		FileName:      strings.TrimSpace(req.AuthID),
		Provider:      strings.TrimSpace(req.Provider),
		Metadata:      req.Metadata,
		Attributes:    req.Attributes,
		StorageJSON:   append([]byte(nil), req.StorageJSON...),
		ControlKey:    controlKeyFromStorage(req.StorageJSON),
		AccountAPIURL: apiURL,
		WorkspaceID:   workspaceID,
	}
}

func quotaIdentityFromRaw(fileName string, raw []byte, cfg Config) (quotaIdentity, error) {
	fields, err := decodeRawObject(raw)
	if err != nil || !rawOurs(fields) {
		return quotaIdentity{}, errors.New("auth record is not an OpenDesign credential")
	}
	return quotaIdentity{
		AuthID:        fileName,
		FileName:      fileName,
		StorageJSON:   append([]byte(nil), raw...),
		ControlKey:    controlKeyFromRaw(fields),
		AccountAPIURL: accountAPIURL(cfg, storedAccountAPIURL(fields)),
		WorkspaceID:   storedWorkspaceID(fields),
	}, nil
}

func (m *Manager) fetchQuotaResult(callbackID string, id quotaIdentity, force bool) quotaResult {
	if id.ControlKey == "" {
		return quotaResult{ErrorCode: quotaErrNotSignedIn, ErrorMessage: quotaMsgNotSignedIn}
	}
	now := m.now()
	m.quotaMu.Lock()
	if m.quotaCache == nil {
		m.quotaCache = map[string]*quotaCacheEntry{}
	}
	entry := m.quotaCache[id.AuthID]
	if entry == nil {
		entry = &quotaCacheEntry{}
		m.quotaCache[id.AuthID] = entry
	}
	if !force && !entry.lastAttempt.IsZero() && now.Sub(entry.lastAttempt) < quotaCacheTTL {
		cached := entry.lastResult
		m.quotaMu.Unlock()
		return cached
	}
	m.quotaMu.Unlock()

	success, failure := m.fetchQuotaUpstream(callbackID, id)
	m.quotaMu.Lock()
	defer m.quotaMu.Unlock()
	// A concurrent sign-out, re-login or reconfiguration may have evicted
	// this entry. Never repopulate a new session with the old result.
	if m.quotaCache[id.AuthID] != entry {
		return quotaResult{ErrorCode: quotaErrTemporarilyUnavail, ErrorMessage: quotaMsgUnavailable}
	}
	entry.lastAttempt = now
	if failure == nil {
		entry.lastGood = &success
		entry.lastResult = quotaResult{
			Response:      success.Response,
			HasValue:      true,
			WorkspaceID:   success.WorkspaceID,
			WorkspaceName: success.WorkspaceName,
			FetchedAt:     success.FetchedAt,
		}
		return entry.lastResult
	}
	result := quotaResult{ErrorCode: failure.code, ErrorMessage: failure.message}
	if entry.lastGood != nil {
		result.Response = entry.lastGood.Response
		result.HasValue = true
		result.Stale = true
		result.WorkspaceID = entry.lastGood.WorkspaceID
		result.WorkspaceName = entry.lastGood.WorkspaceName
		result.FetchedAt = entry.lastGood.FetchedAt
	}
	entry.lastResult = result
	return result
}

func (m *Manager) fetchQuotaUpstream(callbackID string, id quotaIdentity) (quotaSuccess, *quotaFailure) {
	client := m.quotaClient(callbackID, id.AccountAPIURL)
	items, err := client.workspaces(id.ControlKey)
	if err != nil {
		if velaUnauthorized(err) {
			return quotaSuccess{}, &quotaFailure{code: quotaErrSignInExpired, message: quotaMsgSignInExpired}
		}
		return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
	}
	workspace, ok := pickWorkspace(items, id.WorkspaceID)
	if !ok {
		return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
	}

	raw, err := client.fundingCheckRaw(id.ControlKey, workspace.WorkspaceID)
	if err == nil {
		response, parseErr := parseFundingCheckResponse(raw, workspace.WorkspaceID)
		if parseErr != nil {
			return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
		}
		return quotaSuccess{
			Response:      response,
			WorkspaceID:   workspace.WorkspaceID,
			WorkspaceName: workspace.WorkspaceName,
			FetchedAt:     m.now(),
		}, nil
	}
	if !velaNotFound(err) {
		if velaAuthRejected(err) {
			return quotaSuccess{}, m.decideBillingAuthFailure(client, id.ControlKey)
		}
		return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
	}

	// 404 on funding-check means the endpoint is unsupported; fall back to the
	// billing snapshot (designPlanWindows + wallet).
	snapshotRaw, snapErr := client.snapshotRaw(id.ControlKey, workspace.WorkspaceID)
	if snapErr != nil {
		if velaAuthRejected(snapErr) {
			return quotaSuccess{}, m.decideBillingAuthFailure(client, id.ControlKey)
		}
		return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
	}
	response, parseErr := parseSnapshotResponse(snapshotRaw, workspace.WorkspaceID)
	if parseErr != nil {
		return quotaSuccess{}, &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
	}
	return quotaSuccess{
		Response:      response,
		WorkspaceID:   workspace.WorkspaceID,
		WorkspaceName: workspace.WorkspaceName,
		FetchedAt:     m.now(),
	}, nil
}

// decideBillingAuthFailure makes exactly one fresh workspace-directory call to
// decide whether a billing 401/403 reflects an expired sign-in or an internal
// billing failure. Only an API 401 on the directory confirms
// expiration. Permission errors and proxy blocks are inconclusive.
func (m *Manager) decideBillingAuthFailure(client velaClient, controlKey string) *quotaFailure {
	_, err := client.workspaces(controlKey)
	if velaUnauthorized(err) {
		return &quotaFailure{code: quotaErrSignInExpired, message: quotaMsgSignInExpired}
	}
	return &quotaFailure{code: quotaErrTemporarilyUnavail, message: quotaMsgUnavailable}
}

// quotaDescription advertises only the chat provider; codex/claude providers are
// never advertised even though responses/messages accounts can display quota on
// the plugin's own page.
func quotaDescription() pluginapi.QuotaDescribeResponse {
	return pluginapi.QuotaDescribeResponse{
		SupportedProviders: []string{ProviderID},
		DisplayName:        quotaDisplayName,
		SupportsReset:      false,
	}
}

// fetchQuota is the CPA quota.fetch handler. It refuses auth records that are
// not owned by OpenDesign before any key is read or request is sent.
func (m *Manager) fetchQuota(req rpcQuotaRequest) (pluginapi.QuotaFetchResponse, error) {
	if !requestIsOurs(req.Metadata, req.Attributes, req.StorageJSON) {
		return pluginapi.QuotaFetchResponse{}, pluginError(quotaErrUnsupportedAuth, quotaMsgUnsupported, http.StatusBadRequest)
	}
	id := quotaIdentityFromRequest(req, m.config())
	result := m.fetchQuotaResult(req.HostCallbackID, id, false)
	if result.ErrorCode == "" {
		return result.Response, nil
	}
	if result.HasValue && result.ErrorCode == quotaErrTemporarilyUnavail {
		return markQuotaStale(result.Response), nil
	}
	status := http.StatusBadGateway
	switch result.ErrorCode {
	case quotaErrNotSignedIn:
		status = http.StatusBadRequest
	case quotaErrSignInExpired:
		status = http.StatusUnauthorized
	}
	return pluginapi.QuotaFetchResponse{}, pluginError(result.ErrorCode, result.ErrorMessage, status)
}

func markQuotaStale(response pluginapi.QuotaFetchResponse) pluginapi.QuotaFetchResponse {
	groups := make([]pluginapi.QuotaGroup, 0, len(response.Groups))
	for _, group := range response.Groups {
		buckets := make([]pluginapi.QuotaBucket, 0, len(group.Buckets))
		for _, bucket := range group.Buckets {
			if strings.TrimSpace(bucket.Description) == "" {
				bucket.Description = staleDescription
			} else {
				bucket.Description += " (" + staleDescription + ")"
			}
			buckets = append(buckets, bucket)
		}
		group.Buckets = buckets
		groups = append(groups, group)
	}
	response.Groups = groups
	return response
}

// ---- funding-check (primary source) ----

type fundingWindow struct {
	PolicyID         string  `json:"policyId"`
	DurationSeconds  *int64  `json:"durationSeconds"`
	UsedCredits      string  `json:"usedCredits"`
	RemainingCredits string  `json:"remainingCredits"`
	LimitCredits     string  `json:"limitCredits"`
	ResetsAt         *string `json:"resetsAt"`
}

type fundingCheckPayload struct {
	SchemaVersion     *int64  `json:"schemaVersion"`
	WorkspaceID       string  `json:"workspaceId"`
	WorkspaceMemberID string  `json:"workspaceMemberId"`
	BalanceUSD        *string `json:"balanceUsd"`
	CodingPlan        *struct {
		WorkspaceID string          `json:"workspaceId"`
		Tier        *string         `json:"tier"`
		Windows     json.RawMessage `json:"windows"`
	} `json:"codingPlan"`
}

// parseFundingCheckResponse validates the funding-check payload as the official
// parser does and normalizes its coding-plan windows and wallet balance. Missing
// optional data stays unknown (omitted); never 0% or 100%.
func parseFundingCheckResponse(raw []byte, workspaceID string) (pluginapi.QuotaFetchResponse, error) {
	var payload fundingCheckPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return pluginapi.QuotaFetchResponse{}, errors.New("invalid funding-check response")
	}
	if payload.SchemaVersion == nil || *payload.SchemaVersion != 1 {
		return pluginapi.QuotaFetchResponse{}, errors.New("invalid funding-check schema")
	}
	if strings.TrimSpace(payload.WorkspaceID) != workspaceID {
		return pluginapi.QuotaFetchResponse{}, errors.New("funding-check workspace mismatch")
	}
	if strings.TrimSpace(payload.WorkspaceMemberID) == "" {
		return pluginapi.QuotaFetchResponse{}, errors.New("funding-check member missing")
	}

	var balance *float64
	if payload.BalanceUSD != nil {
		value, err := parseUSD(*payload.BalanceUSD)
		if err != nil {
			return pluginapi.QuotaFetchResponse{}, err
		}
		balance = &value
	}

	plan := ""
	buckets := make([]pluginapi.QuotaBucket, 0, 2)
	if payload.CodingPlan != nil {
		if strings.TrimSpace(payload.CodingPlan.WorkspaceID) != workspaceID {
			return pluginapi.QuotaFetchResponse{}, errors.New("funding-check plan workspace mismatch")
		}
		if payload.CodingPlan.Tier != nil {
			tier := strings.TrimSpace(*payload.CodingPlan.Tier)
			switch tier {
			case "go", "plus", "pro", "max":
				plan = formatPlan(tier)
			default:
				return pluginapi.QuotaFetchResponse{}, errors.New("funding-check tier is invalid")
			}
		}
		windowsRaw := bytes.TrimSpace(payload.CodingPlan.Windows)
		if len(windowsRaw) > 0 && !bytes.Equal(windowsRaw, []byte("null")) {
			var windows []fundingWindow
			if err := json.Unmarshal(windowsRaw, &windows); err != nil {
				return pluginapi.QuotaFetchResponse{}, errors.New("funding-check windows are invalid")
			}
			byKind := map[string]pluginapi.QuotaBucket{}
			for _, window := range windows {
				bucket, err := fundingWindowBucket(window)
				if err != nil {
					return pluginapi.QuotaFetchResponse{}, err
				}
				if bucket == nil {
					continue
				}
				if _, exists := byKind[bucket.Window]; !exists {
					byKind[bucket.Window] = *bucket
				}
			}
			buckets = orderedBuckets(byKind)
		}
	}
	return buildQuotaResponse(plan, balance, buckets), nil
}

func fundingWindowBucket(window fundingWindow) (*pluginapi.QuotaBucket, error) {
	if window.DurationSeconds == nil || *window.DurationSeconds <= 0 {
		return nil, errors.New("funding-check window duration is invalid")
	}
	remaining, err := parseCredits(window.RemainingCredits)
	if err != nil {
		return nil, err
	}
	limit, err := parseCredits(window.LimitCredits)
	if err != nil {
		return nil, err
	}
	if _, err := parseCredits(window.UsedCredits); err != nil {
		return nil, err
	}
	if limit.Sign() <= 0 || remaining.Cmp(limit) > 0 {
		return nil, errors.New("funding-check credits are invalid")
	}
	kind := windowKind(*window.DurationSeconds)
	if kind == "" {
		return nil, nil
	}
	fraction, ok := creditFraction(remaining, limit)
	if !ok {
		return nil, errors.New("funding-check credits are invalid")
	}
	bucket := &pluginapi.QuotaBucket{Window: kind, RemainingFraction: fraction}
	if window.ResetsAt != nil {
		bucket.ResetTime = normalizeResetTime(*window.ResetsAt)
	}
	return bucket, nil
}

// ---- billing snapshot (fallback when funding-check returns 404) ----

type snapshotWindow struct {
	Kind             string  `json:"kind"`
	RemainingCredits string  `json:"remainingCredits"`
	LimitCredits     string  `json:"limitCredits"`
	ResetsAt         *string `json:"resetsAt"`
}

type snapshotPayload struct {
	SchemaVersion *int64 `json:"schemaVersion"`
	WorkspaceID   string `json:"workspaceId"`
	Billing       *struct {
		PlanID *string `json:"planId"`
	} `json:"billing"`
	Plan *struct {
		Tier     string `json:"tier"`
		Interval string `json:"interval"`
	} `json:"plan"`
	Wallet *struct {
		BalanceUSD *string `json:"balanceUsd"`
	} `json:"wallet"`
	DesignPlanWindows json.RawMessage `json:"designPlanWindows"`
}

func parseSnapshotResponse(raw []byte, workspaceID string) (pluginapi.QuotaFetchResponse, error) {
	var payload snapshotPayload
	if err := json.Unmarshal(raw, &payload); err != nil {
		return pluginapi.QuotaFetchResponse{}, errors.New("invalid billing snapshot response")
	}
	if payload.SchemaVersion == nil || *payload.SchemaVersion != 1 {
		return pluginapi.QuotaFetchResponse{}, errors.New("invalid billing snapshot schema")
	}
	if strings.TrimSpace(payload.WorkspaceID) != workspaceID {
		return pluginapi.QuotaFetchResponse{}, errors.New("billing snapshot workspace mismatch")
	}
	var balance *float64
	if payload.Wallet != nil && payload.Wallet.BalanceUSD != nil {
		value, err := parseUSD(*payload.Wallet.BalanceUSD)
		if err != nil {
			return pluginapi.QuotaFetchResponse{}, err
		}
		balance = &value
	}
	plan := ""
	if payload.Billing != nil && payload.Billing.PlanID != nil {
		plan = formatPlan(*payload.Billing.PlanID)
	}
	if plan == "" && payload.Plan != nil {
		plan = formatPlan(payload.Plan.Tier)
	}
	buckets := parseSnapshotWindows(payload.DesignPlanWindows)
	return buildQuotaResponse(plan, balance, buckets), nil
}

func parseSnapshotWindows(raw json.RawMessage) []pluginapi.QuotaBucket {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}
	var windows []snapshotWindow
	if err := json.Unmarshal(trimmed, &windows); err != nil {
		return nil
	}
	byKind := map[string]pluginapi.QuotaBucket{}
	for _, window := range windows {
		kind := strings.TrimSpace(window.Kind)
		if kind != "5h" && kind != "7d" {
			return nil
		}
		remaining, err := parseCredits(window.RemainingCredits)
		if err != nil {
			return nil
		}
		limit, err := parseCredits(window.LimitCredits)
		if err != nil || limit.Sign() <= 0 || remaining.Cmp(limit) > 0 {
			return nil
		}
		fraction, ok := creditFraction(remaining, limit)
		if !ok {
			return nil
		}
		if _, exists := byKind[kind]; exists {
			continue
		}
		bucket := pluginapi.QuotaBucket{Window: kind, RemainingFraction: fraction}
		if window.ResetsAt != nil {
			bucket.ResetTime = normalizeResetTime(*window.ResetsAt)
		}
		byKind[kind] = bucket
	}
	return orderedBuckets(byKind)
}

func orderedBuckets(byKind map[string]pluginapi.QuotaBucket) []pluginapi.QuotaBucket {
	order := []string{"5h", "7d"}
	out := make([]pluginapi.QuotaBucket, 0, len(byKind))
	for _, kind := range order {
		if bucket, ok := byKind[kind]; ok {
			out = append(out, bucket)
		}
	}
	return out
}

func windowKind(durationSeconds int64) string {
	switch durationSeconds {
	case 5 * 3600:
		return "5h"
	case 7 * 24 * 3600:
		return "7d"
	default:
		return ""
	}
}

func parseCredits(raw string) (*big.Int, error) {
	if !creditDigitsPattern.MatchString(raw) {
		return nil, errors.New("credits must be a non-negative integer string")
	}
	value, ok := new(big.Int).SetString(raw, 10)
	if !ok {
		return nil, errors.New("credits are invalid")
	}
	return value, nil
}

// creditFraction computes remaining/limit using big.Rat so integer credits
// beyond float64 precision cannot collapse the ratio to 0 or 1.
func creditFraction(remaining, limit *big.Int) (float64, bool) {
	if remaining == nil || limit == nil || remaining.Sign() < 0 || limit.Sign() <= 0 || remaining.Cmp(limit) > 0 {
		return 0, false
	}
	rat := new(big.Rat).SetFrac(remaining, limit)
	value, _ := rat.Float64()
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, false
	}
	if value < 0 {
		value = 0
	}
	if value > 1 {
		value = 1
	}
	return value, true
}

func parseUSD(raw string) (float64, error) {
	trimmed := strings.TrimSpace(raw)
	if !usdPattern.MatchString(trimmed) {
		return 0, errors.New("balance must be a decimal USD string")
	}
	rat, ok := new(big.Rat).SetString(trimmed)
	if !ok {
		return 0, errors.New("balance is invalid")
	}
	value, _ := rat.Float64()
	if math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, errors.New("balance is invalid")
	}
	return value, nil
}

func normalizeResetTime(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if parsed, err := time.Parse(layout, trimmed); err == nil {
			utc := parsed.UTC()
			if year := utc.Year(); year >= 1 && year <= 9999 {
				return utc.Format(time.RFC3339)
			}
		}
	}
	return ""
}

func formatPlan(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(trimmed) > 64 {
		return ""
	}
	switch strings.ToLower(trimmed) {
	case "go":
		return "Go"
	case "plus":
		return "Plus"
	case "pro":
		return "Pro"
	case "max":
		return "Max"
	default:
		return trimmed
	}
}

func buildQuotaResponse(plan string, balance *float64, buckets []pluginapi.QuotaBucket) pluginapi.QuotaFetchResponse {
	response := pluginapi.QuotaFetchResponse{}
	if plan != "" {
		response.Subscription = &pluginapi.QuotaSubscription{Plan: plan}
	}
	if balance != nil {
		response.Summary = []pluginapi.QuotaMetric{{
			Key:      "balance",
			Label:    "Balance",
			Value:    *balance,
			Unit:     "USD",
			Format:   "currency",
			Currency: "USD",
		}}
	}
	if len(buckets) > 0 {
		response.Groups = []pluginapi.QuotaGroup{{
			DisplayName: quotaDisplayName,
			Buckets:     buckets,
		}}
	}
	return response
}
