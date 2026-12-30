package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// quotaPath is the GLM Coding Plan quota endpoint of the Z.AI API. It sits
	// on the endpoint origin, not under the chat base path of the model.
	quotaPath = "/api/monitor/usage/quota/limit"
	// defaultQuotaOrigin serves models whose baseURL names no origin.
	defaultQuotaOrigin = "https://api.z.ai"
	// quotaTimeout bounds one quota fetch: /usage stays a short command even
	// when the quota endpoint stalls.
	quotaTimeout = 10 * time.Second
	// maxQuotaBodyBytes bounds the quota answer so a broken server cannot
	// exhaust memory.
	maxQuotaBodyBytes = 1 << 20
)

// QuotaLimit is one metered window of a provider quota. Unknown numbers are -1:
// zero is a legitimate value, so absence needs its own marker.
type QuotaLimit struct {
	// Kind is what the window meters: "tokens", "requests", "credits" or
	// "zread requests" for the built-in feature tools pool.
	Kind string
	// Label names the window: "5h", "7d", "weekly", "monthly", "quota".
	Label string
	// Used and Limit are the spend and the allotment of the window.
	Used  float64
	Limit float64
	// Percent is the used share, 0-100, exact when the endpoint sent the
	// absolute numbers, clamped when it sent only its own rounded percentage.
	Percent float64
	// ResetsAt is when the window rolls over; zero when the endpoint sent none.
	ResetsAt time.Time
}

// QuotaReport is the account quota a provider reports for the plan a model's
// key belongs to.
type QuotaReport struct {
	// Plan is the coding-plan tier, "pro" and the like; empty when the
	// endpoint names none.
	Plan   string
	Limits []QuotaLimit
}

// zaiUsageDetail is one per-model row of a feature limit.
type zaiUsageDetail struct {
	ModelCode string `json:"modelCode"`
}

// zaiLimitItem is one metered window of the Z.AI quota answer.
type zaiLimitItem struct {
	Type          string           `json:"type"`
	Usage         *float64         `json:"usage"`
	CurrentValue  *float64         `json:"currentValue"`
	Percentage    *float64         `json:"percentage"`
	NextResetTime *int64           `json:"nextResetTime"`
	Unit          int              `json:"unit"`
	Number        int              `json:"number"`
	UsageDetails  []zaiUsageDetail `json:"usageDetails"`
}

// zaiQuotaPayload is the envelope of the quota endpoint.
type zaiQuotaPayload struct {
	Success bool   `json:"success"`
	Code    int    `json:"code"`
	Msg     string `json:"msg"`
	Data    struct {
		Level  string            `json:"level"`
		Limits []json.RawMessage `json:"limits"`
	} `json:"data"`
}

// QuotaSupported reports whether the harness knows how to fetch the account
// quota of a model's provider: the Z.AI GLM endpoints and the ChatGPT
// Codex backend answer.
func QuotaSupported(model Model) bool {
	return model.Provider == "zai" || model.Provider == "openai-codex"
}

// Quota fetches the account quota of a model's provider: the GLM Coding
// Plan quota for zai, the ChatGPT plan quota for openai-codex. An account
// without a plan is an error, not an empty report: the caller renders the
// reason as one line.
func Quota(ctx context.Context, model Model) (*QuotaReport, error) {
	if model.Provider == "openai-codex" {
		return CodexQuota(ctx, model)
	}
	if model.APIKey == "" {
		return nil, errors.New("model has no API key")
	}

	ctx, cancel := context.WithTimeout(ctx, quotaTimeout)
	defer cancel()

	endpoint := quotaOrigin(model.BaseURL) + quotaPath
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building quota request: %w", err)
	}
	// The quota endpoint takes the key verbatim, without the Bearer prefix the
	// chat endpoints use.
	req.Header.Set("Authorization", model.APIKey)
	req.Header.Set("Accept", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("calling quota endpoint: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxQuotaBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("reading quota answer: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("quota endpoint returned %d: %s", resp.StatusCode, previewBody(body))
	}

	return parseQuota(body)
}

