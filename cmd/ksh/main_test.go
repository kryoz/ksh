package main

import (
	"os"
	"path/filepath"
	"testing"
)

// TestClientOptionsResolvesRootAndEditor keeps the two settings the terminal
// owns wired: an unwired root leaves @ completion off, an unwired editor leaves
// ctrl+g without a program, and neither shows up in a unit test of the resolver.
func TestClientOptionsResolvesRootAndEditor(t *testing.T) {
	// t.Setenv forbids t.Parallel: HOME steers the global config directory.
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("EDITOR", "vi")
	t.Setenv("VISUAL", "")

	globalDir := filepath.Join(home, ".ksh")
	projectDir := filepath.Join(root, ".ksh")
	for _, dir := range []string{globalDir, projectDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}

	writeConfig(t, globalDir, `{"editor":{"command":"nano"}}`)
	writeConfig(t, projectDir, `{"editor":{"command":"vim -u NONE"}}`)

	c := &cli{root: root}
	opts, err := c.clientOptions([]string{"ksh", "serve", "--stdio"})
	if err != nil {
		t.Fatalf("clientOptions() error = %v", err)
	}
	if opts.Editor != "vim -u NONE" {
		t.Fatalf("Editor = %q, want the project value over the global one", opts.Editor)
	}
	if opts.Root != root {
		t.Fatalf("Root = %q, want the absolute project root %q", opts.Root, root)
	}
}

// TestClientOptionsFallsBackToDefault covers a machine where nothing is
// configured: the key must still open an editor and @ must still list files.
func TestClientOptionsFallsBackToDefault(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")

	root := t.TempDir()
	t.Chdir(root)
	c := &cli{}
	opts, err := c.clientOptions(nil)
	if err != nil {
		t.Fatalf("clientOptions() error = %v", err)
	}
	if opts.Editor != "nano" {
		t.Fatalf("Editor = %q, want the built-in default", opts.Editor)
	}
	if opts.Root != root {
		t.Fatalf("Root = %q, want the working directory made absolute", opts.Root)
	}
}

func writeConfig(t *testing.T, dir, content string) {
	t.Helper()

	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
