package memory

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gitProject turns the root of a review service into a repository with one
// commit, so the commit baseline has a tree to compare with. A machine
// without git skips the whole set: the working copy baseline has its own
// tests, and it is what this project falls back to.
func gitProject(t *testing.T) (*Service, string, func(...string)) {
	t.Helper()

	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on the machine")
	}

	service, root := reviewService(t)
	git := gitRunner(t, root)
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	git("add", "-A")
	git("commit", "-qm", "init")

	return service, root, git
}

// gitRunner runs one git command of the root and fails the test on the first
// that does not answer.
func gitRunner(t *testing.T, root string) func(...string) {
	t.Helper()

	return func(args ...string) {
		t.Helper()
		command := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := command.CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

func rememberSource(t *testing.T, service *Service, key, path string) Record {
	t.Helper()

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Key = key
	proposal.Sources = []Source{{Path: path}}
	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	return record
}

// rememberWitness writes a convention that names one identifier of its source:
// the record then carries the witness whose life the check follows.
func rememberWitness(t *testing.T, service *Service, key, path, claim string) Record {
	t.Helper()

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Key = key
	proposal.Claim = claim
	proposal.Sources = []Source{{Path: path}}

	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	return record
}

func reasonOf(t *testing.T, service *Service, id string) string {
	t.Helper()

	stale, err := service.Stale(context.Background())
	if err != nil {
		t.Fatalf("Stale() error = %v", err)
	}
	for _, item := range stale {
		if item.Record.ID == id {
			return item.Reason
		}
	}

	return ""
}

// TestTheCommitBaselineIgnoresAnUncommittedEdit pins the headline of the
// baseline: the tree HEAD names decides, so the churn of a working copy a
// developer did not commit yet leaves the record alone.
func TestTheCommitBaselineIgnoresAnUncommittedEdit(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "select 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	record := rememberSource(t, service, "kept", "kept.sql")
	if blob := record.Sources[0].Blob; blob == "" {
		t.Fatal("Remember() wrote a source without a blob")
	}

	// An edit that is not committed does not move the baseline, and the check
	// of a baselined record does not even read the file again.
	writeFile(t, source, "select 2; -- uncommitted\n")
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q on an uncommitted edit, want no mark", reason)
	}

	// The committed edit is what the baseline answers to.
	git("add", "-A")
	git("commit", "-qm", "edit")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the commit, want %q", reasonOf(t, service, record.ID), want)
	}
}

// TestAMarkedReasonIsStableAcrossCommits pins the dedup rule of the recall:
// the mark names the class and the source, nothing that a new commit moves,
// so a record that is already in the context does not come back for saying
// the same thing again.
func TestAMarkedReasonIsStableAcrossCommits(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "select 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	record := rememberSource(t, service, "kept", "kept.sql")

	writeFile(t, source, "select 2;\n")
	git("add", "-A")
	git("commit", "-qm", "edit")
	first := reasonOf(t, service, record.ID)
	if want := StaleSourceChanged + ": kept.sql"; first != want {
		t.Fatalf("Stale() = %q, want %q", first, want)
	}

	writeFile(t, source, "select 3;\n")
	git("commit", "-qam", "another edit")
	if second := reasonOf(t, service, record.ID); second != first {
		t.Fatalf("Stale() = %q after another commit, want the stable %q", second, first)
	}
}

// TestAWorkingCopyDeletionWaitsForTheCommit pins the missing class: a file
// that is deleted but still committed is a decision in progress, and only the
// commit makes it a source that is gone.
func TestAWorkingCopyDeletionWaitsForTheCommit(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "select 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	record := rememberSource(t, service, "kept", "kept.sql")

	if err := os.Remove(source); err != nil {
		t.Fatalf("Remove() error = %v", err)
	}
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q on a working copy deletion, want no mark", reason)
	}

	git("add", "-A")
	git("commit", "-qm", "delete")
	if want := StaleSourceMissing + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the deletion is committed, want %q",
			reasonOf(t, service, record.ID), want)
	}
}

// TestACommittedRenameRewritesTheRecord pins the one write the check may ask
// for: a pure move is not a reason to ask a human, and the review list
// applies it by the blob alone. The mark dies with the rewrite.
func TestACommittedRenameRewritesTheRecord(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "select 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	record := rememberSource(t, service, "kept", "kept.sql")

	git("mv", "kept.sql", "moved.sql")
	git("commit", "-qm", "rename")

	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q after a pure move, want the record to follow it", reason)
	}

	again, err := service.store.Get(record.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if again.Sources[0].Path != "moved.sql" {
		t.Fatalf("Get() source path = %q, want moved.sql", again.Sources[0].Path)
	}
	if again.Sources[0].Blob != record.Sources[0].Blob {
		t.Fatalf("Get() source blob = %q, want the %q the move kept",
			again.Sources[0].Blob, record.Sources[0].Blob)
	}
}

