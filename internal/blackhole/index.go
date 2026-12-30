package blackhole

import (
	"encoding/json"
	"fmt"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// minLiveEntries is the smallest window worth compacting: below it the summary
// would cost more than the history it replaces.
const minLiveEntries = 4

// Entry is one message of a session branch, numbered for recall. The number is
// the handle the model sees in a summary and types back into recall, so it is
// derived from the branch order and does not move while the branch grows.
type Entry struct {
	Index int
	ID    string
	Role  string
	Name  string
	Text  string
	Calls []provider.ToolCall
	// CallKey is the argument the tool result answers: the command of a shell
	// run, the path of an edit. A later success counts as a fix only for the
	// call it answers, so the key is what two results are compared on.
	CallKey string
}

// History is the searchable part of one session branch: every message entry it
// holds, plus the compaction that stands in for the folded ones.
type History struct {
	Entries []Entry
	// Summary is the newest compaction summary of the branch, empty when the
	// conversation has never been compacted.
	Summary string
	// Boundary is the 1-based index of the first entry the summary does NOT
	// cover, 0 when there is no compaction.
	Boundary int
}

// Live returns the entries no compaction has folded away. The boundary entry is
// the first one that stays raw, which is the rule the model-visible history
// follows in the session package.
func (h History) Live() []Entry {
	if h.Boundary <= 0 || h.Boundary > len(h.Entries) {
		return h.Entries
	}

	return h.Entries[h.Boundary-1:]
}

// Load indexes the message entries of the active branch. Compaction entries are
// read for their boundary and their summary, never as searchable messages: the
// summary is a rendering of entries the branch still holds.
func Load(sess *session.Session) (History, error) {
	if sess == nil {
		return History{}, fmt.Errorf("reading the session: no session is open")
	}

	var history History
	byID := make(map[string]int)
	// keysByCall answers a tool result with the call it answers, which the
	// result itself names only by id. The assistant entry precedes its results,
	// so the call is known by the time a result is indexed.
	keysByCall := make(map[string]string)
	for _, record := range sess.Branch() {
		switch record.Type {
		case session.EntryMessage:
			var msg provider.Message
			if err := json.Unmarshal(record.Payload, &msg); err != nil {
				return History{}, fmt.Errorf("parsing session entry %s: %w", record.ID, err)
			}
			entry := Entry{
				Index:   len(history.Entries) + 1,
				ID:      record.ID,
				Role:    msg.Role,
				Name:    msg.Name,
				Text:    msg.Content,
				Calls:   msg.ToolCalls,
				CallKey: keysByCall[msg.ToolCallID],
			}
			for _, call := range msg.ToolCalls {
				keysByCall[call.ID] = argSummary(call)
			}
			byID[record.ID] = len(history.Entries) + 1
			history.Entries = append(history.Entries, entry)
		case session.EntryCompaction:
			var compaction session.Compaction
			if err := json.Unmarshal(record.Payload, &compaction); err != nil {
				return History{}, fmt.Errorf("parsing session compaction %s: %w", record.ID, err)
			}
			history.Summary = compaction.Summary
			history.Boundary = byID[compaction.Boundary]
		default:
		}
	}

	return history, nil
}
