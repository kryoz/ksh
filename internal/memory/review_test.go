package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// reviewService is the memory of a test project: a store on the disk, an index
// over it and a Gate that resolves a source against the project root.
func reviewService(t *testing.T) (*Service, string) {
	t.Helper()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# проект\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	cfg := DefaultConfig()
	cfg.Recall.Mode = ModeDelta
	store := NewFileStore(filepath.Join(root, cfg.Root))
	index, err := NewIndex(filepath.Join(root, cfg.Root))
	if err != nil {
		t.Fatalf("NewIndex() error = %v", err)
	}
	t.Cleanup(func() { _ = index.Close() })

	service := NewService(cfg, store, index, NewGate(cfg.Gate, root), obs.NewCounters(), root)
	t.Cleanup(func() { _ = service.Close() })

	return service, root
}

func TestParseRememberReadsTheArgumentLine(t *testing.T) {
	tests := []struct {
		name string
		text string
		want Proposal
	}{
		{
			name: "three words and nothing else",
			text: "decision migrations-immutable Миграции неизменяемы",
			want: Proposal{
				Type:   TypeDecision,
				Key:    "migrations-immutable",
				Title:  "Миграции неизменяемы",
				Origin: OriginUser,
				Target: TierNotes,
			},
		},
		{
			name: "a quoted sentence stays one value",
			text: `gotcha redis-ttl Кеш Redis --claim "Записи кеша истекают через sixty секунд." --impact "Агент проверяет TTL"`,
			want: Proposal{
				Type:   TypeGotcha,
				Key:    "redis-ttl",
				Title:  "Кеш Redis",
				Claim:  "Записи кеша истекают через sixty секунд.",
				Impact: "Агент проверяет TTL",
				Origin: OriginUser,
				Target: TierNotes,
			},
		},
		{
			name: "sources are a list of paths",
			text: "pointer db-layer Слой работы с базой --sources internal/db,internal/store",
			want: Proposal{
				Type:    TypePointer,
				Key:     "db-layer",
				Title:   "Слой работы с базой",
				Sources: []Source{{Path: "internal/db"}, {Path: "internal/store"}},
				Origin:  OriginUser,
				Target:  TierNotes,
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := ParseRememberLine(test.text)
			if err != nil {
				t.Fatalf("ParseRemember() error = %v", err)
			}
			if got.Type != test.want.Type || got.Key != test.want.Key || got.Title != test.want.Title {
				t.Fatalf("ParseRemember() = %+v, want %+v", got, test.want)
			}
			if got.Claim != test.want.Claim || got.Impact != test.want.Impact {
				t.Fatalf("ParseRemember() = %+v, want %+v", got, test.want)
			}
			if len(got.Sources) != len(test.want.Sources) {
				t.Fatalf("ParseRemember() sources = %+v, want %+v", got.Sources, test.want.Sources)
			}
			if got.Origin != test.want.Origin || got.Target != test.want.Target {
				t.Fatalf("ParseRemember() = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestParseRememberRefusesABrokenLine(t *testing.T) {
	tests := []struct {
		name string
		text string
	}{
		{name: "too few words", text: "decision migrations"},
		{name: "a flag with no value", text: "decision k t --claim"},
		{name: "an unknown flag", text: "decision k t --nope v"},
		{name: "a flag with no name", text: "decision k t --"},
		{name: "a quote that never closes", text: `decision k t --claim "не закрыто`},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := ParseRememberLine(test.text); err == nil {
				t.Fatalf("ParseRememberLine(%q) accepted a broken line", test.text)
			}
		})
	}
}

// TestProposeLandsInThe InboxAndNotInTheNotes pins the whole point of the write
// path: a model writes a proposal, and only a human makes it a record.
func TestProposeLandsInTheInboxAndNotInTheNotes(t *testing.T) {
	service, _ := reviewService(t)

	violations, err := service.Propose(context.Background(), "tool", goodProposal())
	if err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Propose() = %+v, want no violation", violations)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 || inbox[0].Record.ID != "decision-migrations-immutable" {
		t.Fatalf("Inbox() = %+v, want one proposal", inbox)
	}

	notes, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(notes) != 0 {
		t.Fatalf("Search() returned %+v, a proposal is not a record yet", notes)
	}
}

// TestProposeTwiceIsOneRecord pins the deduplication: the same entity written
// twice is one record and not two.
func TestProposeTwiceIsOneRecord(t *testing.T) {
	service, _ := reviewService(t)

	if _, err := service.Propose(context.Background(), "tool", goodProposal()); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	if _, err := service.Propose(context.Background(), "tool", goodProposal()); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 {
		t.Fatalf("Inbox() = %+v, want one proposal", inbox)
	}
}

// TestProposeOfAChangedRecordCarriesTheDiff pins what a human reviews: a change
// of a record, not a second record about the same thing.
func TestProposeOfAChangedRecordCarriesTheDiff(t *testing.T) {
	service, _ := reviewService(t)

	if _, _, err := service.Remember(context.Background(), goodProposal()); err != nil {
		t.Fatalf("Remember() error = %v", err)
	}

	changed := goodProposal()
	changed.Impact = "Агент никогда не правит накатанную миграцию."
	if _, err := service.Propose(context.Background(), "tool", changed); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 {
		t.Fatalf("Inbox() = %+v, want one proposal", inbox)
	}
	if inbox[0].UpdateOf != "decision-migrations-immutable" {
		t.Fatalf("Inbox()[0].UpdateOf = %q", inbox[0].UpdateOf)
	}
	if !strings.Contains(inbox[0].Diff, "impact") {
		t.Fatalf("Inbox()[0].Diff = %q, want the changed field", inbox[0].Diff)
	}
}

// TestProposeStopsAtTheSessionBudget pins the limit that keeps a session from
// flooding the inbox.
func TestProposeStopsAtTheSessionBudget(t *testing.T) {
	service, _ := reviewService(t)
	service.cfg.Write.MaxProposalsPerSession = 2

	for index := range 2 {
		proposal := goodProposal()
		proposal.Key = fmt.Sprintf("%s-unique-%d", proposal.Key, index)
		if _, err := service.Propose(context.Background(), "tool", proposal); err != nil {
			t.Fatalf("Propose() error = %v", err)
		}
	}

	third := goodProposal()
	third.Key = "third"
	if _, err := service.Propose(context.Background(), "tool", third); err == nil {
		t.Fatal("Propose() accepted a proposal past the session budget")
	}
}

// TestPromoteMovesAProposalIntoTheNotes pins the only door from the inbox to the
// memory, and that it runs the Gate again.
func TestPromoteMovesAProposalIntoTheNotes(t *testing.T) {
	service, _ := reviewService(t)

	if _, err := service.Propose(context.Background(), "tool", goodProposal()); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	record, violations, err := service.Promote(context.Background(), "decision-migrations-immutable", nil, false)
	if err != nil {
		t.Fatalf("Promote() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Promote() = %+v, want no violation", violations)
	}
	if record.ID != "decision-migrations-immutable" {
		t.Fatalf("Promote() returned %+v", record)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 0 {
		t.Fatalf("Inbox() = %+v, want the proposal gone", inbox)
	}

	hits, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Search() = %+v, want the promoted record", hits)
	}
}

// TestPromoteRefusesARecordTheWebWrote pins the rule that a page which told the
// agent to write a memory is not a decision of the project.
func TestPromoteRefusesARecordTheWebWrote(t *testing.T) {
	service, _ := reviewService(t)

	proposal := goodProposal()
	proposal.Origin = OriginAgentWeb
	if _, err := service.Propose(context.Background(), "tool", proposal); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	if _, _, err := service.Promote(context.Background(), proposal.ID(), nil, false); err == nil {
		t.Fatal("Promote() accepted a record the web wrote without a confirmation")
	}
	if _, violations, err := service.Promote(context.Background(), proposal.ID(), nil, true); err != nil {
		t.Fatalf("Promote() with a confirmation error = %v", err)
	} else if len(violations) != 0 {
		t.Fatalf("Promote() = %+v, want no violation", violations)
	}
}

func TestRejectRemovesAProposal(t *testing.T) {
	service, _ := reviewService(t)

	if _, err := service.Propose(context.Background(), "tool", goodProposal()); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	if err := service.Reject(context.Background(), "decision-migrations-immutable", "не нужно"); err != nil {
		t.Fatalf("Reject() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 0 {
		t.Fatalf("Inbox() = %+v, want the proposal gone", inbox)
	}
}

// TestUpdateRefusesAStaleBase pins the guard against a silent overwrite: a file
// that changed under the client is a conflict and not a lost edit.
func TestUpdateRefusesAStaleBase(t *testing.T) {
	service, _ := reviewService(t)

	record, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}

	stale := record
	stale.Impact = "Кто-то поменял это раньше вас."
	if _, _, err := service.Update(context.Background(), stale, "not-the-hash"); !errors.Is(err, ErrConflict) {
		t.Fatalf("Update() error = %v, want ErrConflict", err)
	}

	hash, err := service.store.Hash(record.ID)
	if err != nil {
		t.Fatalf("Hash() error = %v", err)
	}

	fresh := record
	fresh.Impact = "Агент создаёт новую миграцию."
	updated, violations, err := service.Update(context.Background(), fresh, hash)
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Update() = %+v, want no violation", violations)
	}
	if updated.Impact != fresh.Impact {
		t.Fatalf("Update() returned %+v", updated)
	}
}

func TestSupersedeMarksTheOldRecord(t *testing.T) {
	service, _ := reviewService(t)

	old, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}

	nextProposal := goodProposal()
	nextProposal.Key = "migrations-rewritten"
	nextProposal.Title = "Миграции переписаны"
	next, _, err := service.Remember(context.Background(), nextProposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}

	if err := service.Supersede(context.Background(), old.ID, next.ID); err != nil {
		t.Fatalf("Supersede() error = %v", err)
	}

	view, err := service.Record(context.Background(), old.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if view.Record.Status != StatusSuperseded {
		t.Fatalf("status = %q, want superseded", view.Record.Status)
	}
	if view.Record.SupersededBy != next.ID {
		t.Fatalf("superseded_by = %q, want %q", view.Record.SupersededBy, next.ID)
	}
}

func TestArchiveMovesARecordOutOfTheRecall(t *testing.T) {
	service, _ := reviewService(t)

	record, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if err := service.Archive(context.Background(), record.ID); err != nil {
		t.Fatalf("Archive() error = %v", err)
	}

	hits, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Search() = %+v, an archived record is not recalled", hits)
	}

	view, err := service.Record(context.Background(), record.ID)
	if err != nil {
		t.Fatalf("Record() error = %v", err)
	}
	if view.Record.Status != StatusArchived {
		t.Fatalf("status = %q, want archived", view.Record.Status)
	}
}

