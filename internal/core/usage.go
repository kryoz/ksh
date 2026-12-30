package core

import (
	"encoding/json"
	"fmt"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// UsageEntryKind discriminates the usage record among the custom session entries.
const UsageEntryKind = "usage"

// UsageEntry is the payload of the per-request custom session entry: the token
// counts the engine reported for one request, next to the estimate the compiler
// made of the same request. The pair is the calibration evidence, and the file
// is the only place it survives: usage lives in the agent's memory alone, so
// without this entry a session carries no measured token counts at all.
type UsageEntry struct {
	Kind             string  `json:"kind"`
	Model            string  `json:"model"`
	PromptTokens     int     `json:"prompt_tokens"`
	CompletionTokens int     `json:"completion_tokens"`
	CacheReadTokens  int     `json:"cache_read_tokens"`
	CacheWriteTokens int     `json:"cache_write_tokens"`
	RawPromptTokens  int     `json:"raw_prompt_tokens"`
	TokenFactor      float64 `json:"token_factor"`
}

// recordUsage appends the measured counts of one finished request. An engine
// that reports nothing leaves nothing to record, so endpoints that answer
// without usage keep their session files free of empty rows.
func (a *Agent) recordUsage(plan prompt.Plan, usage provider.Usage) {
	if usage.PromptTokens <= 0 && usage.CompletionTokens <= 0 {
		return
	}

	entry := UsageEntry{
		Kind:             UsageEntryKind,
		Model:            plan.Model.ID,
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		CacheReadTokens:  usage.CacheReadTokens,
		CacheWriteTokens: usage.CacheWriteTokens,
		RawPromptTokens:  plan.RawPromptTokens,
		TokenFactor:      plan.TokenFactor,
	}
	if _, err := a.session().Append(session.EntryCustom, entry); err != nil {
		a.emit(protocol.EventLog, protocol.LogData{
			Level:   "warn",
			Message: fmt.Sprintf("recording usage: %v", err),
		})
	}
}

// UsageRows folds the usage entries of the active branch into per-model
// totals, oldest request first within a model. A session that never recorded
// usage answers an empty slice.
func (a *Agent) UsageRows() []protocol.UsageRow {
	var rows []protocol.UsageRow
	index := map[string]int{}
	for _, entry := range a.session().Branch() {
		if entry.Type != session.EntryCustom {
			continue
		}
		var payload UsageEntry
		if err := json.Unmarshal(entry.Payload, &payload); err != nil || payload.Kind != UsageEntryKind {
			continue
		}
		i, ok := index[payload.Model]
		if !ok {
			i = len(rows)
			index[payload.Model] = i
			rows = append(rows, protocol.UsageRow{Model: payload.Model})
		}
		row := &rows[i]
		row.Requests++
		row.PromptTokens += payload.PromptTokens
		row.CompletionTokens += payload.CompletionTokens
		row.CacheReadTokens += payload.CacheReadTokens
		row.CacheWriteTokens += payload.CacheWriteTokens
	}
	return rows
}
