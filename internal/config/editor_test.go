package config_test

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestLoadEditorLayers(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	project := t.TempDir()
	t.Setenv(config.EnvVisual, "vim")
	t.Setenv(config.EnvEditor, "vi")
	t.Setenv("KSH_TEST_EDITOR", "helix")

	write(t, global, "config.json", `{"editor":{"command":"nano"}}`)
	write(t, project, "config.json", `{"editor":{"command":"$KSH_TEST_EDITOR -w"}}`)

	loaded, err := config.LoadEditor(
		filepath.Join(global, "config.json"),
		filepath.Join(project, "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadEditor() error = %v", err)
	}
	if loaded != "helix -w" {
		t.Fatalf("LoadEditor() = %q, want the project value with its flags, expanded", loaded)
	}
}

func TestLoadEditorGlobalKeptWhenProjectSilent(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	t.Setenv(config.EnvEditor, "vi")

	write(t, global, "config.json", `{"editor":{"command":"nano"}}`)

	loaded, err := config.LoadEditor(
		filepath.Join(global, "config.json"),
		filepath.Join(t.TempDir(), "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadEditor() error = %v", err)
	}
	if loaded != "nano" {
		t.Fatalf("LoadEditor() = %q, want the global value kept", loaded)
	}
}

func TestLoadEditorEnvironmentOverDefault(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	t.Setenv(config.EnvVisual, "")
	t.Setenv(config.EnvEditor, "micro")

	loaded, err := config.LoadEditor(filepath.Join(dir, "missing.json"))
	if err != nil {
		t.Fatalf("LoadEditor() error = %v", err)
	}
	if loaded != "micro" {
		t.Fatalf("LoadEditor() = %q, want the environment value", loaded)
	}
}

func TestLoadEditorDefaultWhenNothingIsSet(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	t.Setenv(config.EnvVisual, "")
	t.Setenv(config.EnvEditor, "")

	loaded, err := config.LoadEditor(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("LoadEditor() error = %v", err)
	}
	if loaded != config.DefaultEditor {
		t.Fatalf("LoadEditor() = %q, want the built-in default %q", loaded, config.DefaultEditor)
	}
}

func TestLoadEditorRejectsABrokenFile(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", "{\"editor\": {\"command\": \"nano\",}}")

	if _, err := config.LoadEditor(filepath.Join(dir, "config.json")); err == nil {
		t.Fatal("LoadEditor() error = nil, want a parse error")
	}
}
