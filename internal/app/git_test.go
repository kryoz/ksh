package app

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestChangedFiles(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on the machine")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "edited.txt"), []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	if err := os.WriteFile(filepath.Join(dir, "edited.txt"), []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new file.txt"), []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("mv", "tracked.txt", "renamed.txt")

	app := &App{proj: &project{root: dir}}
	changed, err := app.ChangedFiles(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := make(map[string]string, len(changed))
	for _, file := range changed {
		got[file.Path] = file.Status
	}
	if got["renamed.txt"] != "R " {
		t.Fatalf("renamed.txt status = %q, want %q (changed: %+v)", got["renamed.txt"], "R ", changed)
	}
	if got["new file.txt"] != "??" {
		t.Fatalf("new file.txt status = %q, want %q (changed: %+v)", got["new file.txt"], "??", changed)
	}
	if _, ok := got["tracked.txt"]; ok {
		t.Fatalf("original path of a rename is listed: %+v", changed)
	}
}

func TestChangedFilesNotARepo(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on the machine")
	}
	app := &App{proj: &project{root: t.TempDir()}}
	if _, err := app.ChangedFiles(context.Background()); err == nil {
		t.Fatal("ChangedFiles() on a plain directory = no error, want one")
	}
}

func TestFileDiff(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on the machine")
	}
	dir := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
		}
	}
	git("init", "-q")
	git("config", "user.email", "test@example.com")
	git("config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git("add", "-A")
	git("commit", "-qm", "init")
	if err := os.WriteFile(filepath.Join(dir, "tracked.txt"), []byte("two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "untracked.txt"), []byte("fresh\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	app := &App{proj: &project{root: dir}}

	diff, truncated, err := app.FileDiff(context.Background(), "tracked.txt")
	if err != nil {
		t.Fatal(err)
	}
	if truncated {
		t.Fatal("FileDiff() truncated = true for a one-line change")
	}
	if !strings.Contains(diff, "-one") || !strings.Contains(diff, "+two") {
		t.Fatalf("FileDiff() = %q, want the one/two change", diff)
	}

	diff, _, err = app.FileDiff(context.Background(), "untracked.txt")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(diff, "+fresh") {
		t.Fatalf("FileDiff() for untracked = %q, want +fresh", diff)
	}

	if _, _, err := app.FileDiff(context.Background(), "../outside.txt"); err == nil {
		t.Fatal("FileDiff() with .. = no error, want one")
	}
}
