package app

import (
	"context"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/lsp"
)

// TestFileChangedNamesAMissingCheck pins the post-edit feedback a model gets when
// no check ran: the reason, in words, once, and never a silent empty report that
// reads as a clean file.
func TestFileChangedNamesAMissingCheck(t *testing.T) {
	t.Parallel()

	config := lsp.Config{
		Enabled: true,
		Servers: map[string]lsp.ServerDef{
			"go": {Name: "ghost", Language: "go", Command: "ksh-ghost-lsp", Extensions: []string{".go"}},
		},
	}
	checks := &languageChecks{servers: lsp.NewManager(t.TempDir(), config, true)}
	defer func() { _ = checks.servers.Close() }()

	first := checks.FileChanged(context.Background(), "a.go")
	if !strings.Contains(first, "NOT checked") || !strings.Contains(first, "not in PATH") {
		t.Fatalf("first report = %q, want the failure named as an unchecked edit", first)
	}
	if second := checks.FileChanged(context.Background(), "a.go"); second != "" {
		t.Fatalf("second report = %q, want the reason announced once per session", second)
	}

	unowned := checks.FileChanged(context.Background(), "notes.md")
	if !strings.Contains(unowned, "no language server owns") || !strings.Contains(unowned, "NOT checked") {
		t.Fatalf("unowned report = %q, want the file named as unchecked", unowned)
	}
}

// TestFileChangedNamesDisabledChecks pins the same feedback for a project where
// checks are switched off: the model is told, once, that nothing is checked.
func TestFileChangedNamesDisabledChecks(t *testing.T) {
	t.Parallel()

	checks := &languageChecks{servers: lsp.NewManager(t.TempDir(), lsp.Config{Enabled: false}, false)}

	report := checks.FileChanged(context.Background(), "a.go")
	if !strings.Contains(report, "switched off") || !strings.Contains(report, "NOT checked") {
		t.Fatalf("report = %q, want the disabled checks named", report)
	}
	if again := checks.FileChanged(context.Background(), "b.go"); again != "" {
		t.Fatalf("second report = %q, want the reason announced once", again)
	}
}