// TestInjectionRemembersWhatATurnCarried pins the panel of a turn: the records
// one turn injected are readable afterwards.
func TestInjectionRemembersWhatATurnCarried(t *testing.T) {
	service, _ := reviewService(t)

	record, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if _, err := service.BeforeTurn(context.Background(), "turn-1", "миграции"); err != nil {
		t.Fatalf("BeforeTurn() error = %v", err)
	}

	injected := service.Injection("turn-1")
	if len(injected) != 1 || injected[0].ID != record.ID {
		t.Fatalf("Injection() = %+v, want the one record", injected)
	}
	if got := service.Injection("turn-2"); len(got) != 0 {
		t.Fatalf("Injection() of another turn = %+v, want nothing", got)
	}
}

func TestFeedbackBindsTheVerdictToOneRecord(t *testing.T) {
	service, _ := reviewService(t)

	if err := service.Feedback("turn-1", "decision-x", "useful"); err == nil {
		t.Fatal("Feedback() accepted a verdict over a turn that carried nothing")
	}

	if _, _, err := service.Remember(context.Background(), goodProposal()); err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if _, err := service.BeforeTurn(context.Background(), "turn-1", "миграции"); err != nil {
		t.Fatalf("BeforeTurn() error = %v", err)
	}
	if err := service.Feedback("turn-1", "decision-migrations-immutable", "иногда"); err == nil {
		t.Fatal("Feedback() accepted a verdict outside useful and miss")
	}
	if err := service.Feedback("turn-1", "decision-migrations-immutable", "useful"); err != nil {
		t.Fatalf("Feedback() error = %v", err)
	}

	injected := service.Injection("turn-1")
	for _, record := range injected {
		if record.ID == "decision-migrations-immutable" && record.Verdict != "useful" {
			t.Fatalf("Injection() verdict = %q, want useful", record.Verdict)
		}
	}
	if err := service.Feedback("turn-2", "decision-x", "miss"); err == nil {
		t.Fatal("Feedback() accepted a verdict over a turn that is not in the history")
	}
}

