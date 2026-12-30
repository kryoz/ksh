package app

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestResolveSessionRefNumeric(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "project.db")
	sess, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	entry, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "fact"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	sessID := sess.ID()
	_ = sess.Close()

	src := memorySource{sessionsDir: dir}
	canonical := "project.db#" + sessID + "#" + entry.ID
	got, err := src.resolveSessionRef("project.db#" + sessID + "#1")
	if err != nil {
		t.Fatalf("resolveSessionRef() error = %v", err)
	}
	if got != canonical {
		t.Fatalf("resolveSessionRef() = %q, want %q", got, canonical)
	}
	if _, err := src.resolveSessionRef("project.db#" + sessID + "#2"); err == nil {
		t.Fatal("resolveSessionRef(index 2) = nil error, want no entry")
	}
	if got, err := src.resolveSessionRef("project.db#" + sessID + "#" + entry.ID); err != nil || got != canonical {
		t.Fatalf("resolveSessionRef by id = %q, %v, want %q", got, err, canonical)
	}
	if _, err := src.resolveSessionRef("project.db#" + sessID + "#1700000000000000000-abc123"); err == nil || !strings.Contains(err.Error(), "no entry") {
		t.Fatalf("resolveSessionRef unknown id error = %v, want no entry", err)
	}
}