// TestTheWorkingCopyBaselineKeepsItsRules pins the fallback: a project
// without git checks the way it always did, and a source that never was
// committed compares the working copy even inside a repository.
func TestTheWorkingCopyBaselineKeepsItsRules(t *testing.T) {
	service, root := reviewService(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "select 1;\n")
	record := rememberSource(t, service, "kept", "kept.sql")

	// The blob is the content hash git names anywhere, repository or not:
	// outside one the disk baseline simply ignores it.
	if blob := record.Sources[0].Blob; blob == "" {
		t.Fatal("Remember() wrote a source without a blob")
	}
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q while the source matches, want no mark", reason)
	}

	writeFile(t, source, "select 2;\n")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q on a working copy edit, want %q",
			reasonOf(t, service, record.ID), want)
	}
}

// TestAWitnessTheCommitLostIsLoudAndOneThatStandsIsQuiet pins the two sorts
// of a mark. A committed edit that keeps every identifier the record names
// stays quiet; the commit that removes one refutes the record, and the mark
// names the witness that died.
func TestAWitnessTheCommitLostIsLoudAndOneThatStandsIsQuiet(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\ngamma;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Key = "alpha"
	proposal.Claim = "Правки идут через `Alpha` и `gamma`."
	proposal.Sources = []Source{{Path: "kept.sql"}}
	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}
	if want := []string{"Alpha", "gamma"}; !slices.Equal(record.Sources[0].Witness, want) {
		t.Fatalf("Remember() witnesses = %q, want %q", record.Sources[0].Witness, want)
	}

	// A committed edit that keeps the names is quiet.
	writeFile(t, source, "-- Alpha\ngamma;\n-- touched\n")
	git("add", "-A")
	git("commit", "-qm", "touch the comment")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q on an edit that keeps the names, want %q",
			reasonOf(t, service, record.ID), want)
	}

	// The commit that removes one name refutes the record.
	writeFile(t, source, "gamma;\ndelta;\n")
	git("add", "-A")
	git("commit", "-qm", "drop alpha")
	if want := StaleWitnessGone + ": kept.sql (Alpha)"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the name died, want %q",
			reasonOf(t, service, record.ID), want)
	}
}

// TestARecordWrittenOverADirtyTreeStandsOnTheCommit pins the baseline of a
// write: the blob is what the tree of HEAD carries, so uncommitted content does
// not mark the record at once, and the commit that carries exactly the content
// the record was written against does not mark it either.
func TestARecordWrittenOverADirtyTreeStandsOnTheCommit(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	// The write happens over the edit nobody committed yet.
	writeFile(t, source, "-- Alpha\nselect 2;\n")
	record := rememberWitness(t, service, "alpha", "kept.sql", "Правки идут через `Alpha`.")

	if blob := record.Sources[0].Blob; blob == "" {
		t.Fatal("Remember() wrote a source without a blob")
	}
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q over uncommitted content, want no mark", reason)
	}

	// The commit that carries that content is not a move away from the record.
	git("add", "-A")
	git("commit", "-qm", "the edit")
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q after the commit that carries the content, want no mark", reason)
	}

	// The next commit that changes the content is.
	writeFile(t, source, "-- Alpha\nselect 3;\n")
	git("commit", "-qam", "another edit")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the content moved, want %q", reasonOf(t, service, record.ID), want)
	}
}

// TestConfirmOverADirtyTreeClearsTheMark pins the review decision when the
// working copy moved past the tree: the confirm moves the blob to what HEAD
// carries and the hash to what the disk holds, so the mark dies now, stays dead
// when the reviewed content is committed, and returns with the next commit.
func TestConfirmOverADirtyTreeClearsTheMark(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	record := rememberWitness(t, service, "alpha", "kept.sql", "Правки идут через `Alpha`.")

	writeFile(t, source, "-- Alpha\nselect 2;\n")
	git("commit", "-qam", "the edit")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the commit, want %q", reasonOf(t, service, record.ID), want)
	}

	// The review reads content nobody committed: the confirm settles it anyway.
	writeFile(t, source, "-- Alpha\nselect 3;\n")
	if _, err := service.Confirm(context.Background(), record.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q after a confirm over a dirty tree, want it cleared", reason)
	}

	git("commit", "-qam", "the reviewed edit")
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q when the reviewed content is committed, want no mark", reason)
	}

	writeFile(t, source, "-- Alpha\nselect 4;\n")
	git("commit", "-qam", "the next edit")
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the next commit, want %q", reasonOf(t, service, record.ID), want)
	}
}

