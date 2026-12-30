package config_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/lsp"
)

func TestLoadLSPMergesLayers(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	project := t.TempDir()

	write(t, global, "config.json", `{"lsp":{"maxPerFile":10,
		"servers":{"go":{"name":"gopls","language":"go","command":"gopls","extensions":[".go"],"rootMarkers":["go.mod"]}},
		"settle":{"windowMs":300,"deadlineMs":5000},
		"timeouts":{"initializeMs":20000}}}`)
	write(t, project, "config.json", `{"lsp":{"maxPerFile":25,
		"servers":{"python":{"name":"pyright","language":"python","command":"pyright-langserver","args":["--stdio"],"extensions":[".py"]}},
		"check":{"windowMs":150,"deadlineMs":2000,"absoluteMs":4000},
		"timeouts":{"idleMs":60000}}}`)

	loaded, err := config.LoadLSP(
		filepath.Join(global, "config.json"),
		filepath.Join(project, "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if !loaded.Enabled {
		t.Fatal("Enabled = false, want the default kept")
	}
	if loaded.MaxPerFile != 25 {
		t.Fatalf("MaxPerFile = %d, want the project value", loaded.MaxPerFile)
	}
	if loaded.Servers["go"].Command != "gopls" {
		t.Fatalf("go server = %+v, want the global record", loaded.Servers["go"])
	}
	if loaded.Servers["python"].Command != "pyright-langserver" {
		t.Fatalf("python server = %+v, want the project record", loaded.Servers["python"])
	}
	if _, ok := loaded.Servers["rust"]; !ok {
		t.Fatal("built-in servers were dropped by a partial section")
	}
	if loaded.Settle.Window != 300*time.Millisecond || loaded.Settle.Deadline != 5*time.Second {
		t.Fatalf("Settle = %+v, want the global bounds kept", loaded.Settle)
	}
	if loaded.CheckSettle.Absolute != 4*time.Second {
		t.Fatalf("CheckSettle = %+v, want the project bounds", loaded.CheckSettle)
	}
	if loaded.Timeouts.Initialize != 20*time.Second || loaded.Timeouts.Idle != time.Minute {
		t.Fatalf("Timeouts = %+v, want both layers merged", loaded.Timeouts)
	}
}

func TestLoadLSPPartialSectionKeepsDefaults(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"lsp":{"maxPerFile":20}}`)

	loaded, err := config.LoadLSP(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if !loaded.Enabled {
		t.Fatal("Enabled = false, want a partial section to leave the feature on")
	}
	if loaded.MaxPerFile != 20 {
		t.Fatalf("MaxPerFile = %d, want the configured cap", loaded.MaxPerFile)
	}
	if len(loaded.Servers) != len(lsp.Defaults()) {
		t.Fatalf("Servers = %d entries, want the built-in set", len(loaded.Servers))
	}
	if loaded.Settle.Window != lsp.DefaultSettle().Window {
		t.Fatalf("Settle = %+v, want the built-in bounds", loaded.Settle)
	}
}

func TestLoadLSPDisabledFlag(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"lsp":{"enabled":false}}`)

	loaded, err := config.LoadLSP(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if loaded.Enabled {
		t.Fatal("Enabled = true, want the feature switched off")
	}
}

func TestLoadLSPProjectDisablesGlobal(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	project := t.TempDir()
	write(t, global, "config.json", `{"lsp":{"enabled":true}}`)
	write(t, project, "config.json", `{"lsp":{"enabled":false}}`)

	loaded, err := config.LoadLSP(
		filepath.Join(global, "config.json"),
		filepath.Join(project, "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if loaded.Enabled {
		t.Fatal("Enabled = true, want the project to switch the feature off")
	}
}

func TestLoadLSPAbsentEverywhere(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"vars":{"cwd":"/tmp"}}`)

	loaded, err := config.LoadLSP(filepath.Join(dir, "config.json"), filepath.Join(dir, "missing.json"))
	if err != nil {
		t.Fatalf("LoadLSP() error = %v", err)
	}
	if !loaded.Enabled || len(loaded.Servers) != len(lsp.Defaults()) {
		t.Fatalf("LoadLSP() = %+v, want the built-in defaults", loaded)
	}
}

func TestLoadLSPRejectsBrokenJSON(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", "{\"lsp\": {\"enabled\": true,}}")

	if _, err := config.LoadLSP(filepath.Join(dir, "config.json")); err == nil {
		t.Fatal("LoadLSP() error = nil, want a parse failure")
	}
}
