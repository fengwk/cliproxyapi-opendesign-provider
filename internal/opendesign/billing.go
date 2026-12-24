package opendesign

import (
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// Quota windows reported by OpenDesign plans.
const (
	WindowFiveHours = "5h"
	WindowSevenDays = "7d"
)

const billingSchemaVersion = 1

var (
	creditsPattern = regexp.MustCompile(`^\d+$`)
	usdPattern     = regexp.MustCompile(`^-?\d+(\.\d+)?$`)
)

// Billing is the plan usage and wallet of one workspace. Values the API did not
// report stay empty; they are never replaced with 0 or 100%.
type Billing struct {
	Plan       string
	BalanceUSD *float64
	Windows    []QuotaWindow
}

// QuotaWindow is the remaining share of one plan window.
type QuotaWindow struct {
	Kind              string
	RemainingFraction float64
	ResetsAt          time.Time
}

// Billing reads the funding check, or the billing snapshot on servers that do
// not provide the funding check.
func (c Client) Billing(controlKey, workspaceID string) (Billing, error) {
	var check fundingCheck
	err := c.billingRequest(controlKey, workspaceID, "funding-check", &check)
	if err == nil {
		return check.billing(workspaceID)
	}
	if !IsNotFound(err) {
		return Billing{}, err
	}
	var snapshot billingSnapshot
	if err := c.billingRequest(controlKey, workspaceID, "snapshot", &snapshot); err != nil {
		return Billing{}, err
	}
	return snapshot.billing(workspaceID)
}

func (c Client) billingRequest(controlKey, workspaceID, endpoint string, out any) error {
	path := "/api/v1/workspaces/" + url.PathEscape(workspaceID) + "/billing/" + endpoint
	return c.request(http.MethodGet, path, controlKey, workspaceID, nil, out)
}

type fundingCheck struct {
	SchemaVersion int     `json:"schemaVersion"`
	WorkspaceID   string  `json:"workspaceId"`
	MemberID      string  `json:"workspaceMemberId"`
	BalanceUSD    *string `json:"balanceUsd"`
	CodingPlan    *struct {
		WorkspaceID string  `json:"workspaceId"`
		Tier        *string `json:"tier"`
		Windows     []struct {
			DurationSeconds int64 `json:"durationSeconds"`
			creditWindow
		} `json:"windows"`
	} `json:"codingPlan"`
}

func (f fundingCheck) billing(workspaceID string) (Billing, error) {
	if f.SchemaVersion != billingSchemaVersion || f.WorkspaceID != workspaceID || strings.TrimSpace(f.MemberID) == "" {
		return Billing{}, errors.New("funding check response is invalid")
	}
	balance, err := parseUSD(f.BalanceUSD)
	if err != nil {
		return Billing{}, err
	}
	out := Billing{BalanceUSD: balance}
	if f.CodingPlan == nil {
		return out, nil
	}
	if f.CodingPlan.WorkspaceID != workspaceID {
		return Billing{}, errors.New("funding check plan belongs to another workspace")
	}
	if f.CodingPlan.Tier != nil {
		out.Plan = strings.TrimSpace(*f.CodingPlan.Tier)
	}
	for _, window := range f.CodingPlan.Windows {
		if window.DurationSeconds <= 0 {
			return Billing{}, errors.New("funding check window duration is invalid")
		}
		parsed, err := window.parse(windowKind(window.DurationSeconds))
		if err != nil {
			return Billing{}, err
		}
		out.addWindow(parsed)
	}
	return out, nil
}

type billingSnapshot struct {
	SchemaVersion int    `json:"schemaVersion"`
	WorkspaceID   string `json:"workspaceId"`
	Billing       struct {
		PlanID string `json:"planId"`
	} `json:"billing"`
	Plan struct {
		Tier string `json:"tier"`
	} `json:"plan"`
	Wallet struct {
		BalanceUSD *string `json:"balanceUsd"`
	} `json:"wallet"`
	Windows []struct {
		Kind string `json:"kind"`
		creditWindow
	} `json:"designPlanWindows"`
}

func (s billingSnapshot) billing(workspaceID string) (Billing, error) {
	if s.SchemaVersion != billingSchemaVersion || s.WorkspaceID != workspaceID {
		return Billing{}, errors.New("billing snapshot response is invalid")
	}
	balance, err := parseUSD(s.Wallet.BalanceUSD)
	if err != nil {
		return Billing{}, err
	}
	out := Billing{Plan: strings.TrimSpace(s.Billing.PlanID), BalanceUSD: balance}
	if out.Plan == "" {
		out.Plan = strings.TrimSpace(s.Plan.Tier)
	}
	for _, window := range s.Windows {
		parsed, err := window.parse(window.Kind)
		if err != nil {
			return Billing{}, err
		}
		out.addWindow(parsed)
	}
	return out, nil
}

// addWindow keeps the first entry of each known window, shortest window first.
func (b *Billing) addWindow(window QuotaWindow) {
	if window.Kind != WindowFiveHours && window.Kind != WindowSevenDays {
		return
	}
	for _, existing := range b.Windows {
		if existing.Kind == window.Kind {
			return
		}
	}
	if window.Kind == WindowFiveHours {
		b.Windows = append([]QuotaWindow{window}, b.Windows...)
		return
	}
	b.Windows = append(b.Windows, window)
}

func windowKind(durationSeconds int64) string {
	switch time.Duration(durationSeconds) * time.Second {
	case 5 * time.Hour:
		return WindowFiveHours
	case 7 * 24 * time.Hour:
		return WindowSevenDays
	default:
		return ""
	}
}

type creditWindow struct {
	RemainingCredits string  `json:"remainingCredits"`
	LimitCredits     string  `json:"limitCredits"`
	ResetsAt         *string `json:"resetsAt"`
}

func (w creditWindow) parse(kind string) (QuotaWindow, error) {
	remaining, okRemaining := parseCredits(w.RemainingCredits)
	limit, okLimit := parseCredits(w.LimitCredits)
	if !okRemaining || !okLimit || limit.Sign() <= 0 || remaining.Cmp(limit) > 0 {
		return QuotaWindow{}, errors.New("plan window credits are invalid")
	}
	// Credits can exceed float64 precision, so divide before converting.
	fraction, _ := new(big.Rat).SetFrac(remaining, limit).Float64()
	window := QuotaWindow{Kind: kind, RemainingFraction: fraction}
	if w.ResetsAt != nil {
		if resetsAt, err := time.Parse(time.RFC3339, *w.ResetsAt); err == nil {
			window.ResetsAt = resetsAt.UTC()
		}
	}
	return window, nil
}

func parseCredits(raw string) (*big.Int, bool) {
	if !creditsPattern.MatchString(raw) {
		return nil, false
	}
	return new(big.Int).SetString(raw, 10)
}

func parseUSD(raw *string) (*float64, error) {
	if raw == nil {
		return nil, nil
	}
	text := strings.TrimSpace(*raw)
	if !usdPattern.MatchString(text) {
		return nil, errors.New("wallet balance is invalid")
	}
	rat, ok := new(big.Rat).SetString(text)
	if !ok {
		return nil, errors.New("wallet balance is invalid")
	}
	value, _ := rat.Float64()
	return &value, nil
}
