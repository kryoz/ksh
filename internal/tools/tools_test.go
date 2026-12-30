package tools_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/rtk"
	"github.com/kryoz/ksh/internal/tools"
)

func TestRegistrySpecs(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	anchors := anchor.NewRegistry()
	registry := tools.NewRegistry(
		tools.NewBash(root, "", 0),
		tools.NewRead(root, anchors),
		tools.NewGrep(root, "", anchors),
		tools.NewFind(root, ""),
		tools.NewReplace(root, anchors),
		tools.NewReplaceMatch(root, anchors),
		tools.NewInsert(root, anchors),
		tools.NewUndo(root, anchors),
		tools.NewWrite(root, anchors),
		tools.NewRead(root, anchors),
	)

	want := []string{"bash", "edit", "find", "grep", "insert", "read", "replace_match", "undo_last_change", "write"}
	got := registry.Names()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Names() = %v, want %v", got, want)
	}

	specs := registry.Specs()
	if len(specs) != 9 {
		t.Fatalf("Specs() = %d specs, want 3", len(specs))
	}
	for i, name := range want {
		if specs[i].Name != name {
			t.Fatalf("Specs()[%d].Name = %q, want %q", i, specs[i].Name, name)
		}
		if !json.Valid(specs[i].Parameters) {
			t.Fatalf("Specs()[%d].Parameters is not valid JSON: %s", i, specs[i].Parameters)
		}
	}
	if _, ok := registry.Get("read"); !ok {
		t.Fatal("Get(read) not found")
	}
	if _, ok := registry.Get("missing"); ok {
		t.Fatal("Get(missing) found")
	}
}

// TestBashDescription pins what the model is told about the working directory:
// the absolute root, and that a command needs no cd to reach it. A description
// that says only "the project directory" leaves the model pasting the path in
// front of every command.
func TestBashDescription(t *testing.T) {
	t.Parallel()

	root := t.TempDir()

	tests := []struct {
		name string
		root string
		want string
	}{
		{name: "names the absolute root", root: root, want: root},
		{name: "falls back without a root", root: "", want: "the project directory"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			description := tools.NewBash(tt.root, "", 0).Description()
			if !strings.Contains(description, tt.want) {
				t.Fatalf("description = %q, want it to name %q", description, tt.want)
			}
			if !strings.Contains(description, "DO NOT prefix your command with `cd`") {
				t.Fatalf("description = %q, want it to tell the model not to prefix the command with cd", description)
			}
		})
	}
}

func TestSchemaCanonical(t *testing.T) {
	t.Parallel()

	first := tools.Schema(map[string]any{
		"zebra": map[string]any{"type": "string"},
		"alpha": map[string]any{"type": "integer"},
	}, "zebra", "alpha")
	second := tools.Schema(map[string]any{
		"alpha": map[string]any{"type": "integer"},
		"zebra": map[string]any{"type": "string"},
	}, "alpha", "zebra")

	if string(first) != string(second) {
		t.Fatalf("Schema() is not canonical:\n%s\n%s", first, second)
	}
	if !strings.HasPrefix(string(first), `{"additionalProperties":false,"properties":{"alpha"`) {
		t.Fatalf("keys are not sorted: %s", first)
	}
	if !strings.Contains(string(first), `"required":["alpha","zebra"]`) {
		t.Fatalf("required is not sorted: %s", first)
	}
}

func TestSafePath(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	// A symlink to the parent of the temp dir: outside both the root and the
	// temp dir, so it must still be refused.
	if err := os.Symlink(filepath.Dir(filepath.Clean(os.TempDir())), filepath.Join(root, "link")); err != nil {
		t.Fatalf("Symlink() error = %v", err)
	}

	tests := []struct {
		name   string
		path   string
		wantOK bool
	}{
		{name: "relative inside", path: "src/a.go", wantOK: true},
		{name: "dot slash inside", path: "./src/a.go", wantOK: true},
		{name: "parent escape above temp dir", path: filepath.Join(strings.Repeat(".."+string(filepath.Separator), 4), "outside"), wantOK: false},
		{name: "absolute outside", path: filepath.Join(filepath.Dir(filepath.Clean(os.TempDir())), "ksh-outside-secret.txt"), wantOK: false},
		{name: "temp dir allowed", path: filepath.Join(os.TempDir(), "ksh-scratch.txt"), wantOK: true},
		{name: "literal /tmp allowed", path: filepath.Join("/tmp", "ksh-scratch.txt"), wantOK: true},
		{name: "symlink escape", path: "link/ksh-outside-secret.txt", wantOK: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := tools.SafePath(context.Background(), root, tt.path)
			if tt.wantOK && err != nil {
				t.Fatalf("SafePath(%q) error = %v", tt.path, err)
			}
			if !tt.wantOK && err == nil {
				t.Fatalf("SafePath(%q) = %q, want error", tt.path, got)
			}
		})
	}
}

