package core_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestAgentRecordsUsageEntry(t *testing.T) {
	t.Parallel()

	reported := provider.Usage{
		PromptTokens:     120,
		CompletionTokens: 7,
		CacheReadTokens:  96,
	}

	tests := []struct {
		name     string
		usage    provider.Usage
		wantRows int
	}{
		{name: "engine reports usage", usage: reported, wantRows: 1},
		{name: "engine reports nothing", usage: provider.Usage{}, wantRows: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			agent, sess, _ := newAgent(t, [][]provider.Event{
				provider.TextTurn("hello", tc.usage),
			}, nil)
			if err := agent.Prompt(context.Background(), "hi"); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			collect(t, agent, protocol.EventAgentSettled)

			rows := usageEntries(t, sess)
			if len(rows) != tc.wantRows {
				t.Fatalf("usage entries = %d, want %d (%+v)", len(rows), tc.wantRows, rows)
			}
			if tc.wantRows == 0 {
				return
			}

			row := rows[0]
			if row.Kind != core.UsageEntryKind || row.Model != "test-model" {
				t.Fatalf("usage entry = %+v", row)
			}
			if row.PromptTokens != reported.PromptTokens ||
				row.CompletionTokens != reported.CompletionTokens ||
				row.CacheReadTokens != reported.CacheReadTokens {
				t.Fatalf("measured counts = %+v, want %+v", row, reported)
			}
			if row.RawPromptTokens <= 0 {
				t.Fatalf("raw estimate = %d, want the estimate of the same request", row.RawPromptTokens)
			}
			// The record is harness state, not a message: the model-visible
			// history of the session stays the user turn and the answer.
			if messages := sess.Messages(); len(messages) != 2 {
				t.Fatalf("session messages = %+v, want user and assistant", messages)
			}
		})
	}
}

// TestAgentUsageRows pins the per-model fold behind the /usage command: the
// totals of the active branch, in first-request order.
func TestAgentUsageRows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		turns []provider.Usage
		want  []protocol.UsageRow
	}{
		{
			name:  "no usage recorded",
			turns: nil,
			want:  nil,
		},
		{
			name:  "one model, two requests",
			turns: []provider.Usage{{PromptTokens: 100, CompletionTokens: 5, CacheReadTokens: 80}, {PromptTokens: 30, CompletionTokens: 7, CacheWriteTokens: 20}},
			want: []protocol.UsageRow{{
				Model: "test-model", Requests: 2,
				PromptTokens: 130, CompletionTokens: 12, CacheReadTokens: 80, CacheWriteTokens: 20,
			}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			turns := make([][]provider.Event, len(tc.turns))
			for i, usage := range tc.turns {
				turns[i] = provider.TextTurn("hi", usage)
			}
			agent, _, _ := newAgent(t, turns, nil)
			for range turns {
				if err := agent.Prompt(context.Background(), "hi"); err != nil {
					t.Fatalf("Prompt() error = %v", err)
				}
				collect(t, agent, protocol.EventAgentSettled)
			}

			rows := agent.UsageRows()
			if len(rows) != len(tc.want) {
				t.Fatalf("usage rows = %+v, want %+v", rows, tc.want)
			}
			for i, want := range tc.want {
				if rows[i] != want {
					t.Fatalf("usage row %d = %+v, want %+v", i, rows[i], want)
				}
			}
		})
	}
}

func usageEntries(t *testing.T, sess *session.Session) []core.UsageEntry {
	t.Helper()

	var rows []core.UsageEntry
	for _, entry := range sess.Branch() {
		if entry.Type != session.EntryCustom {
			continue
		}
		var payload core.UsageEntry
		if err := json.Unmarshal(entry.Payload, &payload); err != nil || payload.Kind != core.UsageEntryKind {
			continue
		}
		rows = append(rows, payload)
	}

	return rows
}
