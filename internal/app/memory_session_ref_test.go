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
	sess, err := session.Open(filepath.Join(dir, "old.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	entry, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "fact"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	_ = sess.Close()

	src := memorySource{sessionsDir: dir}
	got, err := src.resolveSessionRef("old.db#1")
	if err != nil {
		t.Fatalf("resolveSessionRef() error = %v", err)
	}
	if got != "old.db#"+entry.ID {
		t.Fatalf("resolveSessionRef() = %q, want %q", got, "old.db#"+entry.ID)
	}
	if _, err := src.resolveSessionRef("old.db#2"); err == nil {
		t.Fatal("resolveSessionRef(old.db#2) = nil error, want no entry")
	}
	if _, err := src.resolveSessionRef("old.db#" + entry.ID); err != nil {
		t.Fatalf("resolveSessionRef by id error = %v", err)
	}
	if _, err := src.resolveSessionRef("old.db#1700000000000000000-abc123"); err == nil || !strings.Contains(err.Error(), "no entry") {
		t.Fatalf("resolveSessionRef unknown id error = %v, want no entry", err)
	}
}