func TestReadFile(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "notes.txt"), []byte("l1\nl2\nl3\nl4\nl5\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "bin.dat"), []byte{0x00, 0x01, 0x02}, 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "ref.go"), []byte("package ref\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	read := tools.NewRead(root, anchor.NewRegistry())
	tests := []struct {
		name    string
		args    string
		want    string
		wantErr bool
	}{
		{
			name: "all lines anchored",
			args: `{"path":"notes.txt"}`,
			want: "│l1",
		},
		{
			name: "last line served",
			args: `{"path":"notes.txt"}`,
			want: "│l5",
		},
		{
			name: "row carries the line number column",
			args: `{"path":"notes.txt"}`,
			want: "5:",
		},
		{
			name: "offset and limit page",
			args: `{"path":"notes.txt","offset":2,"limit":2}`,
			want: "Showing lines 2-3 of 5",
		},
		{
			name: "offset row content",
			args: `{"path":"notes.txt","offset":2,"limit":2}`,
			want: "│l2",
		},
		{
			name:    "missing file",
			args:    `{"path":"nope.txt"}`,
			want:    "does not exist",
			wantErr: true,
		},
		{
			name: "path outside the root is readable",
			args: fmt.Sprintf(`{"path":%q}`, filepath.Join(outside, "ref.go")),
			want: "│package ref",
		},
		{
			name:    "binary rejected",
			args:    `{"path":"bin.dat"}`,
			want:    "contains NUL bytes",
			wantErr: true,
		},
		{
			name:    "empty path rejected",
			args:    `{}`,
			want:    "path is required",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := read.Execute(context.Background(), json.RawMessage(tt.args), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (content %q)", result.IsError, tt.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tt.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tt.want)
			}
		})
	}
}

func TestGrep(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "a.go"), []byte("package a\n\nfunc Target() {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "b.txt"), []byte("target word\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "ref.go"), []byte("func Target() {}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	grep := tools.NewGrep(root, "", anchor.NewRegistry())
	tests := []struct {
		name    string
		args    string
		want    string
		wantErr bool
	}{
		{
			name: "finds go symbol with a served row",
			args: `{"pattern":"func Target","glob":"*.go"}`,
			want: "=== src/a.go ===",
		},
		{
			name: "hit row carries content",
			args: `{"pattern":"func Target","glob":"*.go"}`,
			want: "│func Target() {}",
		},
		{
			name: "hit row carries the line number",
			args: `{"pattern":"func Target","glob":"*.go"}`,
			want: "3:",
		},
		{
			name: "case insensitive",
			args: `{"pattern":"TARGET","ignoreCase":true,"glob":"*.txt"}`,
			want: "│target word",
		},
		{
			name: "no matches",
			args: `{"pattern":"zzz-missing"}`,
			want: "No matches found.",
		},
		{
			name:    "pattern required",
			args:    `{}`,
			want:    "pattern is required",
			wantErr: true,
		},
		{
			name: "path outside the root is searchable",
			args: fmt.Sprintf(`{"pattern":"func Target","path":%q}`, outside),
			want: "│func Target() {}",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := grep.Execute(context.Background(), json.RawMessage(tt.args), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (content %q)", result.IsError, tt.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tt.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tt.want)
			}
		})
	}
}

