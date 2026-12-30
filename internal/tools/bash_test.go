package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStripRootCD(t *testing.T) {
	t.Parallel()

	const root = "/work/proj"

	tests := []struct {
		name    string
		command string
		root    string
		want    string
		dropped bool
	}{
		{name: "drops the cd", command: "cd /work/proj && make build", root: root, want: "make build", dropped: true},
		{name: "drops a quoted root", command: `cd "/work/proj" && ls`, root: root, want: "ls", dropped: true},
		{name: "drops a single quoted root", command: `cd '/work/proj' && ls`, root: root, want: "ls", dropped: true},
		{name: "drops the dot", command: "cd . && ls", root: root, want: "ls", dropped: true},
		{name: "drops a semicolon separator", command: "cd /work/proj; ls", root: root, want: "ls", dropped: true},
		{name: "drops a newline separator", command: "cd /work/proj\nls", root: root, want: "ls", dropped: true},
		{name: "drops over leading spaces", command: "  cd /work/proj && ls", root: root, want: "ls", dropped: true},
		{name: "drops the prefix and keeps the rest", command: "cd /work/proj && cd sub && ls", root: root, want: "cd sub && ls", dropped: true},
		{name: "keeps another path", command: "cd /other && ls", root: root, want: "cd /other && ls"},
		{name: "keeps a relative path", command: "cd sub && ls", root: root, want: "cd sub && ls"},
		{name: "keeps an expanded path", command: `cd "$PWD" && ls`, root: root, want: `cd "$PWD" && ls`},
		{name: "keeps a bare cd", command: "cd /work/proj", root: root, want: "cd /work/proj"},
		{name: "keeps a redirected cd", command: "cd /work/proj 2>/dev/null && ls", root: root, want: "cd /work/proj 2>/dev/null && ls"},
		{name: "keeps an unterminated quote", command: `cd "/work/proj && ls`, root: root, want: `cd "/work/proj && ls`},
		{name: "keeps a command that starts with cd", command: "cdrift x", root: root, want: "cdrift x"},
		{name: "keeps a command that is not a cd", command: "cat cd.log", root: root, want: "cat cd.log"},
		{name: "keeps everything without a root", command: "cd . && ls", root: "", want: "cd . && ls"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			run, dropped := stripRootCD(tt.command, tt.root)
			if run != tt.want || dropped != tt.dropped {
				t.Fatalf("stripRootCD(%q, %q) = (%q, %v), want (%q, %v)",
					tt.command, tt.root, run, dropped, tt.want, tt.dropped)
			}
		})
	}
}

// TestBashRunsAfterTheStrip pins the wiring, not the helper: the command the
// model prefixes with a cd to the root runs from the root, and the model is told
// the prefix was dropped, which is the reply that can change its next command.
func TestBashRunsAfterTheStrip(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "mark"), []byte("ok"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	args, err := json.Marshal(map[string]any{"command": "cd " + root + " && cat mark"})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}

	res, err := NewBash(root, "", 0).Execute(context.Background(), args, nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.IsError {
		t.Fatalf("Execute() = %q, want the file read from the root", res.Content)
	}
	if !strings.Contains(res.Content, "dropped the leading cd") {
		t.Fatalf("Execute() = %q, want the model told the prefix was dropped", res.Content)
	}
	if got := strings.TrimSpace(res.Content); !strings.HasSuffix(got, "ok") {
		t.Fatalf("Execute() = %q, want the command to have run", got)
	}
}

// TestBashSaysNothingWithoutTheStrip pins the silence of the normal path: a
// command with no redundant prefix gets no notice.
func TestBashSaysNothingWithoutTheStrip(t *testing.T) {
	t.Parallel()

	args, err := json.Marshal(map[string]any{"command": "printf ok"})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}

	res, err := NewBash(t.TempDir(), "", 0).Execute(context.Background(), args, nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if res.Content != "ok" {
		t.Fatalf("Execute() = %q, want the plain output with no notice", res.Content)
	}
}
