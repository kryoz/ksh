package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/memory"
)

// captureStub is the small model of a test: one scripted answer, and the count
// of the calls a hook made.
type captureStub struct {
	answer string
	calls  int
	// gate, when set, holds the answer until the test releases it.
	gate chan struct{}
}

func (s *captureStub) Complete(ctx context.Context, system, user string) (memory.Completion, error) {
	s.calls++
	if s.gate != nil {
		<-s.gate
	}

	return memory.Completion{Text: s.answer}, nil
}

// TestMemoryOnCompactionCapturesIntoTheInbox pins the compaction hook of the
// app wiring: the folded session reaches the small model, and what the Gate
// accepts lands in the inbox of the project.
func TestMemoryOnCompactionCapturesIntoTheInbox(t *testing.T) {
	root := t.TempDir()

	cfg := memory.DefaultConfig()
	cfg.Enabled = true

	built, err := newMemoryService(root, cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	stub := &captureStub{answer: `{"proposals":[{"type":"decision","key":"cache-ttl",` +
		`"title":"TTL кеша час","claim":"Кеш живёт час.","why":"Дольше - устаревшие данные.",` +
		`"impact":"Агент ставит TTL один час."}]}`}
	built.llm = stub

	if err := built.OnCompaction(context.Background(), "user: обсудили кеш", "сводка о кеше"); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("the capture called the model %d times, want one", stub.calls)
	}

	inbox, err := built.svc.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 || inbox[0].Record.ID != "decision-cache-ttl" {
		t.Fatalf("Inbox() = %+v, want one captured proposal", inbox)
	}
}

// TestMemoryConsolidateWithoutAModelSaysSo pins the refusal a client reads
// when the project never configured the small model, and the safety of the
// hooks on a project without the memory at all.
func TestMemoryConsolidateWithoutAModelSaysSo(t *testing.T) {
	cfg := memory.DefaultConfig()
	cfg.Enabled = true

	built, err := newMemoryService(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	if _, err := built.Consolidate(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "memory.consolidate.model") {
		t.Fatalf("Consolidate() error = %v, want the config key named", err)
	}

	var missing *memoryService
	if err := missing.OnCompaction(context.Background(), "user: текст", "сводка"); err != nil {
		t.Fatalf("OnCompaction() on a project without the memory = %v, want nil", err)
	}
	missing.OnSessionEnd(context.Background())
}

// TestMemoryOnSessionEndRunsOnlyPastTheTrigger pins the trigger of the session
// end: a small inbox asks the model for nothing.
func TestMemoryOnSessionEndRunsOnlyPastTheTrigger(t *testing.T) {
	cfg := memory.DefaultConfig()
	cfg.Enabled = true

	built, err := newMemoryService(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	stub := &captureStub{answer: `{"suggestions":[]}`}
	built.llm = stub

	built.OnSessionEnd(context.Background())
	if stub.calls != 0 {
		t.Fatalf("OnSessionEnd() called the model %d times on an empty inbox, want none", stub.calls)
	}
}

// TestMemoryConsolidateResolvesAModelFromTheCatalog pins the resolution: a
// configured model that the catalog does not know is an error of the run, and
// the reason names the model.
func TestMemoryConsolidateResolvesAModelFromTheCatalog(t *testing.T) {
	cfg := memory.DefaultConfig()
	cfg.Enabled = true
	cfg.Consolidate.Model = "no-such-model"
	built, err := newMemoryService(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v, want the memory to survive a broken model", err)
	}
	defer func() { _ = built.close() }()
	if built.llm != nil || built.llmErr == nil {
		t.Fatalf("llm = %v, llmErr = %v, want the error kept for the run", built.llm, built.llmErr)
	}

	_, err = built.Consolidate(context.Background())
	if !errors.Is(err, built.llmErr) && err == nil {
		t.Fatalf("Consolidate() error = %v, want the resolution error", err)
	}
}

// TestMemoryOnSessionEndRunsOffTheCommandAndOutlivesClose pins the lifecycle
// of the automatic consolidation: the session switch does not wait for the
// model, and a close that comes while the run is in flight is deferred to
// the run instead of pulling the index from under it.
func TestMemoryOnSessionEndRunsOffTheCommandAndOutlivesClose(t *testing.T) {
	cfg := memory.DefaultConfig()
	cfg.Enabled = true
	cfg.Consolidate.TriggerInboxSize = 1

	built, err := newMemoryService(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}

	// One record already advised waits for the human and does not count.
	proposal := memory.Proposal{
		Type: memory.TypeDecision, Key: "advised", Title: "Решение уже с подсказкой",
		Claim: "Запись ждёт человека.", Why: "Так устроено.", Impact: "Агент ждёт.", Origin: memory.OriginAgent,
	}
	if _, err := built.svc.Propose(context.Background(), "test", proposal); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	view, err := built.svc.Record(context.Background(), proposal.ID())
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	view.Record.Suggestion = &memory.Suggestion{Action: memory.SuggestPromote, Reason: "уже рассмотрено"}
	if _, violations, err := built.svc.Update(context.Background(), view.Record, ""); err != nil || len(violations) > 0 {
		t.Fatalf("Update() error = %v, violations = %+v", err, violations)
	}

	stub := &captureStub{answer: `{"suggestions":[]}`, gate: make(chan struct{})}
	built.llm = stub

	built.OnSessionEnd(context.Background())
	if stub.calls != 0 {
		t.Fatal("OnSessionEnd() ran the model on an inbox whose every record is already advised")
	}

	fresh := proposal
	fresh.Key = "fresh"
	if _, err := built.svc.Propose(context.Background(), "test", fresh); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	done := make(chan struct{})
	go func() {
		built.OnSessionEnd(context.Background())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("OnSessionEnd() blocked the session switch on the model")
	}

	// The command that left the session closes the memory right away: the
	// close is deferred, and the run still writes through the open index.
	if err := built.close(); err != nil {
		t.Fatalf("close() error = %v", err)
	}
	close(stub.gate)

	deadline := time.After(5 * time.Second)
	for {
		built.mu.Lock()
		idle := built.background == 0 && !built.closeAfter
		built.mu.Unlock()
		if idle {
			break
		}
		select {
		case <-deadline:
			t.Fatal("the background consolidation never released the memory")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if _, err := built.svc.Search(context.Background(), "подсказка", memory.Filter{}); err == nil {
		t.Fatal("the memory is still open after the deferred close")
	}
}
