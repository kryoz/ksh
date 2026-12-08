package lsp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeServer is the compiled test language server, built once per package run.
var fakeServer string

// TestMain builds the fake language server before the tests need it.
func TestMain(m *testing.M) {
	binary := filepath.Join(os.TempDir(), fmt.Sprintf("ksh-fakelsp-%d", os.Getpid()))
	build := exec.Command("go", "build", "-o", binary, "./testdata/fakelsp")
	build.Dir = projectDir()
	if out, err := build.CombinedOutput(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "building the fake language server: %v\n%s\n", err, out)
		os.Exit(1)
	}
	fakeServer = binary

	code := m.Run()
	_ = os.Remove(binary)
	os.Exit(code)
}

// projectDir returns the package directory, which is the working directory of
// the test process.
func projectDir() string {
	wd, err := os.Getwd()
	if err != nil {
		return "."
	}

	return wd
}

// fastSettle is the readiness bound used by tests: the fake server publishes
// after a short delay, so the waits are short and the suite stays quick.
func fastSettle() Settle {
	return Settle{
		Poll:     5 * time.Millisecond,
		Window:   30 * time.Millisecond,
		Deadline: 3 * time.Second,
		Absolute: 5 * time.Second,
	}
}

// newTestManager returns a manager whose only server is the fake binary,
// owning .go files inside a module root.
func newTestManager(t *testing.T, env map[string]string) (*Manager, string) {
	t.Helper()

	for key, value := range env {
		t.Setenv(key, value)
	}

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.test\n\ngo 1.27\n"), 0o600); err != nil {
		t.Fatalf("writing go.mod: %v", err)
	}

	config := DefaultConfig()
	config.Servers = map[string]ServerDef{
		"go": {
			Name:        "fake",
			Language:    "go",
			Command:     fakeServer,
			Extensions:  []string{".go"},
			RootMarkers: []string{"go.mod"},
		},
	}
	config.Timeouts.Initialize = 10 * time.Second

	manager := NewManager(root, config, true)
	t.Cleanup(func() { _ = manager.Close() })

	return manager, root
}