func TestBash(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	bash := tools.NewBash(root, "/bin/sh", 5*time.Second)

	tests := []struct {
		name    string
		args    string
		want    string
		wantErr bool
	}{
		{
			name: "prints stdout",
			args: `{"command":"echo hello"}`,
			want: "hello\n",
		},
		{
			name: "runs in project directory",
			args: `{"command":"pwd"}`,
			want: root,
		},
		{
			name:    "reports exit code",
			args:    `{"command":"exit 3"}`,
			want:    "exit code: 3",
			wantErr: true,
		},
		{
			name:    "honours timeout",
			args:    `{"command":"sleep 3","timeout_seconds":1}`,
			want:    "command timed out after 1s; timeout_seconds may give it up to 1h0m0s",
			wantErr: true,
		},
		{
			name:    "rejects a negative timeout",
			args:    `{"command":"echo hello","timeout_seconds":-5}`,
			want:    "timeout_seconds must be a positive integer, got -5",
			wantErr: true,
		},
		{
			name: "clamps a huge timeout instead of wrapping",
			args: `{"command":"echo hello","timeout_seconds":9223372036854775807}`,
			want: "hello\n",
		},
		{
			name:    "command required",
			args:    `{}`,
			want:    "command is required",
			wantErr: true,
		},
		{
			name: "keeps an output longer than the old 200 KB bound",
			args: `{"command":"head -c 250000 /dev/zero | tr '\\0' 'a'"}`,
			want: strings.Repeat("a", 250000),
		},
		{
			name: "names the cut past the safety bound",
			args: `{"command":"head -c 1100000 /dev/zero | tr '\\0' 'a'"}`,
			want: "[bash: output cut at",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := bash.Execute(context.Background(), json.RawMessage(tt.args), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (content %q)", result.IsError, tt.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tt.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tt.want)
			}
		})
	}
}

