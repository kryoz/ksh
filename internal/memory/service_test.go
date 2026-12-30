package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// serviceOf builds the memory of a directory with the given records and core.
func serviceOf(t *testing.T, core string, records ...Record) (*Service, string) {
	t.Helper()

	root := t.TempDir()
	store := NewFileStore(root)
	if core != "" {
		if err := os.WriteFile(filepath.Join(root, "core.md"), []byte(core), 0o600); err != nil {
			t.Fatalf("writing the core: %v", err)
		}
	}
	for _, record := range records {
		if err := store.Put(TierNotes, record); err != nil {
			t.Fatalf("Put: %v", err)
		}
	}

	index, err := NewIndex(root)
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = index.Close() })

	cfg := DefaultConfig()
	cfg.Recall.Mode = ModeDelta
	service := NewService(cfg, store, index, NewGate(cfg.Gate, t.TempDir()), obs.NewCounters(), t.TempDir())

	if err := service.Reindex(context.Background()); err != nil {
		t.Fatalf("Reindex: %v", err)
	}

	return service, root
}

func TestServiceSearchFindsARecordByAnotherWordForm(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	hits, err := service.Search(context.Background(), "кеша", Filter{})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 || hits[0].Record.ID != "gotcha-redis-ttl" {
		t.Fatalf("Search returned %+v", hits)
	}
}

func TestServiceRecordReadsTheFileAndTheStaleReason(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if err := service.index.SetMarks(context.Background(), map[string]string{"gotcha-redis-ttl": "source changed"}); err != nil {
		t.Fatalf("SetMarks: %v", err)
	}

	view, err := service.Record(context.Background(), "gotcha-redis-ttl")
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if view.Record.Title != "Кеш Redis" {
		t.Errorf("record = %+v", view.Record)
	}
	if view.Stale != "source changed" {
		t.Errorf("stale = %q", view.Stale)
	}
	if view.Path != "notes/gotcha/gotcha-redis-ttl.md" {
		t.Errorf("path = %q", view.Path)
	}
}

func TestServiceRecordOfAMissingRecord(t *testing.T) {
	service, _ := serviceOf(t, "")

	if _, err := service.Record(context.Background(), "gotcha-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Record error = %v, want ErrNotFound", err)
	}
}

// TestServiceBeforeTurnCarriesTheRecords pins the read path: the block a turn
// carries names the records the query matched, and the core rides the session
// snapshot, not the block.
func TestServiceBeforeTurnCarriesTheRecords(t *testing.T) {
	service, _ := serviceOf(t, "Ядро проекта: не ломать публичный API.",
		gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	block, err := service.BeforeTurn(context.Background(), "1", "что с кешом Redis?")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if !strings.Contains(block, "gotcha-redis-ttl") {
		t.Errorf("the block lost the record:\n%s", block)
	}
	if strings.Contains(block, "Ядро проекта") {
		t.Errorf("the block carries the core the snapshot holds:\n%s", block)
	}
	if !strings.HasPrefix(block, openTag) {
		t.Errorf("the block is not wrapped:\n%s", block)
	}

	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snapshot, "Ядро проекта") {
		t.Errorf("the snapshot lost the core:\n%s", snapshot)
	}
}

func TestServiceBeforeTurnOfAQueryThatMatchesNothing(t *testing.T) {
	service, _ := serviceOf(t, "Ядро проекта.", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	block, err := service.BeforeTurn(context.Background(), "1", "совершенно другие слова")
	if err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	if block != "" {
		t.Errorf("a query that matches nothing produced %q", block)
	}

	snapshot, err := service.Snapshot(context.Background())
	if err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if !strings.Contains(snapshot, "Ядро проекта") {
		t.Errorf("the core is still owed to the session:\n%s", snapshot)
	}
}

// TestServiceBeforeTurnGoesOnAfterTheTimeout pins the bound: a memory that is
// slow costs the turn its block, not its answer.
func TestServiceBeforeTurnGoesOnAfterTheTimeout(t *testing.T) {
	root := t.TempDir()
	store := NewFileStore(root)
	index, err := NewIndex(root)
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = index.Close() })

	cfg := DefaultConfig()
	cfg.Recall.Mode = ModeDelta
	cfg.Recall.Timeout = time.Millisecond
	service := NewService(cfg, store, slowIndex{FTSIndex: index}, NewGate(cfg.Gate, t.TempDir()), obs.NewCounters(), t.TempDir())

	block, err := service.BeforeTurn(context.Background(), "1", "кеш")
	if err != nil {
		t.Fatalf("BeforeTurn error = %v, want the turn to go on", err)
	}
	if block != "" {
		t.Fatalf("a timed out recall produced %q", block)
	}
	if got := service.Stats().RecallsTimeout; got != 1 {
		t.Fatalf("timeouts = %d, want 1", got)
	}
}

