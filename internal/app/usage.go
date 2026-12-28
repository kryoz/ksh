package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

// Usage answers the /usage command: the token spend the open session
// recorded, per model, the advisor's own spend on its model, and for a GLM
// model the live quota of the account. The report is pre-rendered text with
// the same totals as rows, so a terminal prints it and a panel draws it.
func (a *App) Usage(ctx context.Context) (json.RawMessage, error) {
	rows := a.Agent.UsageRows()
	advisor := advisorUsage(a.current())

	var b strings.Builder
	b.WriteString("Usage\n")
	b.WriteString("\nSession\n")
	if len(rows) == 0 {
		b.WriteString("  no requests recorded yet\n")
	} else {
		var totals protocol.UsageRow
		for _, row := range rows {
			totals.Requests += row.Requests
			totals.PromptTokens += row.PromptTokens
			totals.CompletionTokens += row.CompletionTokens
			totals.CacheReadTokens += row.CacheReadTokens
			totals.CacheWriteTokens += row.CacheWriteTokens
		}
		for _, line := range usageTableLines(rows, totals) {
			b.WriteString(line + "\n")
		}
	}
	if advisor != nil {
		b.WriteString("\nAdvisor\n")
		b.WriteString("  " + advisorLine(advisor) + "\n")
		if q := advisorQuotaLines(ctx, a.current(), advisor, a.Agent.Model()); len(q) > 0 {
			for _, line := range q {
				b.WriteString(line + "\n")
			}
		}
	}
	if q := quotaLines(ctx, a.Agent.Model()); len(q) > 0 {
		b.WriteString("\n")
		for _, line := range q {
			b.WriteString(line + "\n")
		}
	}
	text := strings.TrimRight(b.String(), "\n")

	raw, err := json.Marshal(protocol.UsageReport{Text: text, Items: rows, Advisor: advisor})
	if err != nil {
		return nil, fmt.Errorf("encoding usage report: %w", err)
	}
	return raw, nil
}

// advisorUsage is the advisor's state and spend for the report: the model it
// runs on and the totals of its own session. Nil when no project is open.
func advisorUsage(proj *project) *protocol.AdvisorUsage {
	if proj == nil {
		return nil
	}
	st := proj.advisorStatus()
	out := &protocol.AdvisorUsage{
		Enabled:         st.Enabled,
		Model:           st.Model,
		State:           st.State,
		ReasoningEffort: st.ReasoningEffort,
	}
	if proj.advisor != nil {
		for _, row := range proj.advisor.UsageRows() {
			out.Requests += row.Requests
			out.PromptTokens += row.PromptTokens
			out.CompletionTokens += row.CompletionTokens
			out.CacheReadTokens += row.CacheReadTokens
			out.CacheWriteTokens += row.CacheWriteTokens
		}
	}
	return out
}

// advisorLine is the one-line advisor summary under the Advisor heading: the
// state and model when idle, the spend when it has run.
func advisorLine(a *protocol.AdvisorUsage) string {
	switch {
	case !a.Enabled:
		if a.Model == "" {
			return "disabled (no model configured)"
		}
		return fmt.Sprintf("disabled (model %q configured)", a.Model)
	case a.State == advisor.StateNoModel:
		if a.Model == "" {
			return "enabled, but no model configured"
		}
		return fmt.Sprintf("enabled, but model %q not running", a.Model)
	default:
		var b strings.Builder
		fmt.Fprintf(&b, "%s: %s", a.State, a.Model)
		if a.ReasoningEffort != "" {
			fmt.Fprintf(&b, " (effort %s)", a.ReasoningEffort)
		}
		if a.Requests == 0 {
			b.WriteString(" - no requests recorded yet")
			return b.String()
		}
		fmt.Fprintf(&b, " - %s requests, %s prompt, %s completion, %s cache read, %s cache write tokens",
			formatCount(a.Requests), formatCount(a.PromptTokens), formatCount(a.CompletionTokens),
			formatCount(a.CacheReadTokens), formatCount(a.CacheWriteTokens))
		return b.String()
	}
}

// usageTableLines renders per-model totals and the total as an aligned table:
// the model column left-aligned, the counts right-aligned, so the numbers line
// up down the column instead of drifting with the model name.
func usageTableLines(rows []protocol.UsageRow, totals protocol.UsageRow) []string {
	headers := []string{"MODEL", "REQ", "PROMPT", "COMPLETION", "CACHE READ", "CACHE WRITE"}
	render := func(r protocol.UsageRow) []string {
		return []string{
			r.Model,
			formatCount(r.Requests),
			formatCount(r.PromptTokens),
			formatCount(r.CompletionTokens),
			formatCount(r.CacheReadTokens),
			formatCount(r.CacheWriteTokens),
		}
	}
	lines := make([][]string, 0, len(rows)+2)
	lines = append(lines, headers)
	for _, row := range rows {
		lines = append(lines, render(row))
	}
	total := render(totals)
	total[0] = "TOTAL"
	lines = append(lines, total)
	widths := make([]int, len(headers))
	for _, line := range lines {
		for i, cell := range line {
			if len(cell) > widths[i] {
				widths[i] = len(cell)
			}
		}
	}
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		var b strings.Builder
		b.WriteString("  ")
		for i, cell := range line {
			if i == 0 {
				b.WriteString(cell + strings.Repeat(" ", widths[i]-len(cell)))
			} else {
				b.WriteString(strings.Repeat(" ", widths[i]-len(cell)) + cell)
			}
			if i < len(line)-1 {
				b.WriteString("  ")
			}
		}
		out = append(out, b.String())
	}
	return out
}

// formatCount renders a token count with thousands separators, so a large
// spend reads as 1,234,567 instead of a run of digits.
func formatCount(n int) string {
	s := strconv.Itoa(n)
	if len(s) <= 3 {
		return s
	}
	var b strings.Builder
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
	}
	for i := rem; i < len(s); i += 3 {
		if b.Len() > 0 {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

// quotaLines fetch the live GLM Coding Plan quota for a zai model. Anything
// that goes wrong becomes one line of the report, never a command failure:
// the session totals stay useful without the account quota.
func quotaLines(ctx context.Context, model provider.Model) []string {
	return quotaLinesLabel(ctx, model, "", "")
}

// advisorQuotaLines fetch the quota of the advisor's own model, when it is a
// cloud model with a known quota endpoint. A model on the same endpoint and
// key as the main one is skipped: the main quota below already covers the
// same account, even when the advisor model has a different id.
func advisorQuotaLines(ctx context.Context, proj *project, advisor *protocol.AdvisorUsage, main provider.Model) []string {
	if proj == nil || advisor.Model == "" {
		return nil
	}
	model, ok := proj.catalog.Get(advisor.Model)
	if !ok {
		return nil
	}
	if model.BaseURL == main.BaseURL && model.APIKey == main.APIKey {
		return nil
	}
	return quotaLinesLabel(ctx, model, "advisor ", "  ")
}

func quotaLinesLabel(ctx context.Context, model provider.Model, label, indent string) []string {
	if !provider.QuotaSupported(model) {
		return nil
	}
	report, err := provider.Quota(ctx, model)
	if err != nil {
		return []string{indent + label + "quota: unavailable (" + err.Error() + ")"}
	}
	kind := "GLM Coding Plan"
	if model.Provider == "openai-codex" {
		kind = "ChatGPT"
	}
	head := indent + label + "quota (" + kind
	if report.Plan != "" {
		head += " " + report.Plan
	}
	lines := []string{head + ")"}
	for _, limit := range report.Limits {
		lines = append(lines, indent+"  "+quotaLine(limit))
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