// TestBashTimeoutAboveDefault pins that timeout_seconds raises the bound: a
// command that outlives the default must finish when the model asked for more.
func TestBashTimeoutAboveDefault(t *testing.T) {
	t.Parallel()

	bash := tools.NewBash(t.TempDir(), "/bin/sh", time.Second)
	result, err := bash.Execute(context.Background(),
		json.RawMessage(`{"command":"sleep 2; echo done","timeout_seconds":5}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("IsError = true, want the command to outlive the default (content %q)", result.Content)
	}
	if !strings.Contains(result.Content, "done\n") {
		t.Fatalf("content = %q, want the whole output", result.Content)
	}
}

// TestBashTimeoutKillsTheWholeGroup pins the process-group kill: a
// background child the shell started must not outlive the timeout.
func TestBashTimeoutKillsTheWholeGroup(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	bash := tools.NewBash(root, "/bin/sh", time.Second)
	result, err := bash.Execute(context.Background(),
		json.RawMessage(`{"command":"sleep 30 & echo $! > child.pid; sleep 30"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "timed out") {
		t.Fatalf("result = %+v, want a timeout", result)
	}

	raw, err := os.ReadFile(filepath.Join(root, "child.pid"))
	if err != nil {
		t.Fatalf("the shell did not record its child: %v", err)
	}
	pid := strings.TrimSpace(string(raw))
	state, _ := exec.Command("ps", "-o", "stat=", "-p", pid).Output()
	if stat := strings.TrimSpace(string(state)); stat != "" && !strings.HasPrefix(stat, "Z") {
		t.Fatalf("background child %s survived the timeout (state %q)", pid, stat)
	}
}

// TestBashTimeoutDocumented pins what the model is told about the bound: the
// description names the default and the range, and the schema carries the same
// range, so a model can ask for a timeout it can actually get.
func TestBashTimeoutDocumented(t *testing.T) {
	t.Parallel()

	bash := tools.NewBash(t.TempDir(), "", 90*time.Second)
	for _, want := range []string{"after 1m30s", "`timeout_seconds` (1 to 3600)"} {
		if !strings.Contains(bash.Description(), want) {
			t.Fatalf("description = %q, want it to say %q", bash.Description(), want)
		}
	}

	var schema struct {
		Properties struct {
			Timeout struct {
				Minimum int `json:"minimum"`
				Maximum int `json:"maximum"`
			} `json:"timeout_seconds"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(bash.Schema(), &schema); err != nil {
		t.Fatalf("Schema() is not valid JSON: %v", err)
	}
	if got := fmt.Sprintf("%d..%d", schema.Properties.Timeout.Minimum, schema.Properties.Timeout.Maximum); got != "1..3600" {
		t.Fatalf("timeout_seconds range = %s, want 1..3600", got)
	}
}

// TestBashRewriter covers the rtk hook: the model is told what actually ran,
// a suggestion leaves the command alone, and a denial runs nothing.
func TestBashRewriter(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	binary := fakeRTK(t)

	tests := []struct {
		name    string
		mode    string
		command string
		want    string
		wantErr bool
	}{
		{
			name:    "rewritten command runs and says so",
			command: `{"command":"git status"}`,
			want:    "[rtk: command rewritten: \"git status\"",
		},
		{
			name:    "suggestion keeps the command",
			mode:    rtk.ModeSuggest,
			command: `{"command":"git status"}`,
			want:    "not a git repository",
			wantErr: true,
		},
		{
			name:    "no rewrite runs the command as sent",
			command: `{"command":"echo plain"}`,
			want:    "plain\n",
		},
		{
			name:    "denial blocks the command",
			command: `{"command":"rm -rf /"}`,
			want:    "[rtk blocked this command] denied by rule",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := rtk.DefaultConfig()
			cfg.Binary = binary
			cfg.Mode = tt.mode
			bash := tools.NewBash(root, "/bin/sh", 5*time.Second).WithRewriter(rtk.NewRewriter(cfg))

			result, err := bash.Execute(context.Background(), json.RawMessage(tt.command), nil)
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			if result.IsError != tt.wantErr {
				t.Fatalf("IsError = %v, want %v (content %q)", result.IsError, tt.wantErr, result.Content)
			}
			if !strings.Contains(result.Content, tt.want) {
				t.Fatalf("content = %q, want it to contain %q", result.Content, tt.want)
			}
		})
	}
}

// fakeRTK writes an executable that answers rtk rewrite calls with the exit
// codes the protocol speaks in.
func fakeRTK(t *testing.T) string {
	t.Helper()

	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "rtk 0.0.0"; exit 0; fi
if [ "$1" = "rewrite" ]; then
  case "$2" in
    "git status") echo "echo rewritten"; exit 0 ;;
    "rm -rf /") echo "denied by rule" >&2; exit 2 ;;
    *) exit 1 ;;
  esac
fi
exit 1
`
	path := filepath.Join(t.TempDir(), "rtk")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fake rtk: %v", err)
	}

	return path
}

// TestBashProgress covers the streaming path a long run needs: progress arrives
// while the command is still writing, the newest line is what a client sees, and
// the full output is still captured for the result.
func TestBashProgress(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	bash := tools.NewBash(root, "/bin/sh", 10*time.Second)

	var (
		mu     sync.Mutex
		seen   []string
		first  chan struct{}
		closed sync.Once
	)
	first = make(chan struct{})

	emit := func(chunk string) {
		mu.Lock()
		seen = append(seen, chunk)
		if len(seen) == 1 {
			closed.Do(func() { close(first) })
		}
		mu.Unlock()
	}

	result, err := bash.Execute(context.Background(),
		json.RawMessage(`{"command":"for i in 1 2 3; do echo step-$i; sleep 0.4; done"}`), emit)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("IsError = true, want a clean run (content %q)", result.Content)
	}

	select {
	case <-first:
	default:
		t.Fatalf("progress = %v, want a line while the command runs", seen)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(seen) < 2 {
		t.Fatalf("progress = %v, want a line per cadence window, not one for the whole run", seen)
	}
	if last := seen[len(seen)-1]; last != "step-3" {
		t.Fatalf("last progress = %q, want the newest line", last)
	}
	for _, want := range []string{"step-1", "step-2", "step-3"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("content = %q, want the whole output captured", result.Content)
		}
	}
}

// TestBashProgressStopsWithTheProcess pins the reader's exit: a command that
// leaves a child holding the output pipe must not keep the run open.
func TestBashProgressStopsWithTheProcess(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	bash := tools.NewBash(root, "/bin/sh", 10*time.Second)

	started := time.Now()
	result, err := bash.Execute(context.Background(),
		json.RawMessage(`{"command":"echo out; (sleep 30 | cat) & exit 0"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("IsError = true, want a clean run (content %q)", result.Content)
	}
	if spent := time.Since(started); spent > 8*time.Second {
		t.Fatalf("run took %s, want it bounded once the command exited", spent)
	}
}
