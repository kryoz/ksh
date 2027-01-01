package app

import (
	"context"
	"errors"
	"log"

	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/tools"
)

func (m *memoryService) tools() []tools.Tool {
	if m == nil {
		return nil
	}

	return []tools.Tool{
		tools.NewMemorySearch(memorySource{svc: m.svc, sessionsDir: m.sessionsDir}),
		tools.NewMemoryGet(memorySource{svc: m.svc, sessionsDir: m.sessionsDir}),
		tools.NewMemoryPropose(memorySource{svc: m.svc, sessionsDir: m.sessionsDir}),
	}
}

// BeforeTurn is the core.Memory of the project: the block a turn carries. A
// nil receiver is a project without a memory, and the run goes on without it.
func (m *memoryService) BeforeTurn(ctx context.Context, turnID, userMsg string) (string, error) {
	if m == nil {
		return "", nil
	}

	return m.svc.BeforeTurn(ctx, turnID, userMsg)
}

// Snapshot is the system prompt block of the session: the core, or the whole
// memory in the static_full mode. A nil receiver is a project without a
// memory, and the prompt carries nothing.
func (m *memoryService) Snapshot(ctx context.Context) string {
	if m == nil {
		return ""
	}
	note, err := m.svc.Snapshot(ctx)
	if err != nil {
		log.Printf("memory: building the session snapshot: %v", err)

		return ""
	}

	return note
}

// ContextShare hands the memory the size of the first request a turn built,
// so it can report the share its block took.
func (m *memoryService) ContextShare(turnID string, promptTokens int) {
	if m == nil {
		return
	}
}

// OnCompaction captures the knowledge a compaction folded away into the
// inbox, through the Gate and on the model the session runs on, and resets the
// injection state: the blocks the compaction folded are out of the context, so
// every record may come back under the topic the session turned to. The caller
// hands that model in llm; a model that did not resolve falls back to the small
// model of the project. A project without the memory, or without a capture
// model at all, only resets.
func (m *memoryService) OnCompaction(ctx context.Context, transcript, summary string, llm memory.LLM) error {
	if m == nil {
		return nil
	}
	m.svc.ResetSession()
	if m.llm == nil {
		return nil
	}
	if llm == nil {
		llm = m.llm
	}

	return m.svc.OnCompaction(ctx, llm, transcript, summary)
}

// OnResearch captures one proposal from a finished research report into the
// inbox. A project without memory, or without a model to write the note,
// captures nothing.
func (m *memoryService) OnResearch(ctx context.Context, goal, scope, report string) error {
	if m == nil || m.llm == nil {
		return nil
	}

	return m.svc.OnResearch(ctx, m.llm, goal, scope, report)
}

// OnSessionEnd reports what the session injected and starts the consolidator
// when the inbox holds enough records without an advice yet. The run goes to
// a goroutine of its own: the session being opened must not wait for a small
// model, and the memory of the project being left stays open until the run is
// done. Every outcome is a log line.
func (m *memoryService) OnSessionEnd(ctx context.Context) {
	if m == nil {
		return
	}
	// The session ends here even without a model: a project that never set
	// one still finishes a session, and the total it injected is still owed
	// to the metrics.
	m.svc.SessionEnd()

	if m.llm == nil {
		return
	}

	cfg := m.svc.Config()
	items, err := m.svc.Inbox(ctx)
	if err != nil {
		log.Printf("memory: consolidation at session end: %v", err)

		return
	}
	// A record that already carries an advice is waiting for the human, not
	// for the model: counting it would rerun the model on every session end.
	pending := 0
	for _, item := range items {
		if item.Suggestion == nil {
			pending++
		}
	}
	if pending < cfg.Consolidate.TriggerInboxSize {
		return
	}

	m.mu.Lock()
	m.background++
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.background--
			closing := m.background == 0 && m.closeAfter
			m.closeAfter = false
			m.mu.Unlock()
			if closing {
				if err := m.close(); err != nil {
					log.Printf("memory: closing after a background consolidation: %v", err)
				}
			}
		}()

		runCtx, cancel := context.WithTimeout(ctx, cfg.Consolidate.Timeout)
		defer cancel()

		report, err := m.Consolidate(runCtx)
		if err != nil {
			log.Printf("memory: consolidation at session end: %v", err)

			return
		}
		log.Printf("memory: consolidation at session end: %d of %d records carry a suggestion",
			report.Suggested, report.Scanned)
	}()
}

// Consolidate runs the consolidator once, for a client that asked for it: the
// CLI command and the review action. It is a human's explicit run, so like the
// import it goes to the default model of the project when no small model is
// configured.
func (m *memoryService) Consolidate(ctx context.Context) (memory.ConsolidationReport, error) {
	if m == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}

	llm, err := m.runLLM()
	if err != nil {
		return memory.ConsolidationReport{}, err
	}

	return m.svc.Consolidate(ctx, llm)
}

// ConsolidateNotes runs the consolidator over the active notes: duplicates and
// stale records get a suggestion, the rest keep. Same model resolution as
// Consolidate.
func (m *memoryService) ConsolidateNotes(ctx context.Context) (memory.ConsolidationReport, error) {
	if m == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}
	llm, err := m.runLLM()
	if err != nil {
		return memory.ConsolidationReport{}, err
	}
	return m.svc.ConsolidateNotes(ctx, llm)
}

// Import drafts records from the pages of an LLM wiki once, for a client that
// asked for it: the CLI command. It is a human's explicit run, so like the
// consolidator it goes to the default model of the project when no small
// model is configured.
func (m *memoryService) Import(ctx context.Context, dir string) (memory.ImportReport, error) {
	if m == nil {
		return memory.ImportReport{}, errors.New("memory: в этом проекте память не включена")
	}

	llm, err := m.runLLM()
	if err != nil {
		return memory.ImportReport{}, err
	}

	return m.svc.Import(ctx, llm, dir)
}

// runLLM resolves the small model of one explicit run: the model the project
// configured, and the default model of the catalog when none was. The
// automatic runs keep the key as their switch.
func (m *memoryService) runLLM() (memory.LLM, error) {
	if m.llm != nil {
		return m.llm, nil
	}
	if m.llmErr != nil {
		return nil, m.llmErr
	}
	if m.catalog != nil {
		if model, ok := m.catalog.Default(); ok {
			return llmForModel(model)
		}
	}

	return nil, errors.New("memory: модель не настроена: задайте memory.consolidate.model или default в models.json")
}

// Remember is the /remember command: one record written straight into the
// notes, through the same Gate a proposal goes through. A nil receiver is a
// project without a memory, and the command says so.
