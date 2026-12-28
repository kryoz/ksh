package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/lsp"
	"github.com/kryoz/ksh/internal/tools"
)

// fakeChecks is a DiagnosticSource with canned answers. Files are keyed by
// base name because the tool hands the source an absolute path.
type fakeChecks struct {
	reports map[string]string
	errs    map[string]error
	seen    []string
}

// answer resolves a path to its canned report through the base name.
func (f *fakeChecks) answer(mode, path string) (string, bool, error) {
	key := filepath.Base(path)
	f.seen = append(f.seen, mode+":"+key)
	if err, ok := f.errs[key]; ok {
		return "", true, err
	}

	return f.reports[key], true, nil
}

// Check implements tools.DiagnosticSource.
func (f *fakeChecks) Check(_ context.Context, path string) (string, bool, error) {
	return f.answer("check:", path)
}

// Cached implements tools.DiagnosticSource.
func (f *fakeChecks) Cached(path string) (string, bool, error) {
	return f.answer("cached:", path)
}

func TestDiagnosticsToolReportsFindings(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := &fakeChecks{reports: map[string]string{
		"a.go": "a.go: 1 diagnostics:\nerror [gopls:invalidSyntax] 3:1 expected declaration",
	}}

	result, err := tools.NewDiagnostics(dir, source).Execute(context.Background(),
		json.RawMessage(`{"paths":["a.go"]}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v, want a successful report", result)
	}
	if !strings.Contains(result.Content, "invalidSyntax") {
		t.Fatalf("content = %q, want the diagnostic", result.Content)
	}
}

func TestDiagnosticsToolNamesUnownedFiles(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := &fakeChecks{errs: map[string]error{"notes.txt": fmt.Errorf("%w: x", lsp.ErrNoServer)}}

	result, err := tools.NewDiagnostics(dir, source).Execute(context.Background(),
		json.RawMessage(`{"paths":["notes.txt"]}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(result.Content, "no language server owns this file") {
		t.Fatalf("content = %q, want the not-checked wording", result.Content)
	}
	if result.IsError {
		t.Fatal("an unowned file is not a tool failure")
	}
}

func TestDiagnosticsToolModeCached(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := &fakeChecks{reports: map[string]string{"a.go": "a.go: 0 diagnostics: clean"}}

	if _, err := tools.NewDiagnostics(dir, source).Execute(context.Background(),
		json.RawMessage(`{"paths":["a.go"],"mode":"cached"}`), nil); err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if len(source.seen) != 1 || source.seen[0] != "cached::a.go" {
		t.Fatalf("calls = %v, want the cached path only", source.seen)
	}
}

func TestDiagnosticsToolRefusesEmptyPaths(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	result, err := tools.NewDiagnostics(dir, &fakeChecks{}).Execute(context.Background(),
		json.RawMessage(`{"paths":[]}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "missing paths") {
		t.Fatalf("result = %+v, want a refusal naming paths", result)
	}
}

func TestDiagnosticsToolRefusesEscape(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := &fakeChecks{reports: map[string]string{}}

	result, err := tools.NewDiagnostics(dir, source).Execute(context.Background(),
		json.RawMessage(`{"paths":["`+filepath.Join(filepath.Dir(filepath.Clean(os.TempDir())), "outside.go")+`"]}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(result.Content, "outside") && !strings.Contains(result.Content, "escapes") {
		t.Fatalf("content = %q, want the path refusal to be reported per file", result.Content)
	}
	if len(source.seen) != 0 {
		t.Fatalf("calls = %v, want no check for a refused path", source.seen)
	}
}

func TestDiagnosticsToolDisabledSource(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	source := &fakeChecks{errs: map[string]error{"a.go": errors.New("boom")}}

	result, err := tools.NewDiagnostics(dir, source).Execute(context.Background(),
		json.RawMessage(`{"paths":["a.go"]}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(result.Content, "boom") {
		t.Fatalf("content = %q, want the failure surfaced per file", result.Content)
	}
	if result.IsError {
		t.Fatal("a per-file failure is reported in the text, not as a tool error")
	}
}