// TestConfirmAutoSettlesOnlyTheWitnessedMarks pins the rule that answers a
// quiet mark without a human: the commit moved the file, the identifiers the
// record names still live, and the rule confirms it. A record that names no
// identifier has no evidence and keeps its mark.
func TestConfirmAutoSettlesOnlyTheWitnessedMarks(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	witnessed := rememberWitness(t, service, "alpha", "kept.sql", "Правки идут через `Alpha`.")
	silent := rememberSource(t, service, "quiet", "kept.sql")

	writeFile(t, source, "-- Alpha\nselect 2;\n")
	git("commit", "-qam", "the edit")
	for _, id := range []string{witnessed.ID, silent.ID} {
		if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, id) != want {
			t.Fatalf("Stale() = %q for %s, want %q", reasonOf(t, service, id), id, want)
		}
	}

	confirmed, err := service.ConfirmAuto(context.Background())
	if err != nil {
		t.Fatalf("ConfirmAuto() error = %v", err)
	}
	if want := []string{witnessed.ID}; !slices.Equal(confirmed, want) {
		t.Fatalf("ConfirmAuto() = %q, want %q", confirmed, want)
	}
	if reason := reasonOf(t, service, witnessed.ID); reason != "" {
		t.Fatalf("Stale() = %q after the rule confirmed it, want no mark", reason)
	}
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, silent.ID) != want {
		t.Fatalf("Stale() = %q for the record without a witness, want %q",
			reasonOf(t, service, silent.ID), want)
	}
}

// TestConsolidateNotesSettlesStaleByRule pins that a notes consolidation
// confirms the quiet stale marks by rule before the model runs, and leaves
// the marks without a witness for the model.
func TestConsolidateNotesSettlesStaleByRule(t *testing.T) {
	service, root, git := gitProject(t)
	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 1;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")
	witnessed := rememberWitness(t, service, "alpha", "kept.sql", "Правки идут через `Alpha`.")
	silent := rememberSource(t, service, "quiet", "kept.sql")
	writeFile(t, source, "-- Alpha\nselect 2;\n")
	git("commit", "-qam", "the edit")
	llm := &fakeLLM{answers: []string{
		`{"suggestions":[{"id":"` + witnessed.ID + `","action":"keep"},{"id":"` + silent.ID + `","action":"keep"}]}`,
	}}
	report, err := service.ConsolidateNotes(context.Background(), llm)
	if err != nil {
		t.Fatalf("ConsolidateNotes() error = %v", err)
	}
	if want := []string{witnessed.ID}; !slices.Equal(report.StaleConfirmed, want) {
		t.Fatalf("StaleConfirmed = %q, want %q", report.StaleConfirmed, want)
	}
	if reason := reasonOf(t, service, witnessed.ID); reason != "" {
		t.Fatalf("Stale() = %q after consolidation, want the mark settled by rule", reason)
	}
	if want := StaleSourceChanged + ": kept.sql"; reasonOf(t, service, silent.ID) != want {
		t.Fatalf("Stale() = %q for the record without a witness, want %q", reasonOf(t, service, silent.ID), want)
	}
}

// TestConfirmRefreshesTheWitnesses pins the review decision over a refuted
// record: the rewrite puts the name back, the confirm moves the hash, the
// blob and the witnesses to what the disk holds, and the mark dies.
func TestConfirmRefreshesTheWitnesses(t *testing.T) {
	service, root, git := gitProject(t)

	source := filepath.Join(root, "kept.sql")
	writeFile(t, source, "-- Alpha\ngamma;\n")
	git("add", "-A")
	git("commit", "-qm", "the source")

	proposal := goodProposal()
	proposal.Type = TypeConvention
	proposal.Key = "alpha"
	proposal.Claim = "Правки идут через `Alpha`."
	proposal.Sources = []Source{{Path: "kept.sql"}}
	record, violations, err := service.Remember(context.Background(), proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Remember() violations = %+v, want none", violations)
	}

	writeFile(t, source, "gamma;\n")
	git("add", "-A")
	git("commit", "-qm", "drop alpha")
	if want := StaleWitnessGone + ": kept.sql (Alpha)"; reasonOf(t, service, record.ID) != want {
		t.Fatalf("Stale() = %q after the name died, want %q",
			reasonOf(t, service, record.ID), want)
	}

	writeFile(t, source, "-- Alpha\ngamma;\n")
	git("add", "-A")
	git("commit", "-qm", "alpha is back")
	if _, err := service.Confirm(context.Background(), record.ID); err != nil {
		t.Fatalf("Confirm() error = %v", err)
	}
	if reason := reasonOf(t, service, record.ID); reason != "" {
		t.Fatalf("Stale() = %q after a confirm, want it cleared", reason)
	}

	again, err := service.store.Get(record.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if want := []string{"Alpha"}; !slices.Equal(again.Sources[0].Witness, want) {
		t.Fatalf("Get() witnesses = %q, want %q", again.Sources[0].Witness, want)
	}
	if want := HashObject(context.Background(), root, source); again.Sources[0].Blob != want {
		t.Fatalf("Get() source blob = %q, want the %q the tree carries now",
			again.Sources[0].Blob, want)
	}
}
