package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// CodexQuota fetches the ChatGPT plan quota from wham/usage, the Codex
// account endpoint oh-my-pi reads for /usage. The endpoint lives on the
// canonical ChatGPT origin, not under the model base URL, so a proxy base
// URL for /responses does not move it.
func CodexQuota(ctx context.Context, model Model) (*QuotaReport, error) {
	return codexQuota(ctx, model, http.DefaultClient, defaultCodexAuthPath())
}

// codexQuota is CodexQuota with the client and auth file injected, so a test
// can point the fetch at a local server.
func codexQuota(ctx context.Context, model Model, client *http.Client, authPath string) (*QuotaReport, error) {
	token, accountID, err := resolveCodexToken(ctx, model, client, authPath)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, quotaTimeout)
	defer cancel()
	endpoint := normalizeCodexBaseURL(model.BaseURL) + "/wham/usage"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building Codex quota request: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("originator", codexOriginator)
	if accountID != "" {
		req.Header.Set("chatgpt-account-id", accountID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling Codex quota endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxQuotaBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("reading Codex quota answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Codex quota endpoint returned %d: %s", resp.StatusCode, previewBody(body))
	}
	return parseCodexQuota(body)
}

// normalizeCodexBaseURL reduces a base URL to the canonical account origin:
// only chatgpt.com and chat.openai.com keep their origin, any path is
// dropped, everything else falls back to the default backend.
func normalizeCodexBaseURL(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return codexDefaultBaseURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return codexDefaultBaseURL
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "127.0.0.1" || host == "localhost" || host == "::1" {
		// A local test or proxy server: keep its address as given.
		return trimmed
	}
	if host != "chatgpt.com" && host != "chat.openai.com" {
		return codexDefaultBaseURL
	}
	return parsed.Scheme + "://" + parsed.Host + "/backend-api"
}

type codexUsageWindow struct {
	UsedPercent        *float64 `json:"used_percent"`
	LimitWindowSeconds *int64   `json:"limit_window_seconds"`
	ResetAfterSeconds  *int64   `json:"reset_after_seconds"`
	ResetAt            *int64   `json:"reset_at"`
}

type codexUsagePayload struct {
	PlanType  string `json:"plan_type"`
	RateLimit *struct {
		Allowed      bool              `json:"allowed"`
		LimitReached bool              `json:"limit_reached"`
		Primary      *codexUsageWindow `json:"primary_window"`
		Secondary    *codexUsageWindow `json:"secondary_window"`
	} `json:"rate_limit"`
	AdditionalRateLimits []struct {
		LimitName string `json:"limit_name"`
		Feature   string `json:"metered_feature"`
		RateLimit *struct {
			Primary   *codexUsageWindow `json:"primary_window"`
			Secondary *codexUsageWindow `json:"secondary_window"`
		} `json:"rate_limit"`
	} `json:"additional_rate_limits"`
	Credits *struct {
		HasCredits bool            `json:"has_credits"`
		Balance    json.RawMessage `json:"balance"`
	} `json:"credits"`
}

func parseCodexQuota(body []byte) (*QuotaReport, error) {
	var payload codexUsagePayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decoding Codex quota answer: %w", err)
	}
	report := &QuotaReport{Plan: payload.PlanType}
	if payload.RateLimit != nil {
		if limit := codexWindowLimit("requests", "plan", payload.RateLimit.Primary); limit != nil {
			report.Limits = append(report.Limits, *limit)
		}
		if limit := codexWindowLimit("requests", "plan", payload.RateLimit.Secondary); limit != nil {
			report.Limits = append(report.Limits, *limit)
		}
	}
	for _, extra := range payload.AdditionalRateLimits {
		if extra.RateLimit == nil {
			continue
		}
		label := extra.LimitName
		if label == "" {
			label = extra.Feature
		}
		if label == "" {
			label = "additional"
		}
		if limit := codexWindowLimit("requests", label, extra.RateLimit.Primary); limit != nil {
			report.Limits = append(report.Limits, *limit)
		}
		if limit := codexWindowLimit("requests", label, extra.RateLimit.Secondary); limit != nil {
			report.Limits = append(report.Limits, *limit)
		}
	}
	if payload.Credits != nil && payload.Credits.HasCredits && len(payload.Credits.Balance) > 0 {
		var balance float64
		if err := json.Unmarshal(payload.Credits.Balance, &balance); err == nil {
			report.Limits = append(report.Limits, QuotaLimit{Kind: "credits", Label: "quota", Used: balance, Limit: -1, Percent: -1})
		}
	}
	if len(report.Limits) == 0 {
		return nil, fmt.Errorf("Codex quota answer carries no windows")
	}
	return report, nil
}

func codexWindowLimit(kind, label string, w *codexUsageWindow) *QuotaLimit {
	if w == nil || w.UsedPercent == nil {
		return nil
	}
	limit := &QuotaLimit{
		Kind:    kind,
		Label:   codexWindowLabel(label, w.LimitWindowSeconds),
		Used:    -1,
		Limit:   -1,
		Percent: clampPercent(*w.UsedPercent),
	}
	if w.ResetAt != nil && *w.ResetAt > 0 {
		limit.ResetsAt = resetTime(*w.ResetAt)
	} else if w.ResetAfterSeconds != nil && *w.ResetAfterSeconds > 0 {
		limit.ResetsAt = time.Now().Add(time.Duration(*w.ResetAfterSeconds) * time.Second)
	}
	return limit
}

func codexWindowLabel(prefix string, windowSeconds *int64) string {
	if windowSeconds == nil {
		return prefix
	}
	switch *windowSeconds {
	case 18000:
		return prefix + " 5h"
	case 604800:
		return prefix + " 7d"
	case 2592000:
		return prefix + " monthly"
	default:
		return prefix + " " + time.Duration(*windowSeconds*int64(time.Second)).String()
	}
}