// slowIndex is an index that never answers, so a test can watch the timeout.
type slowIndex struct {
	*FTSIndex
}

func (slowIndex) Search(context.Context, string, Filter, int) ([]Hit, error) {
	<-time.After(2 * time.Second)

	return nil, nil
}

func (slowIndex) Stale(context.Context, string) (string, error) { return "", nil }

func TestServiceStatsCountTheReads(t *testing.T) {
	service, _ := serviceOf(t, "Ядро проекта.", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if _, err := service.BeforeTurn(context.Background(), "1", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}
	stats := service.Stats()
	if stats.RecallsHit != 1 {
		t.Fatalf("stats = %+v, want one hit", stats)
	}
	if stats.RecallHits != 1 || stats.InjectedTokens == 0 {
		t.Fatalf("stats = %+v, want the size of the block reported", stats)
	}
}

func TestServiceReindexRestoresSearch(t *testing.T) {
	service, root := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if err := os.RemoveAll(filepath.Join(root, ".index")); err != nil {
		t.Fatalf("removing the index: %v", err)
	}
	if err := service.Reindex(context.Background()); err != nil {
		t.Fatalf("Reindex: %v", err)
	}

	hits, err := service.Search(context.Background(), "кеша", Filter{})
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search after a reindex returned %+v", hits)
	}
}

func TestServiceUnarchiveRestoresSearch(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	ctx := context.Background()
	if err := service.Archive(ctx, "gotcha-redis-ttl"); err != nil {
		t.Fatalf("Archive: %v", err)
	}
	if hits, err := service.Search(ctx, "кеша", Filter{}); err != nil || len(hits) != 0 {
		t.Fatalf("Search after archive = %+v, %v, want no hits", hits, err)
	}
	if err := service.Unarchive(ctx, "gotcha-redis-ttl"); err != nil {
		t.Fatalf("Unarchive: %v", err)
	}
	if err := service.Unarchive(ctx, "gotcha-redis-ttl"); err == nil {
		t.Fatal("Unarchive of a record already in notes succeeded, want a refusal")
	}
	hits, err := service.Search(ctx, "кеша", Filter{})
	if err != nil || len(hits) != 1 {
		t.Fatalf("Search after unarchive = %+v, %v, want one hit", hits, err)
	}
	view, err := service.Record(ctx, "gotcha-redis-ttl")
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	if view.Record.Status != StatusActive {
		t.Fatalf("status = %q, want active", view.Record.Status)
	}
	// The archive browser answers a query from the files, not from the index.
	if err := service.Archive(ctx, "gotcha-redis-ttl"); err != nil {
		t.Fatalf("Archive again: %v", err)
	}
	archived, err := service.Browse(ctx, "кеша", Filter{Tier: TierArchive}, 0)
	if err != nil || len(archived) != 1 {
		t.Fatalf("Browse archive by query = %+v, %v, want one hit", archived, err)
	}
}

func TestServiceSubscribeSeesWhatATurnCarried(t *testing.T) {
	service, _ := serviceOf(t, "", gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	stream := service.Subscribe(ctx)

	if _, err := service.BeforeTurn(ctx, "7", "кеш"); err != nil {
		t.Fatalf("BeforeTurn: %v", err)
	}

	select {
	case event := <-stream:
		if event.Kind != EventRecallInjected {
			t.Fatalf("event = %+v, want the injection of a turn", event)
		}
		if event.TurnID != "7" || len(event.Records) != 1 {
			t.Fatalf("event = %+v", event)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the subscriber saw nothing")
	}
}