// TestRememberGoesStraightToTheNotes pins the human's own write: the Gate runs,
// the session budget does not.
func TestRememberGoesStraightToTheNotes(t *testing.T) {
	service, _ := reviewService(t)
	service.cfg.Write.MaxProposalsPerSession = 1

	for range 3 {
		proposal := goodProposal()
		proposal.Key = proposal.Key + "-unique"
		if _, violations, err := service.Remember(context.Background(), proposal); err != nil {
			t.Fatalf("Remember() error = %v", err)
		} else if len(violations) != 0 {
			t.Fatalf("Remember() = %+v, want no violation", violations)
		}
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 0 {
		t.Fatalf("Inbox() = %+v, a human write does not wait", inbox)
	}
}

// TestInboxIsOldestFirst pins the order a review reads: the proposal that has
// waited longest is the one a review owes first.
func TestInboxIsOldestFirst(t *testing.T) {
	service, root := reviewService(t)
	dir := filepath.Join(root, DefaultConfig().Root, "inbox")

	older := goodProposal()
	older.Key = "older"
	if _, err := service.Propose(context.Background(), "tool", older); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	newer := goodProposal()
	newer.Key = "newer"
	if _, err := service.Propose(context.Background(), "tool", newer); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	// The clock of a record is a second, so the order is set on the files: the
	// test shifts the older proposal back to 2020 through the store's own parse.
	olderPath := filepath.Join(dir, "decision-older.md")
	data, err := os.ReadFile(olderPath)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	shifted := regexp.MustCompile(`(?m)^updated: .*$`).
		ReplaceAllString(string(data), `updated: "2020-01-01"`)
	if shifted == string(data) {
		t.Fatalf("the frontmatter of %s carries no updated line", olderPath)
	}
	if err := os.WriteFile(olderPath, []byte(shifted), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 2 {
		t.Fatalf("Inbox() = %+v, want two proposals", inbox)
	}
	if inbox[0].Record.ID != "decision-older" {
		t.Fatalf("Inbox()[0] = %s, want the proposal that has waited longest", inbox[0].Record.ID)
	}
	if inbox[0].Age <= inbox[1].Age {
		t.Fatalf("Inbox() ages = %v then %v, want the older one first", inbox[0].Age, inbox[1].Age)
	}
}

// TestDefaultConfigCarriesTheGate pins the defaults a project that never
// mentioned the memory runs on: a lost Gate default is a Gate that refuses
// nothing.
func TestDefaultConfigCarriesTheGate(t *testing.T) {
	gate := DefaultConfig().Gate

	if gate.ClaimMaxChars <= 0 || !gate.RequireExistingSourcePath || gate.MinCyrillicShare <= 0 {
		t.Fatalf("DefaultConfig().Gate = %+v, want the Gate rules on", gate)
	}
}

func TestDeleteForgetsARecordAndItsIndexRow(t *testing.T) {
	service, _ := reviewService(t)

	record, _, err := service.Remember(context.Background(), goodProposal())
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if err := service.Delete(context.Background(), record.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	hits, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(hits) != 0 {
		t.Fatalf("Search() = %+v, a deleted record is not recalled", hits)
	}
	if _, err := service.store.Tier(record.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Tier() error = %v, want the file gone", err)
	}

	// The second delete answers that there is nothing to delete: a record that is
	// already gone is not a failure of the review.
	if err := service.Delete(context.Background(), record.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete() error = %v, want %v", err, ErrNotFound)
	}
}

func TestDeleteRefusesAProposalInTheInbox(t *testing.T) {
	service, _ := reviewService(t)

	proposal := goodProposal()
	violations, err := service.Propose(context.Background(), "cli", proposal)
	if err != nil || len(violations) > 0 {
		t.Fatalf("Propose() = %+v, %v, want the proposal in the inbox", violations, err)
	}

	if err := service.Delete(context.Background(), proposal.ID()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Delete() error = %v, want a proposal refused as not a record", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 {
		t.Fatalf("Inbox() = %+v, want the proposal untouched", inbox)
	}
}

// TestPromoteActualizesASimilarNote pins the semantic look at the accept: a
// proposal that paraphrases an existing note supersedes the note instead of
// adding a twin, a dissimilar one is added as its own record, and a memory
// without an embedder keeps the hash dedup alone.
func TestPromoteActualizesASimilarNote(t *testing.T) {
	similar := Proposal{
		Type:    TypeDecision,
		Key:     "migrations-frozen",
		Title:   "Накатанные миграции заморожены",
		Claim:   "Миграции, которые уже на окружениях, менять нельзя.",
		Why:     "Окружения уже несут применённые миграции, правка ломает схему.",
		Impact:  "Агент пишет новую миграцию, а не правит старую.",
		Origin:  OriginAgent,
		Sources: []Source{{Path: "README.md"}},
	}
	dissimilar := Proposal{
		Type:    TypeGotcha,
		Key:     "redis-ttl",
		Title:   "Кеш Редиса и его время жизни",
		Claim:   "Записи кеша истекают.",
		Impact:  "Агент проверяет TTL.",
		Origin:  OriginAgent,
		Sources: []Source{{Path: "README.md"}},
	}
	origin := goodProposal()

	tests := []struct {
		name          string
		embedder      Embedder
		proposal      Proposal
		wantSupersede bool
	}{
		{
			name: "a paraphrase supersedes the note",
			embedder: &fakeEmbedder{
				common: []float32{0.01, 0.01, 0.01, 0.01},
				vectors: map[string][]float32{
					proposalText(origin):  {0.9, 0.1, 0, 0},
					proposalText(similar): {0.9, 0.1, 0, 0},
				},
			},
			proposal:      similar,
			wantSupersede: true,
		},
		{
			name: "a dissimilar proposal is added",
			embedder: &fakeEmbedder{
				common: []float32{0.01, 0.01, 0.01, 0.01},
				vectors: map[string][]float32{
					proposalText(origin):     {0.9, 0.1, 0, 0},
					proposalText(dissimilar): {0, 0.9, 0.1, 0},
				},
			},
			proposal: dissimilar,
		},
		{
			name:     "without an embedder the hash dedup alone rules",
			embedder: nil,
			proposal: similar,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			service, _ := hybridService(t, test.embedder)

			ctx := context.Background()
			if _, err := service.Propose(ctx, "tool", origin); err != nil {
				t.Fatalf("Propose() error = %v", err)
			}
			if _, violations, err := service.Promote(ctx, origin.ID(), nil, false); err != nil || len(violations) > 0 {
				t.Fatalf("Promote(origin) = %+v, %v", violations, err)
			}
			if _, err := service.Propose(ctx, "tool", test.proposal); err != nil {
				t.Fatalf("Propose() error = %v", err)
			}
			record, violations, err := service.Promote(ctx, test.proposal.ID(), nil, false)
			if err != nil || len(violations) > 0 {
				t.Fatalf("Promote() = %+v, %v", violations, err)
			}

			old, err := service.store.Get(origin.ID())
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			if test.wantSupersede {
				if old.Status != StatusSuperseded || old.SupersededBy != record.ID {
					t.Fatalf("old record = %s/%s, want superseded by %s", old.Status, old.SupersededBy, record.ID)
				}
				if len(record.Supersedes) != 1 || record.Supersedes[0] != origin.ID() {
					t.Fatalf("Supersedes = %v, want [%s]", record.Supersedes, origin.ID())
				}
			} else {
				if old.Status != StatusActive {
					t.Fatalf("old record status = %s, want active", old.Status)
				}
				if len(record.Supersedes) != 0 {
					t.Fatalf("Supersedes = %v, want none", record.Supersedes)
				}
			}
		})
	}
}

// proposalText is what the index stores of a proposal once it is a record:
// the same join of the trimmed fields Text builds for a record.
func proposalText(p Proposal) string {
	parts := make([]string, 0, 8)
	for _, part := range []string{p.Title, p.Claim, p.Why, p.Impact, p.Problem, p.Outcome} {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n")
}
