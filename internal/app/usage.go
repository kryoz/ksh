package app

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/protocol"
)

// Usage answers the /usage command: the token spend the open session
// recorded, per model. The report is pre-rendered text with the same totals
// as rows, so a terminal prints it and a panel draws it.
func (a *App) Usage() (json.RawMessage, error) {
	rows := a.Agent.UsageRows()
	if len(rows) == 0 {
		raw, err := json.Marshal(protocol.UsageReport{Text: "Usage\n  no requests recorded yet"})
		if err != nil {
			return nil, fmt.Errorf("encoding usage report: %w", err)
		}

		return raw, nil
	}

	lines := make([]string, 0, len(rows)+2)
	lines = append(lines, "Usage")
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

	raw, err := json.Marshal(protocol.UsageReport{Text: strings.Join(lines, "\n"), Items: rows})
	if err != nil {
		return nil, fmt.Errorf("encoding usage report: %w", err)
	}

	return raw, nil
}
