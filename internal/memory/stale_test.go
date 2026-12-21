package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// viewOf is a check that already read everything: a test names what the disk
// and the commit carry per path, and the reason reads it.
func viewOf(views map[string]sourceView) func(string) (sourceView, error) {
	return func(path string) (sourceView, error) {
		return views[path], nil
	}
}

// TestStaleReason pins the rule that turns a source into a mark. On the
// working copy a path that is gone is missing and a path whose content moved
// is changed. On the commit the tree decides first: an edit nobody committed
// yet does not mark a record, and a source written before the baseline keeps
// the comparison of the working copy.
func TestStaleReason(t *testing.T) {
	tests := []struct {
		name   string
		kind   string
		record Record
		views  map[string]sourceView
		want   string
	}{
		{
			name:   "a record without sources is never stale",
			kind:   BaselineDisk,
			record: Record{ID: "decision-a"},
			views:  map[string]sourceView{},
			want:   "",
		},
		{
			name:   "the source still matches",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			views:  map[string]sourceView{"db/migrations": {disk: "abc"}},
			want:   "",
		},
		{
			name:   "the source changed",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			views:  map[string]sourceView{"db/migrations": {disk: "def"}},
			want:   StaleSourceChanged + ": db/migrations",
		},
		{
			name:   "the source is gone",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			views:  map[string]sourceView{"db/migrations": {}},
			want:   StaleSourceMissing + ": db/migrations",
		},
		{
			name:   "a source without a hash has no baseline",
			kind:   BaselineDisk,
			record: Record{ID: "pointer-a", Sources: []Source{{Path: "internal/db"}}},
			views:  map[string]sourceView{"internal/db": {disk: "abc"}},
			want:   "",
		},
		{
			name:   "a source without a hash still goes stale when it is gone",
			kind:   BaselineDisk,
			record: Record{ID: "pointer-a", Sources: []Source{{Path: "internal/db"}}},
			views:  map[string]sourceView{"internal/db": {}},
			want:   StaleSourceMissing + ": internal/db",
		},
		{
			name: "one changed source out of three is enough",
			kind: BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{
				{Path: "a", Hash: "1"},
				{Path: "b", Hash: "2"},
				{Path: "c", Hash: "3"},
			}},
			views: map[string]sourceView{
				"a": {disk: "1"},
				"b": {disk: "moved"},
				"c": {disk: "3"},
			},
			want: StaleSourceChanged + ": b",
		},
		{
			name: "a missing source outranks a changed one",
			kind: BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{
				{Path: "a", Hash: "1"},
				{Path: "b", Hash: "2"},
			}},
			views: map[string]sourceView{
				"a": {disk: "moved"},
				"b": {},
			},
			want: StaleSourceMissing + ": b",
		},
		{
			name:   "an edit nobody committed yet does not mark a record",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc", Blob: "b1"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b1", disk: "changed"}},
			want:   "",
		},
		{
			name:   "a committed edit marks the record",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc", Blob: "b1"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b2", disk: "b2"}},
			want:   StaleSourceChanged + ": db/migrations",
		},
		{
			name:   "a commit that carries the content the record stands on does not mark it",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc", Blob: "b1"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b2", disk: "abc"}},
			want:   "",
		},
		{
			name:   "a commit that moved the tree and the content marks the record",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc", Blob: "b1"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b2", disk: "def"}},
			want:   StaleSourceChanged + ": db/migrations",
		},
		{
			name:   "a source without a content hash trusts the tree alone",
			kind:   BaselineCommit,
			record: Record{ID: "pointer-a", Sources: []Source{{Path: "internal/db", Blob: "b1"}}},
			views:  map[string]sourceView{"internal/db": {committed: "b2", disk: "def"}},
			want:   StaleSourceChanged + ": internal/db",
		},
		{
			name:   "a working copy deletion of a committed source does not mark it",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc", Blob: "b1"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b1"}},
			want:   "",
		},
		{
			name:   "a source written before the baseline keeps the comparison of the working copy",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			views:  map[string]sourceView{"db/migrations": {committed: "b1", disk: "changed"}},
			want:   StaleSourceChanged + ": db/migrations",
		},
		{
			name:   "a source of the working copy compares the disk on the commit too",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "draft.md", Hash: "abc"}}},
			views:  map[string]sourceView{"draft.md": {disk: "changed"}},
			want:   StaleSourceChanged + ": draft.md",
		},
		{
			name:   "a decision never goes stale by its sources",
			kind:   BaselineDisk,
			record: Record{ID: "decision-a", Type: TypeDecision, Sources: []Source{{Path: "db/migrations", Hash: "abc"}}},
			views:  map[string]sourceView{"db/migrations": {disk: "changed"}},
			want:   "",
		},
		{
			name:   "a witness the content lost refutes the record",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Witness: []string{"Alpha", "Gone"}}}},
			views:  map[string]sourceView{"kept.sql": {disk: "changed", content: []byte("func Alpha() {}")}},
			want:   StaleWitnessGone + ": kept.sql (Gone)",
		},
		{
			name:   "a witness dies with a committed change too",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Blob: "b1", Witness: []string{"Alpha"}}}},
			views:  map[string]sourceView{"kept.sql": {committed: "b2", disk: "b2", content: []byte("select 2;")}},
			want:   StaleWitnessGone + ": kept.sql (Alpha)",
		},
		{
			name:   "live witnesses let a moved file stand as quietly changed",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Witness: []string{"Alpha"}}}},
			views:  map[string]sourceView{"kept.sql": {disk: "changed", content: []byte("select 2; -- Alpha")}},
			want:   StaleSourceChanged + ": kept.sql",
		},
		{
			name:   "a source that comes back to its hash clears the mark even with witnesses",
			kind:   BaselineDisk,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Witness: []string{"Alpha"}}}},
			views:  map[string]sourceView{"kept.sql": {disk: "abc", content: []byte("select 1; -- Alpha")}},
			want:   "",
		},
		{
			name:   "the content the record was written against needs no witnesses",
			kind:   BaselineCommit,
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Blob: "b1", Witness: []string{"Alpha"}}}},
			views:  map[string]sourceView{"kept.sql": {committed: "b1"}},
			want:   "",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := staleReason(test.record, test.kind, viewOf(test.views))
			if err != nil {
				t.Fatalf("staleReason() error = %v", err)
			}
			if got != test.want {
				t.Fatalf("staleReason() = %q, want %q", got, test.want)
			}
			if class := StaleClass(got); class != StaleClass(test.want) {
				t.Fatalf("StaleClass() = %q, want %q", class, StaleClass(test.want))
			}
		})
	}
}

