package blackhole_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestRecallBySessionRef(t *testing.T) {
	dir := t.TempDir()
	old, err := session.Open(filepath.Join(dir, "old.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	entry, err := old.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "previous session fact"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	_ = old.Close()

	current, err := session.Open(filepath.Join(dir, "current.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = current.Close() }()

	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return current })
	got, err := feature.Recall(blackhole.Query{Text: "session:old.db#" + entry.ID})
	if err != nil {
		t.Fatalf("Recall() error = %v", err)
	}
	if !strings.Contains(got, "previous session fact") {
		t.Fatalf("Recall() = %q, want the old entry", got)
	}
}
