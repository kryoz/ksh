package memory

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func sample() Record {
	return Record{
		ID:      "decision-migrations-immutable",
		Title:   "Применённые миграции не редактируем",
		Claim:   "Применённые миграции неизменяемы.",
		Why:     "На окружениях они уже накатаны, правка расходится с реальной схемой.",
		Impact:  "Агент создаёт новую миграцию вместо правки старой.",
		Type:    TypeDecision,
		Status:  StatusActive,
		Origin:  OriginAgent,
		Body:    "Смотреть db/migrations.",
		Sources: []Source{{Path: "db/migrations", Hash: "abc"}},
		Created: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
		Updated: time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC),
	}
}

func TestRecordRoundTrip(t *testing.T) {
	want := sample()

	data, err := Render(want)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	got, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}

	if got.ID != want.ID || got.Type != want.Type || got.Status != want.Status || got.Origin != want.Origin {
		t.Errorf("identity lost: %+v", got)
	}
	if got.Title != want.Title || got.Claim != want.Claim || got.Why != want.Why || got.Impact != want.Impact {
		t.Errorf("text lost: %+v", got)
	}
	if got.Body != want.Body {
		t.Errorf("body = %q, want %q", got.Body, want.Body)
	}
	// A source carries a slice of witnesses, so the struct does not compare
	// with ==: the fields do, the witnesses as a set.
	if len(got.Sources) != 1 ||
		got.Sources[0].Path != want.Sources[0].Path ||
		got.Sources[0].Hash != want.Sources[0].Hash ||
		got.Sources[0].Blob != want.Sources[0].Blob ||
		!slices.Equal(got.Sources[0].Witness, want.Sources[0].Witness) {
		t.Errorf("sources = %+v", got.Sources)
	}
	if !got.Created.Equal(want.Created) || !got.Updated.Equal(want.Updated) {
		t.Errorf("dates = %v, %v", got.Created, got.Updated)
	}
}

func TestRenderIsStable(t *testing.T) {
	record := sample()

	first, err := Render(record)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	second, err := Render(record)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	if string(first) != string(second) {
		t.Errorf("two renders of one record differ:\n%s\n%s", first, second)
	}
}

func TestValidateRefusesWhatCannotBeFiled(t *testing.T) {
	cases := map[string]func(Record) Record{
		"no identifier":   func(r Record) Record { r.ID = ""; return r },
		"traversing":      func(r Record) Record { r.ID = "decision-../../etc/passwd"; return r },
		"unknown type":    func(r Record) Record { r.Type = "note"; return r },
		"type off the id": func(r Record) Record { r.Type = TypeGotcha; return r },
		"unknown status":  func(r Record) Record { r.Status = "stale"; return r },
		"unknown origin":  func(r Record) Record { r.Origin = "robot"; return r },
		"source without path": func(r Record) Record {
			r.Sources = []Source{{Hash: "abc"}}
			return r
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			record := mutate(sample())
			if err := record.Validate(); err == nil {
				t.Fatalf("Validate accepted %+v", record)
			}
		})
	}
}

func TestStorePutGetListMove(t *testing.T) {
	root := t.TempDir()
	store := NewFileStore(root)
	record := sample()

	if err := store.Put(TierNotes, record); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got, err := store.Get(record.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != record.Title {
		t.Errorf("Get returned %+v", got)
	}

	path := filepath.Join(root, "notes", "decision", record.ID+".md")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("file mode = %o, want 600", perm)
	}

	records, err := store.List(Filter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("List returned %d records", len(records))
	}

	if err := store.Move(record.ID, TierArchive); err != nil {
		t.Fatalf("Move: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the old file is still there: %v", err)
	}
	moved, err := store.Get(record.ID)
	if err != nil {
		t.Fatalf("Get after Move: %v", err)
	}
	if moved.ID != record.ID {
		t.Errorf("moved record = %+v", moved)
	}
}

func TestStoreGetRefusesAMissingRecord(t *testing.T) {
	store := NewFileStore(t.TempDir())

	if _, err := store.Get("decision-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get error = %v, want ErrNotFound", err)
	}
}

func TestStoreCoreIsEmptyWhenAbsent(t *testing.T) {
	store := NewFileStore(t.TempDir())

	text, err := store.Core()
	if err != nil {
		t.Fatalf("Core: %v", err)
	}
	if text != "" {
		t.Fatalf("Core = %q, want empty", text)
	}
}

func TestStoreRefusesAnIdentifierThatIsNotASlug(t *testing.T) {
	store := NewFileStore(t.TempDir())

	record := sample()
	record.ID = "decision-../escape"
	record.Type = TypeDecision
	if err := store.Put(TierNotes, record); err == nil {
		t.Fatal("Put accepted an identifier that leaves the root")
	}
}

// TestStoreMoveBackToNotesLeavesOneCopy pins the order of a move: the file is
// located before the new one is written, so a move from archive to notes cannot
// leave the old copy behind next to the new one.
func TestStoreMoveBackToNotesLeavesOneCopy(t *testing.T) {
	root := t.TempDir()
	store := NewFileStore(root)
	record := sample()

	if err := store.Put(TierNotes, record); err != nil {
		t.Fatalf("Put: %v", err)
	}
	if err := store.Move(record.ID, TierArchive); err != nil {
		t.Fatalf("Move to archive: %v", err)
	}
	if err := store.Move(record.ID, TierNotes); err != nil {
		t.Fatalf("Move back to notes: %v", err)
	}

	records, err := store.List(Filter{})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(records) != 1 {
		t.Fatalf("List returned %d records, want one: the move left a copy", len(records))
	}

	tier, err := store.Tier(record.ID)
	if err != nil {
		t.Fatalf("Tier: %v", err)
	}
	if tier != TierNotes {
		t.Fatalf("Tier = %q, want notes", tier)
	}
}

func TestStoreTierOfAnAbsentRecord(t *testing.T) {
	store := NewFileStore(t.TempDir())

	if _, err := store.Tier("decision-nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Tier error = %v, want ErrNotFound", err)
	}
}

func TestRecordPathFollowsTheTier(t *testing.T) {
	record := sample()
	cases := map[Tier]string{
		TierNotes:   "notes/decision/" + record.ID + ".md",
		TierInbox:   "inbox/" + record.ID + ".md",
		TierArchive: "archive/" + record.ID + ".md",
	}
	for tier, want := range cases {
		if got := RecordPath(tier, record); got != want {
			t.Errorf("RecordPath(%q) = %q, want %q", tier, got, want)
		}
	}
}
