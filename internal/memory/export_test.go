package memory

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// TestTheMemoryReportsTheSameWithAnExporter pins the rule that the core depends
// on the Recorder interface and not on an exporter: the same writes leave the
// same numbers whether the project exports them or not, and the exposition of
// the one that does carries them.
func TestTheMemoryReportsTheSameWithAnExporter(t *testing.T) {
	tests := []struct {
		name     string
		recorder func() obs.Recorder
	}{
		{name: "counters", recorder: func() obs.Recorder { return obs.NewCounters() }},
		{name: "exporter", recorder: func() obs.Recorder { return obs.NewPromRecorder("demo") }},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, "kept.sql"), []byte("select 1;\n"), 0o600); err != nil {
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

			recorder := test.recorder()
			service := NewService(cfg, store, index, NewGate(cfg.Gate, root), recorder, root)
			t.Cleanup(func() { _ = service.Close() })

			proposal := goodProposal()
			proposal.Sources = []Source{{Path: "kept.sql"}}
			if _, violations, err := service.Remember(context.Background(), proposal); err != nil {
				t.Fatalf("Remember() error = %v", err)
			} else if len(violations) != 0 {
				t.Fatalf("Remember() violations = %+v, want none", violations)
			}
			if _, err := service.BeforeTurn(context.Background(), "turn-1", "миграции"); err != nil {
				t.Fatalf("BeforeTurn() error = %v", err)
			}

			// A proposal of the agent is a write attempt and carries its fate;
			// the human's own write is not one.
			agent := goodProposal()
			agent.Key = "agent-write"
			if _, err := service.Propose(context.Background(), "tool", agent); err != nil {
				t.Fatalf("Propose() error = %v", err)
			}

			stats := service.Stats()
			if stats.ProposalsAccepted != 1 {
				t.Fatalf("Stats().ProposalsAccepted = %d, want one", stats.ProposalsAccepted)
			}
			if stats.RecallsHit != 1 {
				t.Fatalf("Stats().RecallsHit = %d, want one", stats.RecallsHit)
			}

			prom, ok := recorder.(*obs.PromRecorder)
			if !ok {
				return
			}

			var out bytes.Buffer
			if err := prom.Write(&out); err != nil {
				t.Fatalf("Write() error = %v", err)
			}
			for _, want := range []string{
				`agentmem_proposals_total{project="demo",channel="tool",result="accepted"} 1`,
				`agentmem_recall_total{project="demo",result="hit"} 1`,
			} {
				if !strings.Contains(out.String(), want) {
					t.Fatalf("the exposition carries no %q:\n%s", want, out.String())
				}
			}
		})
	}
}