// writeGoFile creates a file inside the test project.
func writeGoFile(t *testing.T, root, name, content string) string {
	t.Helper()

	path := filepath.Join(root, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("creating directory: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}

	return path
}

func TestCheckReportsDiagnostics(t *testing.T) {
	t.Parallel()

	manager, root := newTestManager(t, nil)
	writeGoFile(t, root, "pkg/a.go", "package a\nvar BAD = 1\n")

	report, owned, err := manager.Check(context.Background(), "pkg/a.go", fastSettle())
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !owned {
		t.Fatal("Check() owned = false, want the fake server to own .go")
	}

	want := []string{
		"pkg/a.go: 2 diagnostics",
		"error [fake:E001] 2:1 undefined: nope second line of the report",
		"warning [fake] 4:5 declared and not used",
	}
	for _, fragment := range want {
		if !strings.Contains(report, fragment) {
			t.Fatalf("report = %q, want it to contain %q", report, fragment)
		}
	}
}

func TestCheckCleanFile(t *testing.T) {
	t.Parallel()

	manager, root := newTestManager(t, nil)
	writeGoFile(t, root, "a.go", "package a\n")

	report, _, err := manager.Check(context.Background(), "a.go", fastSettle())
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if report != "a.go: 0 diagnostics: clean" {
		t.Fatalf("report = %q, want the clean wording", report)
	}
}

func TestCheckAnswersServerRequests(t *testing.T) {
	// The fake server asks the client for configuration before it publishes.
	// A client that refuses server requests leaves it stuck, and the check
	// returns no report at all.
	manager, root := newTestManager(t, map[string]string{"FAKE_LSP_ASKS": "1"})
	writeGoFile(t, root, "a.go", "package a\nvar BAD = 1\n")

	report, _, err := manager.Check(context.Background(), "a.go", fastSettle())
	if err != nil {
		t.Fatalf("Check() error = %v", err)
	}
	if !strings.Contains(report, "error [fake:E001]") {
		t.Fatalf("report = %q, want diagnostics after the configuration request", report)
	}
}

func TestCheckRechecksAfterEdit(t *testing.T) {
	t.Parallel()

	manager, root := newTestManager(t, nil)
	writeGoFile(t, root, "a.go", "package a\nvar BAD = 1\n")

	first, _, err := manager.Check(context.Background(), "a.go", fastSettle())
	if err != nil {
		t.Fatalf("first Check() error = %v", err)
	}
	if !strings.Contains(first, "error [fake:E001]") {
		t.Fatalf("first report = %q, want a diagnostic", first)
	}

	writeGoFile(t, root, "a.go", "package a\nvar GOOD = 1\n")

	second, _, err := manager.Check(context.Background(), "a.go", fastSettle())
	if err != nil {
		t.Fatalf("second Check() error = %v", err)
	}
	if second != "a.go: 0 diagnostics: clean" {
		t.Fatalf("second report = %q, want the fix to be seen", second)
	}
}

func TestCheckRefusesUnownedFile(t *testing.T) {
	t.Parallel()

	manager, root := newTestManager(t, nil)
	writeGoFile(t, root, "notes.txt", "hello\n")

	_, owned, err := manager.Check(context.Background(), "notes.txt", fastSettle())
	if !errors.Is(err, ErrNoServer) {
		t.Fatalf("Check() error = %v, want ErrNoServer for a file no server owns", err)
	}
	if owned {
		t.Fatal("Check() owned = true for .txt")
	}
}

func TestCheckDisabledWhenUntrusted(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	config := DefaultConfig()
	config.Servers = map[string]ServerDef{
		"go": {Name: "fake", Language: "go", Command: fakeServer, Extensions: []string{".go"}},
	}

	manager := NewManager(root, config, false)
	defer func() { _ = manager.Close() }()

	if _, _, err := manager.Check(context.Background(), "a.go", fastSettle()); !errors.Is(err, ErrDisabled) {
		t.Fatalf("Check() error = %v, want ErrDisabled in an untrusted project", err)
	}
}

func TestCheckReportsMissingServer(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	config := DefaultConfig()
	config.Servers = map[string]ServerDef{
		"go": {
			Name:        "missing",
			Language:    "go",
			Command:     "ksh-no-such-language-server",
			Extensions:  []string{".go"},
			RootMarkers: []string{"go.mod"},
		},
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatalf("writing go.mod: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatalf("writing a.go: %v", err)
	}

	manager := NewManager(root, config, true)
	defer func() { _ = manager.Close() }()

	_, _, err := manager.Check(context.Background(), "a.go", fastSettle())
	if err == nil || !strings.Contains(err.Error(), "is not in PATH") {
		t.Fatalf("Check() error = %v, want the missing command to be named", err)
	}
}

func TestRootForStopsAtMarker(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	nested := filepath.Join(root, "a", "b", "c")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatalf("creating nested directory: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o600); err != nil {
		t.Fatalf("writing go.mod: %v", err)
	}

	manager := NewManager(root, DefaultConfig(), true)
	defer func() { _ = manager.Close() }()

	if got := manager.rootFor(nested, []string{"go.mod"}); got != root {
		t.Fatalf("rootFor() = %q, want %q", got, root)
	}

	// Without a marker above the file, the walk stops at the project root and
	// the file's own directory is used: a narrow root is the safe default.
	if got := manager.rootFor(nested, []string{"Cargo.toml"}); got != nested {
		t.Fatalf("rootFor() = %q, want the file directory %q", got, nested)
	}
}

func TestRenderDistinguishesUnknownFromClean(t *testing.T) {
	t.Parallel()

	if got := Render("a.go", nil, true, 10); !strings.Contains(got, "has not been checked") {
		t.Fatalf("Render(nil) = %q, want the not-checked wording", got)
	}
	if got := Render("a.go", &FileDiagnostics{}, true, 10); !strings.HasSuffix(got, "clean") {
		t.Fatalf("Render(empty) = %q, want the clean wording", got)
	}
	stale := Render("a.go", &FileDiagnostics{Items: []Diagnostic{{Severity: 1, Message: "boom"}}}, false, 10)
	if !strings.Contains(stale, "previous check") {
		t.Fatalf("Render(stale) = %q, want the stale wording", stale)
	}
}

func TestRenderTruncatesLongReports(t *testing.T) {
	t.Parallel()

	items := make([]Diagnostic, 0, 5)
	for range 5 {
		items = append(items, Diagnostic{Severity: 1, Message: "problem"})
	}

	got := Render("a.go", &FileDiagnostics{Items: items}, true, 2)
	if !strings.Contains(got, "3 more") {
		t.Fatalf("Render() = %q, want the remainder counted", got)
	}
	if lines := strings.Count(got, "\n"); lines != 3 {
		t.Fatalf("Render() has %d extra lines, want two diagnostics plus the count", lines)
	}
}

func TestConfigServerForExtension(t *testing.T) {
	t.Parallel()

	config := DefaultConfig()

	cases := []struct {
		ext  string
		name string
	}{
		{ext: ".go", name: "gopls"},
		{ext: ".GO", name: "gopls"},
		{ext: ".tsx", name: "typescript-language-server"},
		{ext: ".rs", name: "rust-analyzer"},
		{ext: ".md", name: ""},
	}
	for _, tc := range cases {
		def, ok := config.ServerFor(tc.ext)
		if tc.name == "" {
			if ok {
				t.Fatalf("serverFor(%q) = %q, want no server", tc.ext, def.Name)
			}

			continue
		}
		if !ok || def.Name != tc.name {
			t.Fatalf("serverFor(%q) = %q, want %q", tc.ext, def.Name, tc.name)
		}
	}
}

// TestInitializeArgumentShape guards the handshake: gopls refuses initialize
// when clientInfo is a string, and the failure looks like a broken server.
func TestInitializeArgumentShape(t *testing.T) {
	t.Parallel()

	raw, err := json.Marshal(clientCapabilities("file:///tmp/project", 4242))
	if err != nil {
		t.Fatalf("marshalling the initialize argument: %v", err)
	}

	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decoding the initialize argument: %v", err)
	}

	info, ok := decoded["clientInfo"].(map[string]any)
	if !ok || info["name"] != "ksh" {
		t.Fatalf("clientInfo = %v, want an object with the client name", decoded["clientInfo"])
	}
	if decoded["processId"] != float64(4242) {
		t.Fatalf("processId = %v, want the caller's pid", decoded["processId"])
	}
	if decoded["rootUri"] != "file:///tmp/project" {
		t.Fatalf("rootUri = %v, want the workspace root", decoded["rootUri"])
	}
}

func TestConfigDefaultsFillZeroFields(t *testing.T) {
	t.Parallel()

	config := Config{Enabled: true, Servers: map[string]ServerDef{"go": {Name: "own", Command: "gopls", Extensions: []string{".go"}}}}
	got := config.withDefaults()

	if got.MaxPerFile != 40 {
		t.Fatalf("MaxPerFile = %d, want the default", got.MaxPerFile)
	}
	if got.Settle.Window != DefaultSettle().Window {
		t.Fatalf("Settle.Window = %v, want the default", got.Settle.Window)
	}
	if got.CheckSettle.Deadline != DefaultCheckSettle().Deadline {
		t.Fatalf("CheckSettle.Deadline = %v, want the default", got.CheckSettle.Deadline)
	}
	if len(got.Servers) != 1 || got.Servers["go"].Name != "own" {
		t.Fatalf("Servers = %v, want the configured map kept", got.Servers)
	}
}

// TestServerStartFailureIsRemembered pins the breaker: a server whose command is
// missing is not started again for every file the model edits, so the harness
// pays one lookup and the model hears the same reason every time.
func TestServerStartFailureIsRemembered(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	config := DefaultConfig()
	config.Servers = map[string]ServerDef{
		"go": {Name: "ghost", Language: "go", Command: "ksh-ghost-lsp", Extensions: []string{".go"}},
	}
	manager := NewManager(root, config, true)
	defer func() { _ = manager.Close() }()

	path := filepath.Join(root, "a.go")
	if err := os.WriteFile(path, []byte("package a\n"), 0o600); err != nil {
		t.Fatalf("writing the file: %v", err)
	}

	_, owned, firstErr := manager.Check(context.Background(), path, fastSettle())
	if !owned || firstErr == nil || !strings.Contains(firstErr.Error(), "not in PATH") {
		t.Fatalf("first check = (%v, %v), want a start failure naming PATH", owned, firstErr)
	}

	_, _, secondErr := manager.Check(context.Background(), path, fastSettle())
	if secondErr == nil || secondErr.Error() != firstErr.Error() {
		t.Fatalf("second check = %v, want the remembered %v", secondErr, firstErr)
	}
	if len(manager.servers) != 0 {
		t.Fatalf("servers = %d, want none started", len(manager.servers))
	}
}
