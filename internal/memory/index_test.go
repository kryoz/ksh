package memory

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func indexed(t *testing.T, records ...Record) (*FTSIndex, string) {
	t.Helper()

	root := t.TempDir()
	store := NewFileStore(root)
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

	stored, err := store.List(Filter{Tier: TierNotes})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if err := index.Rebuild(context.Background(), stored); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	return index, root
}

// openRaw opens the index file behind the harness, for a test that has to
// rewrite a row the exported surface cannot reach.
func openRaw(root string) (*sql.DB, error) {
	return sql.Open(sqliteDriver, filepath.Join(root, ".index", "memory.db"))
}
func gotcha(id, title, claim string) Record {
	return Record{
		ID:      id,
		Title:   title,
		Claim:   claim,
		Impact:  "Проверить перед правкой.",
		Type:    TypeGotcha,
		Status:  StatusActive,
		Origin:  OriginUser,
		Created: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Updated: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
	}
}

func TestSearchFindsARecordByAnotherWordForm(t *testing.T) {
	index, _ := indexed(t,
		gotcha("gotcha-redis-ttl", "Кеш Redis живёт меньше", "Записи кеша Redis истекают раньше, чем кажется."),
		gotcha("gotcha-migrations", "Миграции накатываются молча", "Применённые миграции не печатают отчёт."),
	)

	hits, err := index.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) == 0 || hits[0].Record.ID != "gotcha-redis-ttl" {
		t.Fatalf("Search returned %+v", hits)
	}

	hits, err = index.Search(context.Background(), "миграции", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) == 0 || hits[0].Record.ID != "gotcha-migrations" {
		t.Fatalf("Search returned %+v", hits)
	}
}

func TestSearchKeepsTheWholeRecord(t *testing.T) {
	index, _ := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	hits, err := index.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search returned %d hits", len(hits))
	}
	if hits[0].Record.Title != "Кеш Redis" || hits[0].Record.Impact == "" {
		t.Errorf("hit lost the record: %+v", hits[0].Record)
	}
}

func TestSearchSkipsAnArchivedRecord(t *testing.T) {
	record := gotcha("gotcha-old", "Старая запись", "Текст.")
	record.Status = StatusArchived

	index, _ := indexed(t, record)

	hits, err := index.Search(context.Background(), "запись", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Search returned %+v", hits)
	}
}

func TestSearchOfAnEmptyQueryFindsNothing(t *testing.T) {
	index, _ := indexed(t, gotcha("gotcha-old", "Запись", "Текст."))

	hits, err := index.Search(context.Background(), "   ", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Search returned %+v", hits)
	}
}

func TestSetStaleMarksAHit(t *testing.T) {
	index, _ := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if err := index.SetMarks(context.Background(), map[string]string{"gotcha-redis-ttl": "source changed"}); err != nil {
		t.Fatalf("SetMarks: %v", err)
	}

	hits, err := index.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 || hits[0].Stale != "source changed" {
		t.Fatalf("Search returned %+v", hits)
	}
}

func TestUpsertReplacesARow(t *testing.T) {
	index, _ := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	updated := gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают после 60 секунд.")
	updated.Updated = time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)
	if err := index.Upsert(context.Background(), updated); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	hits, err := index.Search(context.Background(), "60", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search returned %+v", hits)
	}

	hits, err = index.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("the old row survived: %+v", hits)
	}
}

// TestRebuildRestoresSearchIsTheFirstAcceptanceCriterion: the index is derived,
// so deleting it and rebuilding loses nothing.
func TestRebuildRestoresSearch(t *testing.T) {
	_, root := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))

	if err := os.RemoveAll(filepath.Join(root, ".index")); err != nil {
		t.Fatalf("removing the index: %v", err)
	}

	fresh, err := NewIndex(root)
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = fresh.Close() })

	hits, err := fresh.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("a rebuilt index still holds %+v", hits)
	}

	store := NewFileStore(root)
	stored, err := store.List(Filter{Tier: TierNotes})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if err := fresh.Rebuild(context.Background(), stored); err != nil {
		t.Fatalf("Rebuild: %v", err)
	}

	hits, err = fresh.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search after a rebuild returned %+v", hits)
	}
}

func TestAnalyzerVersionChangeAsksForARebuild(t *testing.T) {
	index, root := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))
	if err := index.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// A row written by another analyzer is not comparable with a new query, so
	// the index says so instead of returning nothing and looking empty.
	db, err := openRaw(root)
	if err != nil {
		t.Fatalf("opening the index file: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE meta SET value = '0' WHERE key = 'analyzer'`); err != nil {
		t.Fatalf("rewriting the analyzer version: %v", err)
	}

	fresh, err := NewIndex(root)
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	if !fresh.NeedsRebuild() {
		t.Fatal("an index of another analyzer does not ask for a rebuild")
	}
}

// TestSchemaChangeLeavesAWorkingIndex pins the recovery: a dropped layout is
// rebuilt with the same statements, so an index of another schema accepts a
// rebuild instead of refusing every write with "no such table".
func TestSchemaChangeLeavesAWorkingIndex(t *testing.T) {
	index, root := indexed(t, gotcha("gotcha-redis-ttl", "Кеш Redis", "Записи кеша истекают."))
	if err := index.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	db, err := openRaw(root)
	if err != nil {
		t.Fatalf("opening the index file: %v", err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`UPDATE meta SET value = '0' WHERE key = 'schema'`); err != nil {
		t.Fatalf("rewriting the schema version: %v", err)
	}

	fresh, err := NewIndex(root)
	if err != nil {
		t.Fatalf("NewIndex: %v", err)
	}
	t.Cleanup(func() { _ = fresh.Close() })

	store := NewFileStore(root)
	stored, err := store.List(Filter{Tier: TierNotes})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if err := fresh.Rebuild(context.Background(), stored); err != nil {
		t.Fatalf("Rebuild after a schema change: %v", err)
	}

	hits, err := fresh.Search(context.Background(), "кеша", Filter{}, 8)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search after a schema change returned %+v", hits)
	}
}

// TestSearchAppliesTheTypeFilterInsideTheLimit pins the filter: a type is a
// condition of the query and not a cut of the answer, so records of another
// type that rank higher do not spend the limit.
func TestSearchAppliesTheTypeFilterInsideTheLimit(t *testing.T) {
	index, _ := indexed(t,
		gotcha("gotcha-a", "Кеш Redis один", "Записи кеша истекают."),
		gotcha("gotcha-b", "Кеш Redis два", "Записи кеша истекают."),
		gotcha("gotcha-c", "Кеш Redis три", "Записи кеша истекают."),
	)

	decision := gotcha("decision-cache", "Кеш Redis решён", "Записи кеша истекают.")
	decision.Type = TypeDecision
	if err := index.Upsert(context.Background(), decision); err != nil {
		t.Fatalf("Upsert: %v", err)
	}

	hits, err := index.Search(context.Background(), "кеша", Filter{Type: TypeDecision}, 1)
	if err != nil {
		t.Fatalf("Search: %v", err)
	}
	if len(hits) != 1 || hits[0].Record.ID != "decision-cache" {
		t.Fatalf("Search returned %+v, want the one decision", hits)
	}
}