// TestSettleable pins the rule that lets a check settle a mark without a human:
// the quiet class, and every source it names carried by the commit baseline
// with a witness that lives. Everything else waits for a human.
func TestSettleable(t *testing.T) {
	loud := []Source{{Path: "kept.sql", Hash: "abc", Blob: "b1", Witness: []string{"Alpha"}}}

	tests := []struct {
		name   string
		record Record
		reason string
		want   bool
	}{
		{
			name:   "a quiet change of a witnessed committed source is settled",
			record: Record{ID: "convention-a", Sources: loud},
			reason: StaleSourceChanged + ": kept.sql",
			want:   true,
		},
		{
			name:   "a source without a witness has no evidence",
			record: Record{ID: "convention-a", Sources: []Source{{Path: "kept.sql", Hash: "abc", Blob: "b1"}}},
			reason: StaleSourceChanged + ": kept.sql",
			want:   false,
		},
		{
			name:   "a source the tree does not carry is not settled",
			record: Record{ID: "convention-a", Sources: []Source{{Path: "draft.md", Hash: "abc", Witness: []string{"Alpha"}}}},
			reason: StaleSourceChanged + ": draft.md",
			want:   false,
		},
		{
			name: "one source without evidence refuses the whole record",
			record: Record{ID: "convention-a", Sources: []Source{
				{Path: "kept.sql", Hash: "abc", Blob: "b1", Witness: []string{"Alpha"}},
				{Path: "draft.md", Hash: "abc"},
			}},
			reason: StaleSourceChanged + ": draft.md, kept.sql",
			want:   false,
		},
		{
			name:   "a dead witness is a human decision",
			record: Record{ID: "convention-a", Sources: loud},
			reason: StaleWitnessGone + ": kept.sql (Alpha)",
			want:   false,
		},
		{
			name:   "a gone source is a human decision",
			record: Record{ID: "convention-a", Sources: loud},
			reason: StaleSourceMissing + ": kept.sql",
			want:   false,
		},
		{
			name:   "a mark that names no source is not settled",
			record: Record{ID: "convention-a", Sources: loud},
			reason: StaleSourceChanged,
			want:   false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := settleable(test.record, test.reason); got != test.want {
				t.Fatalf("settleable() = %v, want %v", got, test.want)
			}
		})
	}
}

