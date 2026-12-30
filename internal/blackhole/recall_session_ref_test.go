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
	dbPath := filepath.Join(dir, "project.db")
	old, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	entry, err := old.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "previous session fact"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	_ = old.Close()

	current, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = current.Close() }()

	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return current })
	ref := filepath.Base(old.DBPath()) + "#" + old.ID() + "#" + entry.ID
	got, err := feature.Recall(blackhole.Query{Text: "session:" + ref})
	if err != nil {
		t.Fatalf("Recall() error = %v", err)
	}
	if !strings.Contains(got, "previous session fact") {
		t.Fatalf("Recall() = %q, want the old entry", got)
	}
}
