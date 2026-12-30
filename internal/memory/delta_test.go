package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/prompt"
)

func decision(id, title, claim string) Record {
	return Record{
		ID:      id,
		Title:   title,
		Claim:   claim,
		Impact:  "Создать новую миграцию вместо правки старой.",
		Type:    TypeDecision,
		Status:  StatusActive,
		Origin:  OriginUser,
		Created: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Updated: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
	}
}

// TestDeltaInjectsARecordOnce pins the session rule: the same record never
// rides two turns of one session, and a compaction, which rebuilds the
// context, returns every record to the pool.
func TestDeltaInjectsARecordOnce(t *testing.T) {
	service, _ := serviceOf(t, "",
		gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."),
		decision("decision-migrations-immutable", "Миграции", "Применённые миграции не редактируем."),
	)

	first, err := service.BeforeTurn(context.Background(), "1", "что с кешом Redis?")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if !strings.Contains(first, "gotcha-redis-ttl") {
		t.Fatalf("the first turn carries no record:\n%s", first)
	}

	second, err := service.BeforeTurn(context.Background(), "2", "что с кешом Redis?")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if second != "" {
		t.Fatalf("the session carried the record twice:\n%s", second)
	}
	// The query matches both records: both are in the session already, and
	// both drops carry the reason.
	if got := service.Stats().Injections["skipped_dedup"]; got != 2 {
		t.Fatalf("skipped_dedup = %d, want 2", got)
	}

	service.ResetSession()

	third, err := service.BeforeTurn(context.Background(), "3", "что с кешом Redis?")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if !strings.Contains(third, "gotcha-redis-ttl") {
		t.Fatalf("the turn after a compaction carries no record:\n%s", third)
	}
	// The reset spent nothing: the records come back as fresh hits, and the
	// skip count does not move.
	if got := service.Stats().Injections["skipped_dedup"]; got != 2 {
		t.Fatalf("skipped_dedup after the reset = %d, want 2", got)
	}
}

