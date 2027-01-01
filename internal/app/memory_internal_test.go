package app

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/protocol"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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

	// The capture of a compaction runs on the model of the session: the caller
	// hands that model in, and the small model of the project is only the fallback.
	sessionModel := &captureStub{answer: stub.answer}

	if err := built.OnCompaction(context.Background(), "user: обсудили кеш", "сводка о кеше", sessionModel); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}
	if sessionModel.calls != 1 || stub.calls != 0 {
		t.Fatalf("the capture ran %d times on the session model and %d on the project model, want one call on the session model",
			sessionModel.calls, stub.calls)
	}

	inbox, err := built.svc.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 || inbox[0].Record.ID != "decision-cache-ttl" {
		t.Fatalf("Inbox() = %+v, want one captured proposal", inbox)
	}
	// A session model that did not resolve leaves the capture on the small model
	// of the project: the fallback keeps the capture alive, and it is the project
	// key that switches the capture off.
	if err := built.OnCompaction(context.Background(), "user: обсудили кеш", "сводка о кеше", nil); err != nil {
		t.Fatalf("OnCompaction() with no session model = %v", err)
	}
	if stub.calls != 1 {
		t.Fatalf("the capture ran on the project model %d times, want one call once the session model is gone", stub.calls)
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
	if err := missing.OnCompaction(context.Background(), "user: текст", "сводка", nil); err != nil {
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

// writeCatalog writes one models.json into a fresh directory and loads it.
func writeCatalog(t *testing.T, content string) *config.Catalog {
	t.Helper()

	path := filepath.Join(t.TempDir(), "models.json")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	catalog, err := config.LoadCatalog(path)
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}

	return catalog
}

// TestMemoryRunResolvesTheModelOfTheRun pins the model an explicit run of the
// memory goes on: the small model the project configured, and the default
// model of the catalog when none was, because consolidate and import are
// runs a human asked for.
func TestMemoryRunResolvesTheModelOfTheRun(t *testing.T) {
	tests := []struct {
		name       string
		catalog    string
		configured string
		wantModel  string
		wantErr    string
	}{
		{
			name:       "the configured small model wins over the default",
			catalog:    `{"default":"main","models":[{"id":"small","provider":"fake"},{"id":"main","provider":"fake"}]}`,
			configured: "small",
			wantModel:  "small",
		},
		{
			name:      "no small model falls back to the default model",
			catalog:   `{"default":"main","models":[{"id":"small","provider":"fake"},{"id":"main","provider":"fake"}]}`,
			wantModel: "main",
		},
		{
			name:      "no default key takes the first entry",
			catalog:   `{"models":[{"id":"first","provider":"fake"},{"id":"second","provider":"fake"}]}`,
			wantModel: "first",
		},
		{
			name:    "no catalog names the config key",
			wantErr: "memory.consolidate.model",
		},
		{
			name:       "a configured model the catalog does not know is the error of the run",
			catalog:    `{"models":[{"id":"main","provider":"fake"}]}`,
			configured: "no-such-model",
			wantErr:    "no-such-model",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := memory.DefaultConfig()
			cfg.Enabled = true
			cfg.Consolidate.Model = test.configured

			var catalog *config.Catalog
			if test.catalog != "" {
				catalog = writeCatalog(t, test.catalog)
			}

			built, err := newMemoryService(t.TempDir(), cfg, catalog)
			if err != nil {
				t.Fatalf("newMemoryService() error = %v", err)
			}
			defer func() { _ = built.close() }()

			llm, err := built.runLLM()
			if test.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErr) {
					t.Fatalf("runLLM() error = %v, want it to name %q", err, test.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("runLLM() error = %v", err)
			}
			small, ok := llm.(smallLLM)
			if !ok {
				t.Fatalf("runLLM() = %T, want a smallLLM", llm)
			}
			if small.model.ID != test.wantModel {
				t.Fatalf("runLLM() resolved %q, want %q", small.model.ID, test.wantModel)
			}
		})
	}
}

