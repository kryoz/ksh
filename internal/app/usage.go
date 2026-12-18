package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

// Usage answers the /usage command: the token spend the open session
// recorded, per model, and for a GLM model the live quota of the account.
// The report is pre-rendered text with the same totals as rows, so a terminal
// prints it and a panel draws it.
func (a *App) Usage(ctx context.Context) (json.RawMessage, error) {
	rows := a.Agent.UsageRows()

	lines := []string{"Usage"}
	if len(rows) == 0 {
		lines = append(lines, "  no requests recorded yet")
	} else {
		var totals protocol.UsageRow
		for _, row := range rows {
			lines = append(lines, fmt.Sprintf(
				"  %s: %d requests, %d prompt, %d completion, %d cache read, %d cache write tokens",
				row.Model, row.Requests, row.PromptTokens, row.CompletionTokens, row.CacheReadTokens, row.CacheWriteTokens))
			totals.Requests += row.Requests
			totals.PromptTokens += row.PromptTokens
			totals.CompletionTokens += row.CompletionTokens
			totals.CacheReadTokens += row.CacheReadTokens
			totals.CacheWriteTokens += row.CacheWriteTokens
		}
		lines = append(lines, fmt.Sprintf(
			"  total: %d requests, %d prompt, %d completion, %d cache read, %d cache write tokens",
			totals.Requests, totals.PromptTokens, totals.CompletionTokens, totals.CacheReadTokens, totals.CacheWriteTokens))
	}
	lines = append(lines, quotaLines(ctx, a.Agent.Model())...)

	raw, err := json.Marshal(protocol.UsageReport{Text: strings.Join(lines, "\n"), Items: rows})
	if err != nil {
		return nil, fmt.Errorf("encoding usage report: %w", err)
	}

	return raw, nil
}

// quotaLines fetch the live GLM Coding Plan quota for a zai model. Anything
// that goes wrong becomes one line of the report, never a command failure:
// the session totals stay useful without the account quota.
func quotaLines(ctx context.Context, model provider.Model) []string {
	if !provider.QuotaSupported(model) {
		return nil
	}

	report, err := provider.Quota(ctx, model)
	if err != nil {
		return []string{"quota: unavailable (" + err.Error() + ")"}
	}

	head := "quota (GLM Coding Plan"
	if report.Plan != "" {
		head += " " + report.Plan
	}
	lines := []string{head + ")"}
	for _, limit := range report.Limits {
		lines = append(lines, "  "+quotaLine(limit))
	}
	return lines
}

func quotaLine(limit provider.QuotaLimit) string {
	var b strings.Builder
	b.WriteString(limit.Kind)
	b.WriteString(" ")
	b.WriteString(limit.Label)
	b.WriteString(": ")
	switch {
	case limit.Used >= 0 && limit.Limit > 0:
		b.WriteString(formatQty(limit.Used))
		b.WriteString("/")
		b.WriteString(formatQty(limit.Limit))
		if limit.Percent >= 0 {
			fmt.Fprintf(&b, " (%.0f%%)", limit.Percent)
		}
	case limit.Percent >= 0:
		fmt.Fprintf(&b, "%.0f%%", limit.Percent)
	case limit.Used >= 0:
		b.WriteString(formatQty(limit.Used))
	default:
		b.WriteString("no numbers")
	}
	if !limit.ResetsAt.IsZero() {
		b.WriteString(", resets ")
		b.WriteString(limit.ResetsAt.Format("2006-01-02 15:04"))
	}
	return b.String()
}

func formatQty(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
