package memory

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// benchProject writes 5000 records with sources, the scale the acceptance
// criteria name: the check of the stage has to stay in milliseconds and a
// reindex in two seconds on this many.
func benchProject(b *testing.B, sources int) (*Service, string) {
	b.Helper()

	root := b.TempDir()
	for index := 0; index < sources; index++ {
		path := filepath.Join(root, fmt.Sprintf("source-%d.sql", index%50))
		if err := os.WriteFile(path, []byte(fmt.Sprintf("select %d;\n", index)), 0o600); err != nil {
			b.Fatalf("WriteFile() error = %v", err)
		}
	}

	cfg := DefaultConfig()
	cfg.Recall.Mode = ModeDelta
	store := NewFileStore(filepath.Join(root, cfg.Root))
	index, err := NewIndex(filepath.Join(root, cfg.Root))
	if err != nil {
		b.Fatalf("NewIndex() error = %v", err)
	}
	b.Cleanup(func() { _ = index.Close() })

	service := NewService(cfg, store, index, NewGate(cfg.Gate, root), nil, root)
	b.Cleanup(func() { _ = service.Close() })

	for index := 0; index < 5000; index++ {
		proposal := goodProposal()
		proposal.Key = fmt.Sprintf("bench-%d", index)
		proposal.Sources = []Source{{Path: fmt.Sprintf("source-%d.sql", index%50)}}
		if _, violations, err := service.Remember(context.Background(), proposal); err != nil {
			b.Fatalf("Remember() error = %v", err)
		} else if len(violations) != 0 {
			b.Fatalf("Remember() violations = %+v, want none", violations)
		}
	}

	return service, root
}

// BenchmarkStaleCheck is the review list: every active note against the disk.
func BenchmarkStaleCheck(b *testing.B) {
	service, _ := benchProject(b, 50)

	b.ResetTimer()

	for range b.N {
		stale, err := service.Stale(context.Background())
		if err != nil {
			b.Fatalf("Stale() error = %v", err)
		}
		if len(stale) != 0 {
			b.Fatalf("Stale() = %d records, want none", len(stale))
		}
	}
}

// BenchmarkReindex is the recovery of a deleted index.
func BenchmarkReindex(b *testing.B) {
	service, _ := benchProject(b, 50)

	b.ResetTimer()

	for range b.N {
		if err := service.Reindex(context.Background()); err != nil {
			b.Fatalf("Reindex() error = %v", err)
		}
	}
}