// TestMemoryConsolidateRunsOnTheFallbackModel pins the run, not only the
// resolution: with no small model configured the consolidator goes to the
// default model of the catalog instead of refusing to start.
func TestMemoryConsolidateRunsOnTheFallbackModel(t *testing.T) {
	built, err := newMemoryService(t.TempDir(), memory.DefaultConfig(), writeCatalog(t,
		`{"models":[{"id":"main","provider":"fake"}]}`))
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	// An empty inbox asks the model for nothing: the run ends clean.
	if report, err := built.Consolidate(context.Background()); err != nil || report.Scanned != 0 {
		t.Fatalf("Consolidate() on an empty inbox = %+v, %v, want a clean run", report, err)
	}

	// A proposal in the inbox sends the run to the model: the fake provider
	// answers with no text, and the failure names the model call, not the
	// missing configuration.
	proposal := memory.Proposal{
		Type: memory.TypeDecision, Key: "fallback", Title: "Прогон на запасной модели",
		Claim: "Консолидатор идёт на модели по умолчанию.", Why: "Ключ не задан.", Impact: "Агент ждёт подсказку.",
		Origin: memory.OriginAgent,
	}
	if _, err := built.svc.Propose(context.Background(), "test", proposal); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	if _, err := built.Consolidate(context.Background()); err == nil || strings.Contains(err.Error(), "не настроен") {
		t.Fatalf("Consolidate() error = %v, want a model call and no configuration refusal", err)
	}
}

