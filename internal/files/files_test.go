package files_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/files"
)

// TestLoaderListsTheProject walks a real tree: the paths come back relative,
// .git stays out, and nothing escapes the root.
func TestLoaderListsTheProject(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, path := range []string{"internal/tui/model.go", "docs/DESIGN.md", ".git/config"} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	paths, err := files.New(root, "rg-missing-from-this-test").Load(context.Background())
	if err != nil {
		t.Fatalf("load: %v", err)
	}

	joined := strings.Join(paths, "\n")
	if !strings.Contains(joined, "internal/tui/model.go") || !strings.Contains(joined, "docs/DESIGN.md") {
		t.Fatalf("paths = %v, want the project files", paths)
	}
	if strings.Contains(joined, ".git") {
		t.Fatalf("paths = %v, want .git skipped", paths)
	}
}

// TestLoaderNeedsARoot keeps an empty root from walking the file system.
func TestLoaderNeedsARoot(t *testing.T) {
	t.Parallel()

	if _, err := files.New("", "rg-missing-from-this-test").Load(context.Background()); err == nil {
		t.Fatal("Load() error = nil, want the missing root reported")
	}
}

// TestLoaderStopsWithTheContext pins the promise the list_files command makes its
// client: a cancelled listing answers with the cancellation on both paths, so a
// client that hangs up is not answered by a scan that ran to the end.
func TestLoaderStopsWithTheContext(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	tests := []struct {
		name   string
		binary string
	}{
		{name: "ripgrep scan", binary: "rg"},
		{name: "walk fallback", binary: "rg-missing-from-this-test"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			if _, err := files.New(root, tc.binary).Load(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("Load() error = %v, want the cancellation reported", err)
			}
		})
	}
}
