package app

import (
	"encoding/json"
	"fmt"

	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// todoSaver returns the persistence hook of the todo store: every commit
// appends a custom session entry, so the list survives resume and restart.
func todoSaver(agent *core.Agent) func([]tools.TodoPhase) error {
	return func(phases []tools.TodoPhase) error {
		if _, err := agent.Session().Append(session.EntryCustom, tools.TodoEntry{Kind: tools.TodoEntryKind, Phases: phases}); err != nil {
			return fmt.Errorf("appending todo session entry: %w", err)
		}
		return nil
	}
}

// hydrateTodos loads the newest todo snapshot of the active branch into the
// store, or empties the store when the session carries none, so a fresh
// session starts with a clean list.
func hydrateTodos(store *tools.TodoStore, sess *session.Session) {
	if store == nil || sess == nil {
		return
	}

	branch := sess.Branch()
	for i := len(branch) - 1; i >= 0; i-- {
		entry := branch[i]
		if entry.Type != session.EntryCustom {
			continue
		}
		var payload tools.TodoEntry
		if err := json.Unmarshal(entry.Payload, &payload); err != nil || payload.Kind != tools.TodoEntryKind {
			continue
		}
		store.Restore(payload.Phases)

		return
	}
	store.Restore(nil)
}