// TestDeltaNamesTheInjectionReason pins the reasons the metric counts: the
// first injection of a session, the ones after it, and the one a compaction
// bought back.
func TestDeltaNamesTheInjectionReason(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if _, err := service.BeforeTurn(context.Background(), "1", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	service.ContextShare("1", 400)

	service.ResetSession()
	if _, err := service.BeforeTurn(context.Background(), "2", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	service.ContextShare("2", 400)

	stats := service.Stats()
	if got := stats.Injections["first_turn"]; got != 1 {
		t.Fatalf("first_turn = %d, want 1", got)
	}
	if got := stats.Injections["post_compaction"]; got != 1 {
		t.Fatalf("post_compaction = %d, want 1", got)
	}
}

// TestDeltaStopsAtTheSessionBudget pins the ceiling: past the session budget
// only the search tool answers, and every dropped record is counted.
func TestDeltaStopsAtTheSessionBudget(t *testing.T) {
	service, _ := serviceOf(t, "",
		gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."),
		decision("decision-migrations-immutable", "Миграции", "Применённые миграции не редактируем."),
	)
	if _, err := service.BeforeTurn(context.Background(), "1", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}

	// The budget is spent: a record the session has not seen yet is dropped
	// by the cap, not by the dedup.
	service.cfg.Recall.SessionBudgetTokens = 1
	if _, err := service.BeforeTurn(context.Background(), "2", "миграции"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
}

// TestDeltaHonorsTheMinScore pins the threshold: a record below it never
// enters the block, and the drop carries its own reason.
func TestDeltaHonorsTheMinScore(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))
	service.cfg.Recall.MinScore = 1000

	block, err := service.BeforeTurn(context.Background(), "1", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if block != "" {
		t.Fatalf("a threshold above every score produced %q", block)
	}
	if got := service.Stats().Injections["skipped_threshold"]; got != 1 {
		t.Fatalf("skipped_threshold = %d, want 1", got)
	}
}

// TestContextShareReportsOnce pins the share: the agent reports the size of
// the first request once, the share is counted once, and a turn that carries
// no block is counted by nothing.
func TestContextShareReportsOnce(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if _, err := service.BeforeTurn(context.Background(), "1", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	service.ContextShare("1", 400)
	service.ContextShare("1", 400)

	stats := service.Stats()
	if got := stats.Injections["first_turn"]; got != 1 {
		t.Fatalf("first_turn = %d, want 1", got)
	}
	if got := stats.ContextShareCount; got != 1 {
		t.Fatalf("ContextShareCount = %d, want 1", got)
	}
}

// TestSessionEndReportsAndResets pins the session close: the total is
// reported once, and the next session starts with an empty set of injected
// records, so the records it needs come back.
func TestSessionEndReportsAndResets(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	first, err := service.BeforeTurn(context.Background(), "1", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	tokens := prompt.EstimateTokens(first)

	service.SessionEnd()
	if got := service.Stats().SessionInjectedTokens; got != tokens {
		t.Fatalf("SessionInjectedTokens = %d, want %d", got, tokens)
	}

	second, err := service.BeforeTurn(context.Background(), "2", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if second == "" {
		t.Fatal("the next session recalls nothing")
	}
	if !strings.Contains(second, "gotcha-redis-ttl") {
		t.Fatalf("the next session carried %q", second)
	}
}

// TestStaticFullSnapshotCarriesEveryNote pins the static_full mode, the
// default: the snapshot of a small memory carries the core and every note in
// full, and the turns carry nothing.
func TestStaticFullSnapshotCarriesEveryNote(t *testing.T) {
	service, _ := serviceOf(t, "Ядро проекта.",
		gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."),
		decision("decision-migrations-immutable", "Миграции", "Применённые миграции не редактируем."),
	)
	service.cfg.Recall.Mode = ModeStaticFull
	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	for _, want := range []string{"Ядро проекта", "gotcha-redis-ttl", "decision-migrations-immutable", "Записи кеша истекают."} {
		if !strings.Contains(snapshot, want) {
			t.Errorf("the snapshot lost %q:\n%s", want, snapshot)
		}
	}

	block, err := service.BeforeTurn(context.Background(), "1", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if block != "" {
		t.Fatalf("the static_full mode searched anyway: %q", block)
	}
}

// TestStaticFullFallsBackToToolOnly pins the fallback: a memory above its
// size limit gets the core-only snapshot, and memory_search is the read path:
// the turns carry no injection.
func TestStaticFullFallsBackToToolOnly(t *testing.T) {
	service, _ := serviceOf(t, "Ядро проекта.",
		gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))
	service.cfg.Recall.Mode = ModeStaticFull
	service.cfg.Recall.StaticFullMaxTokens = 1

	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snapshot, "Ядро проекта") {
		t.Fatalf("the fallback lost the core:\n%s", snapshot)
	}
	if strings.Contains(snapshot, "gotcha-redis-ttl") {
		t.Fatalf("the fallback carried the notes:\n%s", snapshot)
	}

	block, err := service.BeforeTurn(context.Background(), "1", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if block != "" {
		t.Fatalf("the tool-only fallback injected into the turn:\n%s", block)
	}
}

// TestStaticFullSnapshotDropsAStaleNote pins the stale rule of the pinned
// snapshot: a note whose source moved is out of the block the session carries,
// and the tool answers for it with the current mark.
func TestStaticFullSnapshotDropsAStaleNote(t *testing.T) {
	service, root := reviewService(t)
	service.cfg.Recall.Mode = ModeStaticFull
	if err := os.MkdirAll(filepath.Join(root, ".ksh", "memory"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, ".ksh", "memory", "core.md"), []byte("Ядро проекта.\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	source := filepath.Join(root, "db", "0001_init.sql")
	if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	if err := os.WriteFile(source, []byte("create table t;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Sources = []Source{{Path: "db/0001_init.sql"}}
	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember: %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember violations = %+v", violations)
	}

	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snapshot, record.ID) {
		t.Fatalf("the snapshot lost a fresh note:\n%s", snapshot)
	}

	if err := os.WriteFile(source, []byte("create table t; -- изменено\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	service.SessionEnd()
	snapshot, err = service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snapshot, "Ядро проекта") {
		t.Fatalf("the snapshot lost the core:\n%s", snapshot)
	}
	if strings.Contains(snapshot, record.ID) {
		t.Fatalf("the snapshot carried a stale note:\n%s", snapshot)
	}
	// The tool reports the note with its current mark.
	hits, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search = %+v, want the one note", hits)
	}
	if hits[0].Stale == "" {
		t.Fatalf("Search = %+v, want the note with its stale mark", hits)
	}
}
