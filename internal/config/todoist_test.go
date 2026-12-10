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
		t.Fatal("todoist defaults = research defaults, want the higher task budget")
	}
}

func TestLoadTodoistMergesItsOwnSection(t *testing.T) {
	t.Parallel()

	// The research values must not leak into the todoist section: the roles
	// are configured side by side in one file.
	path := writeConfig(t, "both", `{"research":{"enabled":true},"todoist":{"enabled":true,"budgetRequests":9}}`)

	cfg, err := LoadTodoist(path)
	if err != nil {
		t.Fatalf("LoadTodoist: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the todoist section to switch the role on")
	}
	if cfg.BudgetRequests != 9 {
		t.Fatalf("budgetRequests = %d, want the todoist override", cfg.BudgetRequests)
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
