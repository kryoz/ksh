package advisor

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

func parentAgent(t *testing.T, dir string, turns []([]provider.Event)) *core.Agent {
	t.Helper()
	sess, err := session.New(filepath.Join(dir, "parent.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	model := provider.Model{ID: "parent-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	compiler := prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model})
	anchors := anchor.NewRegistry()
	registry := tools.NewRegistry(tools.NewRead(dir, anchors), tools.NewGrep(dir, "", anchors))
	agent := core.New(core.Config{Model: model, Provider: provider.NewFake(turns...), Session: sess, Tools: registry, Compiler: compiler})
	return agent
}

func TestRuntimeReviewsTurnAndDeliversNit(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, []([]provider.Event){
		provider.TextTurn("I fixed it", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	})
	advisorFake := provider.NewFake(
		provider.ToolTurn("reviewing", provider.ToolCall{ID: "1", Name: "advise", Args: json.RawMessage(`{"note":"check the failing test before claiming done","severity":"nit"}`)}, provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
		provider.TextTurn("noted", provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
	)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 1
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	parent.SetTurnEndHook(rt.Notify)
	if err := parent.Prompt(context.Background(), "fix it"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-parent.Events():
			if ev.Type == protocol.EventAdvisorNote {
				var data protocol.AdvisorNoteData
				if err := json.Unmarshal(ev.Data, &data); err != nil {
					t.Fatalf("advisor_note data: %v", err)
				}
				if data.Severity != "nit" || data.Delivered != "tail" {
					t.Fatalf("advisor_note = %+v, want nit/tail", data)
				}
				arts := parent.Session().Artifacts()
				if len(arts) != 1 || arts[0].Kind != protocol.ArtifactAdvisor ||
					!strings.Contains(string(arts[0].Data), "check the failing test") {
					t.Fatalf("advisor artifacts = %+v, want the tail note stored for replay", arts)
				}
				if msgs := parent.Session().Messages(); len(msgs) > 0 && arts[0].After != msgs[len(msgs)-1].EntryID {
					t.Fatalf("artifact after = %q, want the last message %q", arts[0].After, msgs[len(msgs)-1].EntryID)
				}
				if !rt.WaitIdle(context.Background()) {
					t.Fatal("WaitIdle() = false, want true")
				}
				return
			}
		case <-deadline:
			t.Fatal("no advisor_note within 5s")
		}
	}
}

func TestRuntimeAgentEndAccumulates(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 1
	cfg.ReviewMode = ReviewModeAgentEnd
	advisorFake := provider.NewFake(provider.TextTurn("silent", provider.Usage{PromptTokens: 10}))
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "first turn"}); err != nil {
		t.Fatal(err)
	}
	rt.Notify(true)
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(advisorFake.Calls()) != 0 {
			t.Fatalf("advisor called on a continuing turn: %d calls", len(advisorFake.Calls()))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "final"}); err != nil {
		t.Fatal(err)
	}
	rt.Notify(false)
	waitDeadline := time.After(5 * time.Second)
	for len(advisorFake.Calls()) == 0 {
		select {
		case <-waitDeadline:
			t.Fatal("advisor did not review on agent-end")
		case <-time.After(20 * time.Millisecond):
		}
	}
	if len(advisorFake.Calls()) != 1 {
		t.Fatalf("advisor calls = %d, want 1 accumulated review", len(advisorFake.Calls()))
	}
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for !cond() {
		select {
		case <-deadline:
			t.Fatalf("timeout waiting for %s", what)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestRuntimeConcernWakesIdleParent(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, []([]provider.Event){
		provider.TextTurn("first", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
		provider.TextTurn("second", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	})
	advisorFake := provider.NewFake(
		provider.ToolTurn("reviewing", provider.ToolCall{ID: "1", Name: "advise", Args: json.RawMessage(`{"note":"wrong direction","severity":"concern"}`)}, provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
		provider.TextTurn("noted", provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
	)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 1
	// Concern auto-resume is an explicit opt-in since the default threshold
	// moved to blocker.
	cfg.ContinueSeverity = SeverityConcern
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	parent.SetTurnEndHook(rt.Notify)
	if err := parent.Prompt(context.Background(), "fix it"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	waitFor(t, "concern follow-up run", func() bool { return len(parent.Messages()) >= 4 })
}

func TestRuntimeImmunityDowngradesConcern(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	rt, err := New(parent, cfg, Options{Root: dir, Provider: provider.NewFake()}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	rt.setImmune()
	if ack := rt.submitNote(context.Background(), "check the failing test", SeverityConcern); ack != "Noted." {
		t.Fatalf("submitNote() ack = %q, want Noted.", ack)
	}
	if parent.Running() {
		t.Fatal("immune concern started a run, want downgrade to nit tail")
	}
}

func TestRuntimeBlockerIgnoresImmunity(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, []([]provider.Event){
		provider.TextTurn("resumed", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	})
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	rt, err := New(parent, cfg, Options{Root: dir, Provider: provider.NewFake()}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	rt.setImmune()
	if ack := rt.submitNote(context.Background(), "claims done without a check", SeverityBlocker); ack != "Noted." {
		t.Fatalf("submitNote() ack = %q, want Noted.", ack)
	}
	waitFor(t, "blocker follow-up run", func() bool { return len(parent.Messages()) >= 2 })
}

func TestRuntimeRetriesOnProviderError(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, []([]provider.Event){
		provider.TextTurn("done", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	})
	advisorFake := provider.NewFake(
		provider.TextTurn("error", provider.Usage{}),
		provider.TextTurn("silent", provider.Usage{PromptTokens: 10}),
	)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 1
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	parent.SetTurnEndHook(rt.Notify)
	if err := parent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	waitFor(t, "advisor retry", func() bool { return len(advisorFake.Calls()) >= 2 })
	if got := rt.Status().State; got != StateRunning {
		t.Fatalf("state = %q, want running after retry", got)
	}
}

func TestRuntimeHaltsAfterThreeDroppedDeltas(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, nil)
	turns := make([][]provider.Event, 0, 9)
	for range 9 {
		turns = append(turns, provider.TextTurn("error", provider.Usage{}))
	}
	advisorFake := provider.NewFake(turns...)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 1
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	for i := range 3 {
		if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "turn"}); err != nil {
			t.Fatal(err)
		}
		rt.Notify(false)
		want := 3 * (i + 1)
		waitFor(t, "dropped delta attempts", func() bool { return len(advisorFake.Calls()) >= want })
	}
	waitFor(t, "halted state", func() bool { return rt.Status().State == StateHalted })
	if got := len(advisorFake.Calls()); got != 9 {
		t.Fatalf("advisor calls = %d, want 9 (3 attempts per delta)", got)
	}
}
func TestNewAppliesReasoningEffort(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReasoningEffort = "high"
	rt, err := New(parent, cfg, Options{Root: dir, Provider: provider.NewFake()}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256, ReasoningEffort: "low"})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	if rt.model.ReasoningEffort != "high" {
		t.Fatalf("model.ReasoningEffort = %q, want high from advisor config", rt.model.ReasoningEffort)
	}
}
func TestRuntimeReviewsEveryFifthTurnByDefault(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, nil)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	advisorFake := provider.NewFake(provider.TextTurn("silent", provider.Usage{PromptTokens: 10}))
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	if cfg.ReviewInterval != 5 {
		t.Fatalf("default ReviewInterval = %d, want 5", cfg.ReviewInterval)
	}
	for range 4 {
		if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "turn"}); err != nil {
			t.Fatal(err)
		}
		rt.Notify(false)
	}
	deadline := time.Now().Add(200 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(advisorFake.Calls()) != 0 {
			t.Fatalf("advisor called before the fifth turn: %d calls", len(advisorFake.Calls()))
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "fifth turn"}); err != nil {
		t.Fatal(err)
	}
	rt.Notify(false)
	waitFor(t, "advisor review on the fifth turn", func() bool { return len(advisorFake.Calls()) >= 1 })
}

func TestWaitIdleForcesUneligibleDeltaAndBlockerWakesParent(t *testing.T) {
	dir := t.TempDir()
	parent := parentAgent(t, dir, [][]provider.Event{
		provider.TextTurn("resumed", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	})
	advisorFake := provider.NewFake(
		provider.ToolTurn("reviewing", provider.ToolCall{ID: "1", Name: "advise", Args: json.RawMessage(`{"note":"unfinished work","severity":"blocker"}`)}, provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
		provider.TextTurn("noted", provider.Usage{PromptTokens: 20, CompletionTokens: 5}),
	)
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.Model = "review-model"
	cfg.ReviewInterval = 5
	rt, err := New(parent, cfg, Options{Root: dir, Provider: advisorFake}, provider.Model{ID: "review-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer rt.Stop()
	if _, err := parent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "claimed done"}); err != nil {
		t.Fatal(err)
	}
	rt.Notify(false)
	if !rt.Busy() {
		t.Fatal("pending delta is not busy before WaitIdle")
	}
	if !rt.WaitIdle(context.Background()) {
		t.Fatal("WaitIdle() = false, want true")
	}
	if rt.Busy() {
		t.Fatal("advisor still busy after WaitIdle")
	}
	waitFor(t, "blocker follow-up run", func() bool { return len(parent.Messages()) >= 3 && !parent.Running() })
}