// TestMemoryFallbackModelIsSetAtBuild pins the automatic runs: with no
// consolidate.model the default model is resolved at build, so OnSessionEnd
// and OnCompaction run without a configured small model.
func TestMemoryFallbackModelIsSetAtBuild(t *testing.T) {
	built, err := newMemoryService(t.TempDir(), memory.DefaultConfig(), writeCatalog(t,
		`{"default":"main","models":[{"id":"small","provider":"fake"},{"id":"main","provider":"fake"}]}`))
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	if built.llm == nil || built.llmErr != nil {
		t.Fatalf("llm = %v, llmErr = %v, want the default model resolved at build", built.llm, built.llmErr)
	}
	small, ok := built.llm.(smallLLM)
	if !ok || small.model.ID != "main" {
		t.Fatalf("built.llm = %T %q, want the default model main", built.llm, small.model.ID)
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

// TestMemoryReviewStaleDecisions pins the review actions a stored record owes:
// the confirm refreshes the source hashes, the rewrite writes the text, the
// supersede names a replacement, the archive retires the record. The cases run
// in order over one record: they are the walk a review screen takes, and the
// last read is the proof that every step of it reached the store.
func TestMemoryReviewStaleDecisions(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "kept.sql")
	if err := os.WriteFile(source, []byte("select 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	cfg := memory.DefaultConfig()
	cfg.Enabled = true
	cfg.Embeddings.Endpoint = embeddingsStub(t)

	built, err := newMemoryService(root, cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	ctx := context.Background()
	proposal := memory.Proposal{
		Type:    memory.TypeDecision,
		Key:     "migrations-immutable",
		Title:   "Применённые миграции не редактируем",
		Claim:   "Миграции, уже накатанные на окружения, неизменяемы.",
		Why:     "На окружениях они уже применены, правка расходится с реальной схемой.",
		Impact:  "Агент создаёт новую миграцию вместо правки старой.",
		Origin:  memory.OriginUser,
		Sources: []memory.Source{{Path: "kept.sql"}},
	}
	record, violations, err := built.svc.Remember(ctx, proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	replacement := proposal
	replacement.Key = "migrations-append-only"
	replacement.Title = "Миграции только добавляем"
	replacement.Sources = nil
	next, _, err := built.svc.Remember(ctx, replacement)
	if err != nil {
		t.Fatalf("Remember() of the replacement error = %v", err)
	}

	if err := os.WriteFile(source, []byte("select 2;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	tests := []struct {
		name       string
		params     protocol.MemoryReviewParams
		wantAction string
		wantErr    bool
	}{
		{
			name:       "confirm refreshes the hashes",
			params:     protocol.MemoryReviewParams{Action: "confirm", RecordID: record.ID},
			wantAction: "confirm",
		},
		{
			name: "update rewrites the text",
			params: protocol.MemoryReviewParams{
				Action: "update", RecordID: record.ID,
				Edits: map[string]string{"claim": "Миграции пишутся один раз."},
			},
			wantAction: "update",
		},
		{
			name:    "supersede without a replacement is refused",
			params:  protocol.MemoryReviewParams{Action: "supersede", RecordID: record.ID},
			wantErr: true,
		},
		{
			name:       "supersede names the record that replaces this one",
			params:     protocol.MemoryReviewParams{Action: "supersede", RecordID: record.ID, Target: next.ID},
			wantAction: "supersede",
		},
		{
			name:       "archive retires the record",
			params:     protocol.MemoryReviewParams{Action: "archive", RecordID: record.ID},
			wantAction: "archive",
		},
		{
			name:       "search reads the archive tier",
			params:     protocol.MemoryReviewParams{Action: "search", Tier: "archive"},
			wantAction: "search",
		},
		{
			name:       "unarchive brings the record back",
			params:     protocol.MemoryReviewParams{Action: "unarchive", RecordID: record.ID},
			wantAction: "unarchive",
		},
		{
			name:       "reindex rebuilds the index",
			params:     protocol.MemoryReviewParams{Action: "reindex"},
			wantAction: "reindex",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			report, err := built.review(ctx, test.params)
			if test.wantErr {
				if err == nil {
					t.Fatalf("review(%s) = %+v, want a refusal", test.params.Action, report)
				}

				return
			}
			if err != nil {
				t.Fatalf("review(%s) error = %v", test.params.Action, err)
			}
			if report.Action != test.wantAction {
				t.Fatalf("review(%s) action = %q, want %q",
					test.params.Action, report.Action, test.wantAction)
			}
		})
	}

	view, err := built.svc.Record(ctx, record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if view.Record.Status != memory.StatusSuperseded || view.Record.SupersededBy != next.ID {
		t.Fatalf("the walk left the record %+v, want it back in the notes under %s", view.Record, next.ID)
	}
	if view.Record.Claim != "Миграции пишутся один раз." {
		t.Fatalf("the walk left the claim %q, want the rewritten one", view.Record.Claim)
	}
	if view.Stale != "" {
		t.Fatalf("the walk left the record stale: %q", view.Stale)
	}
}

// TestMemoryForwardingAnnouncesInboxArrivals pins the bridge from the memory
// bus to the agent stream: a proposal written through the service reaches a
// client as a memory_inbox event, without a reload or a project re-entry.
func TestMemoryForwardingAnnouncesInboxArrivals(t *testing.T) {
	cfg := memory.DefaultConfig()
	cfg.Enabled = true

	built, err := newMemoryService(t.TempDir(), cfg, nil)
	if err != nil {
		t.Fatalf("newMemoryService() error = %v", err)
	}
	defer func() { _ = built.close() }()

	agent := core.New(core.Config{})
	built.forwardMemoryInbox(agent)

	if _, err := built.svc.Propose(context.Background(), "test", memory.Proposal{
		Type:   memory.TypeDecision,
		Key:    "forwarded",
		Title:  "Пришедшее предложение",
		Claim:  "Клиент узнаёт о предложении из потока событий.",
		Why:    "Перезагрузка страницы не должна быть единственным способом узнать.",
		Impact: "Бейдж входящего обновляется без перезахода в проект.",
		Origin: memory.OriginAgent,
	}); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no memory_inbox event reached the agent stream")
		case event := <-agent.Events():
			if event.Type != protocol.EventMemoryInbox {
				continue
			}
			var data protocol.MemoryInboxData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("decoding memory_inbox event: %v", err)
			}
			if len(data.Records) != 1 || data.Records[0] != "decision-forwarded" {
				t.Fatalf("memory_inbox records = %v, want [decision-forwarded]", data.Records)
			}
			return
		}
	}
}

// embeddingsStub is a local OpenAI-compatible endpoint so memory tests never
// depend on a running embeddings service.
func embeddingsStub(t *testing.T) string {
	t.Helper()

	type datum struct {
		Index     int       `json:"index"`
		Embedding []float32 `json:"embedding"`
	}
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Input []string `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)

			return
		}
		data := make([]datum, len(request.Input))
		for i, text := range request.Input {
			vector := make([]float32, 4)
			for j := 0; j < len(text); j++ {
				vector[j%4] += float32(text[j]%13+1) / 100
			}
			data[i] = datum{Index: i, Embedding: vector}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(endpoint.Close)

	return endpoint.URL
}
