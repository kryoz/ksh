package config

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/child"
)

func TestLoadTodoistDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := LoadTodoist(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("LoadTodoist: %v", err)
	}
	if cfg != child.DefaultTodoistConfig().Normalized() {
		t.Fatalf("config = %+v, want the built-in defaults", cfg)
	}
	if cfg == child.DefaultConfig().Normalized() {
		t.Fatal("todoist defaults = research defaults, want the longer task deadline")
	}
	if cfg.TimeoutMs != 1200000 {
		t.Fatalf("timeoutMs = %d, want the 20-minute default", cfg.TimeoutMs)
	}
}

func TestLoadTodoistMergesItsOwnSection(t *testing.T) {
	t.Parallel()

	// The research values must not leak into the todoist section: the roles
	// are configured side by side in one file.
	path := writeConfig(t, "both", `{"research":{"enabled":true,"model":"small"},"todoist":{"enabled":true,"model":"fast","reasoningEffort":"medium","timeoutMs":9000}}`)

	cfg, err := LoadTodoist(path)
	if err != nil {
		t.Fatalf("LoadTodoist: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the todoist section to switch the role on")
	}
	if cfg.Model != "fast" || cfg.ReasoningEffort != "medium" || cfg.TimeoutMs != 9000 {
		t.Fatalf("todoist config = %+v, want the todoist model, effort and timeout", cfg)
	}
}

func TestLoadTodoistEnvOverride(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvTodoistEnabled, "1")

	cfg, err := LoadTodoist()
	if err != nil {
		t.Fatalf("LoadTodoist: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the environment override to switch the role on")
	}
}

// TestLoadTodoistEnvOverrideOff pins the kill switch of a role that ships on.
func TestLoadTodoistEnvOverrideOff(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvTodoistEnabled, "0")

	cfg, err := LoadTodoist()
	if err != nil {
		t.Fatalf("LoadTodoist: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the environment override to switch the role off")
	}
}
