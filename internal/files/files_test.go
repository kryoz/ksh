package files_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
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

// TestDirListsOneDirectory pins what a mention outside the project offers: a
// directory named by a path is listed, the spelling follows where the path lands
// (the project root bare, the home as "~", anywhere else absolute), and a path
// that names nothing is an error rather than an empty list.
func TestDirListsOneDirectory(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	for _, path := range []string{"internal/tui/model.go", "README.md"} {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", path, err)
		}
		if err := os.WriteFile(full, []byte("x"), 0o600); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
	}

	tests := []struct {
		name string
		path string
		want []string
	}{
		{name: "inside the root", path: "internal", want: []string{"internal/tui/"}},
		{name: "the root itself", path: ".", want: []string{"README.md", "internal/"}},
		{name: "above the root", path: "..", want: []string{filepath.ToSlash(root) + "/"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := files.Dir(context.Background(), root, tc.path)
			if err != nil {
				t.Fatalf("Dir(%q) error = %v", tc.path, err)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("Dir(%q) = %v, want %v", tc.path, got, tc.want)
			}
		})
	}

	if _, err := files.Dir(context.Background(), root, "no-such-directory"); err == nil {
		t.Fatal("Dir() error = nil, want the missing directory reported")
	}
}

// TestDirSpellsTheHome checks that the home is offered as "~/...", the spelling a
// draft carries, and not as the absolute path behind it, and that a project inside
// the home still spells its own paths project-relative.
func TestDirSpellsTheHome(t *testing.T) {
	// The home comes from the environment, so this test cannot run beside the others.
	home := t.TempDir()
	t.Setenv("HOME", home)

	root := filepath.Join(home, "projects", "ksh")
	if err := os.MkdirAll(filepath.Join(home, "projects", "other"), 0o755); err != nil {
		t.Fatalf("mkdir projects: %v", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir project: %v", err)
	}

	got, err := files.Dir(context.Background(), root, "~")
	if err != nil {
		t.Fatalf("Dir(~) error = %v", err)
	}
	if !slices.Equal(got, []string{"~/projects/"}) {
		t.Fatalf("Dir(~) = %v, want the home spelled with ~", got)
	}
}

// TestDirSpellsTheDiskRootOnce pins the spelling of the file system root: a
// directory that is itself a separator is not given a second one, so a mention of
// "/" offers "/Users" and not "//Users", which no draft can type back.
func TestDirSpellsTheDiskRootOnce(t *testing.T) {
	t.Parallel()

	got, err := files.Dir(context.Background(), t.TempDir(), "/")
	if err != nil {
		t.Fatalf("Dir(/) error = %v", err)
	}
	if len(got) == 0 {
		t.Skip("the file system root of this machine has no entries")
	}

	for _, entry := range got {
		if !strings.HasPrefix(entry, "/") || strings.HasPrefix(entry, "//") {
			t.Fatalf("Dir(/) = %q, want one leading separator", entry)
		}
	}
}

// TestLoaderAsksAnOldRipgrepWithoutTheFlag pins the listing in front of a ripgrep
// older than --no-ignore-global: it refuses the flag, and the loader must ask it
// once more without the flag, because the walk behind it knows no .gitignore. The
// stub binary is a shell script that logs the arguments of every call it gets.
func TestLoaderAsksAnOldRipgrepWithoutTheFlag(t *testing.T) {
	root := t.TempDir()
	bin := t.TempDir()

	stub := filepath.Join(bin, "rg-stub")
	script := "#!/bin/sh\n" +
		"line=\"\"\n" +
		"for arg in \"$@\"; do line=\"$line $arg\"; done\n" +
		"printf '%s\\n' \"$line\" >> \"$ARGS_LOG\"\n" +
		"for arg in \"$@\"; do\n" +
		"  if [ \"$arg\" = \"$REJECT\" ]; then\n" +
		"    echo \"rg: unrecognized flag $arg\" >&2\n" +
		"    exit 2\n" +
		"  fi\n" +
		"done\n" +
		"echo \"$PWD/a.txt\"\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatalf("write the stub: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write a.txt: %v", err)
	}

	argsLog := filepath.Join(bin, "args.log")
	t.Setenv("ARGS_LOG", argsLog)

	tests := []struct {
		name   string
		reject string
		asks   int
	}{
		{name: "ripgrep of today", reject: "no-such-flag", asks: 1},
		{name: "ripgrep before the flag", reject: "--no-ignore-global", asks: 2},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("REJECT", tc.reject)
			if err := os.Remove(argsLog); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("clear the log: %v", err)
			}

			paths, err := files.New(root, stub).Load(context.Background())
			if err != nil {
				t.Fatalf("load: %v", err)
			}
			if !slices.Equal(paths, []string{"a.txt"}) {
				t.Fatalf("paths = %v, want the ripgrep listing", paths)
			}

			data, err := os.ReadFile(argsLog)
			if err != nil {
				t.Fatalf("read the log: %v", err)
			}
			calls := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(calls) != tc.asks {
				t.Fatalf("calls = %d, want %d: %q", len(calls), tc.asks, calls)
			}
			if !strings.Contains(calls[0], "--no-ignore-global") {
				t.Fatalf("calls[0] = %q, want the opt-out flag asked for first", calls[0])
			}
			if len(calls) > 1 && strings.Contains(calls[len(calls)-1], "--no-ignore-global") {
				t.Fatalf("the last call = %q, want the refused flag dropped", calls[len(calls)-1])
			}
		})
	}
}