// parseQuota decodes one quota answer: the Z.AI envelope wraps the plan level
// and the metered windows.
func parseQuota(body []byte) (*QuotaReport, error) {
	var payload zaiQuotaPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decoding quota answer: %w", err)
	}

	// A pay-as-you-go account without a GLM Coding Plan answers
	// {code: 500, msg: "... no coding plan ..."}: nothing to meter.
	if !payload.Success {
		if strings.Contains(payload.Msg, "coding plan") || strings.Contains(payload.Msg, "不存在coding plan") {
			return nil, errors.New("account has no GLM Coding Plan")
		}
		return nil, fmt.Errorf("quota endpoint refused: code %d, %s", payload.Code, payload.Msg)
	}

	report := &QuotaReport{Plan: payload.Data.Level}
	for _, raw := range payload.Data.Limits {
		limit, err := parseQuotaLimit(raw)
		if err != nil {
			return nil, fmt.Errorf("decoding quota window: %w", err)
		}
		if limit != nil {
			report.Limits = append(report.Limits, *limit)
		}
	}
	if len(report.Limits) == 0 {
		return nil, errors.New("quota answer carries no windows")
	}

	return report, nil
}

// parseQuotaLimit decodes one metered window. A row without a type, or one
// that carries no number at all, renders as nothing and is dropped.
func parseQuotaLimit(raw json.RawMessage) (*QuotaLimit, error) {
	var item zaiLimitItem
	if err := json.Unmarshal(raw, &item); err != nil {
		return nil, err
	}
	if item.Type == "" {
		return nil, nil
	}

	limit := &QuotaLimit{
		Kind:    quotaKind(item.Type, item.UsageDetails),
		Label:   quotaWindowLabel(item.Unit, item.Number),
		Used:    -1,
		Limit:   -1,
		Percent: -1,
	}
	if item.CurrentValue != nil {
		limit.Used = *item.CurrentValue
	}
	if item.Usage != nil {
		limit.Limit = *item.Usage
	}
	switch {
	case item.CurrentValue != nil && item.Usage != nil && *item.Usage > 0:
		// The endpoint's own percentage is a rounded integer; the exact ratio
		// of the absolute numbers is the honest figure.
		limit.Percent = clampPercent(*item.CurrentValue / *item.Usage * 100)
	case item.Percentage != nil:
		limit.Percent = clampPercent(*item.Percentage)
	}
	if item.NextResetTime != nil {
		limit.ResetsAt = resetTime(*item.NextResetTime)
	}

	if limit.Used < 0 && limit.Limit < 0 && limit.Percent < 0 {
		return nil, nil
	}
	return limit, nil
}

// quotaKind names what the window meters.
func quotaKind(kind string, details []zaiUsageDetail) string {
	switch kind {
	case "TOKENS_LIMIT":
		return "tokens"
	case "CREDIT_LIMIT":
		return "credits"
	case "TIME_LIMIT":
		// The feature pool of the built-in search and reader tools meters
		// separately from the request quota of the conversation models.
		feature := map[string]bool{}
		for _, detail := range details {
			feature[detail.ModelCode] = true
		}
		if feature["search-prime"] && feature["web-reader"] && feature["zread"] {
			return "zread requests"
		}
		return "requests"
	default:
		return strings.ToLower(strings.TrimSuffix(kind, "_LIMIT"))
	}
}

// quotaWindowLabel names the rollover window: the endpoint encodes it as a
// unit code plus a count.
func quotaWindowLabel(unit, number int) string {
	if number <= 0 {
		number = 1
	}
	switch unit {
	case 3:
		return strconv.Itoa(number) + "h"
	case 4:
		return strconv.Itoa(number) + "d"
	case 5:
		if number == 1 {
			return "monthly"
		}
		return strconv.Itoa(number) + "mo"
	case 6:
		return "weekly"
	default:
		return "quota"
	}
}

// resetTime normalizes the epoch the endpoint sends: some answers ride
// milliseconds, some seconds.
func resetTime(v int64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	if v > 1e12 {
		return time.UnixMilli(v)
	}
	return time.Unix(v, 0)
}

func clampPercent(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 100 {
		return 100
	}
	return v
}

// quotaOrigin reduces a model base URL to its origin: the quota endpoint hangs
// next to the API root, not under the chat path.
func quotaOrigin(baseURL string) string {
	baseURL = strings.TrimSpace(baseURL)
	if baseURL == "" {
		return defaultQuotaOrigin
	}
	parsed, err := url.Parse(baseURL)
	if err != nil || parsed.Host == "" {
		return defaultQuotaOrigin
	}
	return parsed.Scheme + "://" + parsed.Host
}
