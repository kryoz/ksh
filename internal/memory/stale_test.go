package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStaleReason pins the rule that turns a source into a mark: a path that is
// gone is missing, a path whose content moved is changed, and a source written
// without a hash has no baseline and can only go stale by disappearing.
func TestStaleReason(t *testing.T) {
	tests := []struct {
		name   string
		record Record
		hashes map[string]string
		want   string
	}{
		{
			name:   "a record without sources is never stale",
			record: Record{ID: "decision-a"},
			hashes: map[string]string{},
			want:   "",
		},
		{
			name:   "the source still matches",
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			hashes: map[string]string{"db/migrations": "abc"},
			want:   "",
		},
		{
			name:   "the source changed",
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			hashes: map[string]string{"db/migrations": "def"},
			want:   StaleSourceChanged,
		},
		{
			name:   "the source is gone",
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			hashes: map[string]string{"db/migrations": ""},
			want:   StaleSourceMissing,
		},
		{
			name:   "a source without a hash has no baseline",
			record: Record{ID: "pointer-a", Sources: []Source{{Path: "internal/db"}}},
			hashes: map[string]string{"internal/db": "abc"},
			want:   "",
		},
		{
			name:   "a source without a hash still goes stale when it is gone",
			record: Record{ID: "pointer-a", Sources: []Source{{Path: "internal/db"}}},
			hashes: map[string]string{"internal/db": ""},
			want:   StaleSourceMissing,
		},
		{
			name: "one changed source out of three is enough",
			record: Record{ID: "convention-a", Sources: []Source{
				{Path: "a", Hash: "1"},
				{Path: "b", Hash: "2"},
				{Path: "c", Hash: "3"},
			}},
			hashes: map[string]string{"a": "1", "b": "moved", "c": "3"},
			want:   StaleSourceChanged,
		},
		{
			name: "a missing source outranks a changed one",
			record: Record{ID: "convention-a", Sources: []Source{
				{Path: "a", Hash: "1"},
				{Path: "b", Hash: "2"},
			}},
			hashes: map[string]string{"a": "moved", "b": ""},
			want:   StaleSourceMissing,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := staleReason(test.record, test.hashes); got != test.want {
				t.Fatalf("staleReason() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestRecallMarksARecordWhoseSourceChanged is the acceptance criterion of the
// stage: a source file that moved gives the record a mark at the next recall,
// and the record file itself is not touched.
func TestRecallMarksARecordWhoseSourceChanged(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "db", "migrations", "0001_init.sql")
	if err := os.MkdirAll(filepath.Dir(source), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(source, []byte("create table t;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	proposal := goodProposal()
	proposal.Sources = []Source{{Path: "db/migrations/0001_init.sql"}}

	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	injection, err := service.BeforeTurn(context.Background(), "turn-1", "миграции")
	if err != nil {
		t.Fatalf("BeforeTurn() error = %v", err)
	}
	if strings.Contains(injection, StaleSourceChanged) {
		t.Fatalf("the first recall marked a record whose source still matches:\n%s", injection)
	}

	written := record.Sources[0].Hash
	if written == "" {
		t.Fatal("Remember() wrote a source without a hash")
	}

	if err := os.WriteFile(source, []byte("create table t; -- изменено\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	injection, err = service.BeforeTurn(context.Background(), "turn-2", "миграции")
	if err != nil {
		t.Fatalf("BeforeTurn() error = %v", err)
	}
	if !strings.Contains(injection, StaleSourceChanged) {
		t.Fatalf("the recall after the source moved carries no mark:\n%s", injection)
	}

	reason, err := service.index.Stale(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Stale() error = %v", err)
	}
	if reason != StaleSourceChanged {
		t.Fatalf("Stale() = %q, want %q", reason, StaleSourceChanged)
	}

	// The mark is a mark of the index: the record file keeps the hash it was
	// written with, so git stays quiet about a source that moved.
	again, err := service.store.Get(record.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if again.Sources[0].Hash != written {
		t.Fatalf("Get() source hash = %q, want the %q the record was written with",
			again.Sources[0].Hash, written)
	}

	// A source that comes back to its hash clears the mark: a record a human
	// re-verified is not stale.
	if err := os.WriteFile(source, []byte("create table t;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := service.BeforeTurn(context.Background(), "turn-3", "миграции"); err != nil {
		t.Fatalf("BeforeTurn() error = %v", err)
	}
	reason, err = service.index.Stale(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Stale() error = %v", err)
	}
	if reason != "" {
		t.Fatalf("Stale() = %q after the source came back, want it cleared", reason)
	}
}

// TestStaleListsTheRecordsThatNoLongerMatch is the review list: every active
// note whose source moved, with the reason a human acts on.
func TestStaleListsTheRecordsThatNoLongerMatch(t *testing.T) {
	service, root := reviewService(t)

	kept := filepath.Join(root, "kept.sql")
	gone := filepath.Join(root, "gone.sql")
	for _, path := range []string{kept, gone} {
		if err := os.WriteFile(path, []byte("select 1;\n"), 0o600); err != nil {
			t.Fatalf("WriteFile() error = %v", err)
		}
	}

	stable := goodProposal()
	stable.Key = "stable"
	stable.Sources = []Source{{Path: "kept.sql"}}
	if _, violations, err := service.Remember(context.Background(), stable); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	moved := goodProposal()
	moved.Key = "moved"
	moved.Sources = []Source{{Path: "gone.sql"}}
	if _, violations, err := service.Remember(context.Background(), moved); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	if err := os.WriteFile(kept, []byte("select 2;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}

	stale, err := service.Stale(context.Background())
	if err != nil {
		t.Fatalf("Stale() error = %v", err)
	}
	if len(stale) != 2 {
		t.Fatalf("Stale() = %+v, want two records", stale)
	}

	reasons := map[string]string{}
	for _, item := range stale {
		reasons[item.Record.ID] = item.Reason
	}
	if reasons["decision-moved"] != StaleSourceMissing {
		t.Fatalf("Stale() reason of the removed source = %q, want %q",
			reasons["decision-moved"], StaleSourceMissing)
	}
	if reasons["decision-stable"] != StaleSourceChanged {
		t.Fatalf("Stale() reason of the changed source = %q, want %q",
			reasons["decision-stable"], StaleSourceChanged)
	}
}

// TestCheckReportsAMarkItDidNotJustMake pins the read: a record that is already
// marked stays reported. A check that answered only about the marks it made
// would let a second screen, or the next turn, see a stale record as fresh.
func TestCheckReportsAMarkItDidNotJustMake(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "kept.sql")
	if err := os.WriteFile(source, []byte("select 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	proposal := goodProposal()
	proposal.Sources = []Source{{Path: "kept.sql"}}
	if _, violations, err := service.Remember(context.Background(), proposal); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	if err := os.Remove(source); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}

	for pass := range 2 {
		stale, err := service.Stale(context.Background())
		if err != nil {
			t.Fatalf("Stale() on pass %d error = %v", pass, err)
		}
		if len(stale) != 1 {
			t.Fatalf("Stale() on pass %d = %+v, want the one record", pass, stale)
		}
		if stale[0].Reason != StaleSourceMissing {
			t.Fatalf("Stale() on pass %d reason = %q, want %q",
				pass, stale[0].Reason, StaleSourceMissing)
		}
	}
}

// TestADirectorySourceDoesNotBreakTheCheck pins the rule for a source that has
// no content to hash: a directory is a source without a baseline, so it can
// only go stale by disappearing, and it must not abort the check for the other
// records of the same run.
func TestADirectorySourceDoesNotBreakTheCheck(t *testing.T) {
	service, root := reviewService(t)

	if err := os.MkdirAll(filepath.Join(root, "db", "migrations"), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "kept.sql"), []byte("select 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	directory := goodProposal()
	directory.Key = "directory"
	directory.Sources = []Source{{Path: "db/migrations"}}
	if _, violations, err := service.Remember(context.Background(), directory); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	file := goodProposal()
	file.Key = "file"
	file.Sources = []Source{{Path: "kept.sql"}}
	if _, violations, err := service.Remember(context.Background(), file); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	// The directory exists and the file moved: only the file is stale, and the
	// directory did not stop the check from saying so.
	if err := os.WriteFile(filepath.Join(root, "kept.sql"), []byte("select 2;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	stale, err := service.Stale(context.Background())
	if err != nil {
		t.Fatalf("Stale() error = %v", err)
	}
	if len(stale) != 1 || stale[0].Record.ID != "decision-file" {
		t.Fatalf("Stale() = %+v, want the record with the changed file", stale)
	}
	if stale[0].Reason != StaleSourceChanged {
		t.Fatalf("Stale() reason = %q, want %q", stale[0].Reason, StaleSourceChanged)
	}
}