// TestStaleLineCompactsSeveralSources pins the line of a recall. A changed
// source is quiet: the class is all a turn needs, the paths wait on the
// review screen. A source that is gone or a witness that died is loud: the
// model acts on the name, so the line carries it in full.
func TestStaleLineCompactsSeveralSources(t *testing.T) {
	tests := []struct {
		reason string
		want   string
	}{
		{reason: StaleSourceChanged, want: StaleSourceChanged},
		{reason: StaleSourceChanged + ": a", want: StaleSourceChanged},
		{reason: StaleSourceChanged + ": a, b, c", want: StaleSourceChanged},
		{reason: StaleSourceMissing + ": b", want: StaleSourceMissing + ": b"},
		{reason: StaleWitnessGone + ": kept.sql (Alpha)", want: StaleWitnessGone + ": kept.sql (Alpha)"},
	}

	for _, test := range tests {
		if got := staleLine(test.reason); got != test.want {
			t.Fatalf("staleLine(%q) = %q, want %q", test.reason, got, test.want)
		}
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
	proposal.Type = TypeConvention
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
	if want := StaleSourceChanged + ": db/migrations/0001_init.sql"; reason != want {
		t.Fatalf("Stale() = %q, want %q", reason, want)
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
	stable.Type = TypeConvention
	stable.Key = "stable"
	stable.Sources = []Source{{Path: "kept.sql"}}
	if _, violations, err := service.Remember(context.Background(), stable); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	moved := goodProposal()
	moved.Type = TypeConvention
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
	if want := StaleSourceMissing + ": gone.sql"; reasons["convention-moved"] != want {
		t.Fatalf("Stale() reason of the removed source = %q, want %q",
			reasons["convention-moved"], want)
	}
	if want := StaleSourceChanged + ": kept.sql"; reasons["convention-stable"] != want {
		t.Fatalf("Stale() reason of the changed source = %q, want %q",
			reasons["convention-stable"], want)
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
	proposal.Type = TypeConvention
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
		if want := StaleSourceMissing + ": kept.sql"; stale[0].Reason != want {
			t.Fatalf("Stale() on pass %d reason = %q, want %q",
				pass, stale[0].Reason, want)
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
	directory.Type = TypeConvention
	directory.Key = "directory"
	directory.Sources = []Source{{Path: "db/migrations"}}
	if _, violations, err := service.Remember(context.Background(), directory); err != nil {
		t.Fatalf("Remember() error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	file := goodProposal()
	file.Type = TypeConvention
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
	if len(stale) != 1 || stale[0].Record.ID != "convention-file" {
		t.Fatalf("Stale() = %+v, want the record with the changed file", stale)
	}
	if want := StaleSourceChanged + ": kept.sql"; stale[0].Reason != want {
		t.Fatalf("Stale() reason = %q, want %q", stale[0].Reason, want)
	}
}

// TestConfirmRefreshesTheSourceHashes pins the review decision a stale record
// gets: the human read the code, the record stands, and the mark goes away at
// its cause - the file of the record carries the hash of the source as it is now.
func TestConfirmRefreshesTheSourceHashes(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "kept.sql")
	if err := os.WriteFile(source, []byte("select 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Sources = []Source{{Path: "kept.sql"}}
	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	if err := os.WriteFile(source, []byte("select 2;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if _, err := service.Stale(context.Background()); err != nil {
		t.Fatalf("Stale() error = %v", err)
	}

	if _, err := service.Confirm(context.Background(), record.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}

	view, err := service.Record(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if view.Stale != "" {
		t.Fatalf("Record() stale = %q after a confirm, want it cleared", view.Stale)
	}
	want, err := HashFile(source)
	if err != nil {
		t.Fatalf("HashFile() error = %v", err)
	}
	if len(view.Record.Sources) != 1 || view.Record.Sources[0].Hash != want {
		t.Fatalf("the record carries sources %+v, want the hash of the source %q",
			view.Record.Sources, want)
	}
}

// TestConfirmAutoWaitsForACommitBaseline pins the boundary of the rule: a
// project without a commit compares the working copy, where every edit is a
// change, so the rule settles nothing and the mark waits for a human.
func TestConfirmAutoWaitsForACommitBaseline(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 1;\n")
	record := rememberWitness(t, service, "alpha", "kept.sql", "Правки идут через `Alpha`.")

	writeFile(t, source, "-- Alpha\nselect 2;\n")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q on a working copy edit, want %q", reasonOf(t, service, record.ID), want)
	}

	confirmed, err := service.ConfirmAuto(context.Background())
	if err != nil {
		t.Fatalf("ConfirmAuto() error = %v", err)
	}
	if len(confirmed) != 0 {
		t.Fatalf("ConfirmAuto() = %q without a commit baseline, want none", confirmed)
	}
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the rule ran, want the mark %q", reasonOf(t, service, record.ID), want)
	}
}

// TestConfirmRefusesAGoneSource pins the limit of a confirm: a source that is
// gone has no hash to write, so the record is refused and left exactly as it was
// for the human to rewrite.
func TestConfirmRefusesAGoneSource(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "gone.sql")
	if err := os.WriteFile(source, []byte("select 1;\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Sources = []Source{{Path: "gone.sql"}}
	record, _, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	stored, err := service.Record(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}

	if err := os.Remove(source); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if _, err := service.Confirm(context.Background(), record.ID); err == nil {
		t.Fatal("Confirm() = nil, want a refusal: a gone source has no hash to write")
	}

	after, err := service.Record(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if after.Record.Sources[0].Hash != stored.Record.Sources[0].Hash {
		t.Fatalf("Confirm() rewrote the source hash: %q, want it kept at %q",
			after.Record.Sources[0].Hash, stored.Record.Sources[0].Hash)
	}
}

// TestRewriteEditsAStoredRecord pins the rewrite a review screen sends: the text
// changes, the identifier stays, and the record is the one the store answers.
func TestRewriteEditsAStoredRecord(t *testing.T) {
	service, _ := reviewService(t)

	record, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}

	updated, violations, err := service.Rewrite(context.Background(), record.ID, Edits{
		Claim:  "Миграции пишутся один раз.",
		Impact: "Агент создаёт новую миграцию, а не правит файл.",
	})
	if err != nil {
		t.Fatalf("Rewrite() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Rewrite() violations = %+v, want none", violations)
	}
	if updated.ID != record.ID || updated.Claim != "Миграции пишутся один раз." {
		t.Fatalf("Rewrite() = %+v, want the same identifier with the new claim", updated)
	}

	view, err := service.Record(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if view.Record.Claim != "Миграции пишутся один раз." {
		t.Fatalf("the store answers claim %q, want the rewritten one", view.Record.Claim)
	}
}
