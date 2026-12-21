package memory

import (
	"context"
	"errors"
	"testing"
)

func TestGateRefusesASourceOutsideTheProject(t *testing.T) {
	root := gateRoot(t)
	cfg := DefaultGateConfig()
	cfg.RequireExistingSourcePath = false
	gate := NewGate(cfg, root)

	tests := []struct {
		name string
		path string
	}{
		{name: "a parent climb", path: "../outside.md"},
		{name: "a climb behind a directory", path: "docs/../../etc/passwd"},
		{name: "an absolute path", path: "/etc/passwd"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proposal := goodProposal()
			proposal.Type = TypeGotcha
			proposal.Key = "outside"
			proposal.Sources = []Source{{Path: test.path}}

			violations := gate.Check(proposal)
			found := false
			for _, violation := range violations {
				if violation.Rule == RuleSourceOutsideRoot {
					found = true
				}
			}
			if !found {
				t.Fatalf("Check() = %+v, want %s", violations, RuleSourceOutsideRoot)
			}
			if hash := gate.Hashes(proposal).Sources[0].Hash; hash != "" {
				t.Fatalf("Hashes() hashed a path outside the project: %s", hash)
			}
		})
	}
}

func TestPromoteAppliesAnUpdateProposal(t *testing.T) {
	service, _ := reviewService(t)
	if _, violations, err := service.Remember(context.Background(), goodProposal()); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	update := goodProposal()
	update.Claim = "Миграции неизменяемы, даже черновые."
	if _, err := service.Propose(context.Background(), "tool", update); err != nil {
		t.Fatalf("Propose() error = %v", err)
	}

	record, violations, err := service.Promote(context.Background(), update.ID(), nil, false)
	if err != nil || len(violations) > 0 {
		t.Fatalf("Promote() error = %v, violations = %+v", err, violations)
	}
	if record.Claim != update.Claim {
		t.Fatalf("Promote() kept the old claim %q, want the proposal's %q", record.Claim, update.Claim)
	}
	if record.UpdateOf != "" || record.Suggestion != nil {
		t.Fatalf("Promote() carried inbox fields into the notes: %+v", record)
	}

	stored, err := service.store.Get(update.ID())
	if err != nil || stored.Claim != update.Claim {
		t.Fatalf("Get() = %+v, %v, want the new claim on the disk", stored, err)
	}
	inbox, err := service.Inbox(context.Background())
	if err != nil || len(inbox) != 0 {
		t.Fatalf("Inbox() = %+v, %v, want the proposal gone", inbox, err)
	}
}

func TestConsolidateDoesNotResurrectARejectedProposal(t *testing.T) {
	service, _ := reviewService(t)
	ids := fillInbox(t, service, 2)

	// The human rejects the first record while the model is still thinking.
	llm := &fakeLLM{answers: []string{`{"suggestions":[` +
		`{"id":"` + ids[0] + `","action":"promote","reason":"x"},` +
		`{"id":"` + ids[1] + `","action":"promote","reason":"y"}]}`}}
	if err := service.Reject(context.Background(), ids[0], "читатель успел раньше"); err != nil {
		t.Fatalf("Reject() error = %v", err)
	}

	report, err := service.Consolidate(context.Background(), llm)
	if err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
	if report.Suggested != 1 {
		t.Fatalf("Consolidate() suggested %d, want only the surviving record", report.Suggested)
	}
	if _, err := service.store.GetFrom(TierInbox, ids[0]); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the rejected proposal is back: %v", err)
	}
}

func TestBrowseWithAQueryAnswersWithoutALimit(t *testing.T) {
	service, _ := reviewService(t)
	if _, violations, err := service.Remember(context.Background(), goodProposal()); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	hits, err := service.Browse(context.Background(), "миграции", Filter{Tier: TierNotes}, 0)
	if err != nil {
		t.Fatalf("Browse() error = %v", err)
	}
	if len(hits) != 1 {
		t.Fatalf("Browse() returned %d hits, want the record", len(hits))
	}

	// The status filter is honoured on the indexed path too.
	none, err := service.Browse(context.Background(), "миграции", Filter{Tier: TierNotes, Status: StatusSuperseded}, 0)
	if err != nil {
		t.Fatalf("Browse() error = %v", err)
	}
	if len(none) != 0 {
		t.Fatalf("Browse() returned %+v for superseded records, want none", none)
	}
}

func TestUpsertDropsTheVectorOfTheOldText(t *testing.T) {
	service, index := hybridService(t, &fakeEmbedder{fail: true})

	if _, violations, err := service.Remember(context.Background(), goodProposal()); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}
	if err := index.SetVectors(context.Background(), "fake", map[string][]float32{
		"decision-migrations-immutable": {1, 0, 0, 0},
	}); err != nil {
		t.Fatalf("SetVectors() error = %v", err)
	}

	if err := service.Archive(context.Background(), "decision-migrations-immutable"); err != nil {
		t.Fatalf("Archive() error = %v", err)
	}

	var count int
	if err := index.db.QueryRow(`SELECT COUNT(*) FROM vectors`).Scan(&count); err != nil {
		t.Fatalf("QueryRow() error = %v", err)
	}
	if count != 0 {
		t.Fatalf("the index kept %d vectors of a removed record, want none", count)
	}
}

func TestStaleCheckerTreatsAnEscapingSourceAsMissing(t *testing.T) {
	// A hand-edited file may carry a path the Gate would have refused.
	records := []Record{{
		ID:      "gotcha-escape",
		Type:    TypeGotcha,
		Status:  StatusActive,
		Sources: []Source{{Path: "../README.md", Hash: "x"}},
	}}
	view, err := NewChecker(t.TempDir(), nil).viewer(context.Background(), BaselineDisk, nil, records)
	if err != nil {
		t.Fatalf("viewer() error = %v", err)
	}
	reason, err := staleReason(records[0], BaselineDisk, view)
	if err != nil {
		t.Fatalf("staleReason() error = %v", err)
	}
	if want := StaleSourceMissing + ": ../README.md"; reason != want {
		t.Fatalf("staleReason() = %q, want %q for a path outside the project", reason, want)
	}
}
