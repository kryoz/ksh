package config

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/blackhole"
)

func TestLoadBlackhole(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvBlackholeEnabled, "")
	t.Setenv(EnvBlackholeRecallChar, "")

	global := writeConfig(t, "global", `{"blackhole":{"enabled":true,"recallMaxChars":10000}}`)
	project := writeConfig(t, "project", `{"blackhole":{"recallMaxChars":30000}}`)
	missing := filepath.Join(t.TempDir(), "config.json")

	cfg, err := LoadBlackhole(global, project, missing)
	if err != nil {
		t.Fatalf("LoadBlackhole: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the default to survive a file that does not name it")
	}
	if cfg.RecallMaxChars != 30000 {
		t.Fatalf("recallMaxChars = %d, want the project override to win", cfg.RecallMaxChars)
	}
}

func TestLoadBlackholeOff(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvBlackholeEnabled, "")
	t.Setenv(EnvBlackholeRecallChar, "")

	project := writeConfig(t, "project", `{"blackhole":{"enabled":false}}`)

	cfg, err := LoadBlackhole(project)
	if err != nil {
		t.Fatalf("LoadBlackhole: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the explicit false to beat the default")
	}
	if cfg.Note() != "" {
		t.Fatalf("note = %q, want a switched-off feature to say nothing", cfg.Note())
	}
}

func TestLoadBlackholeDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := LoadBlackhole(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("LoadBlackhole: %v", err)
	}
	if cfg != blackhole.DefaultConfig().Normalized() {
		t.Fatalf("config = %+v, want the built-in defaults", cfg)
	}
}

func TestLoadBlackholeEnvOverride(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvBlackholeEnabled, "0")
	t.Setenv(EnvBlackholeRecallChar, "5000")

	cfg, err := LoadBlackhole()
	if err != nil {
		t.Fatalf("LoadBlackhole: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the environment override to switch the feature off")
	}
	if cfg.RecallMaxChars != 5000 {
		t.Fatalf("recallMaxChars = %d, want the environment override", cfg.RecallMaxChars)
	}
}

func TestLoadBlackholeSectionBrokenFile(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "broken", `{"blackhole":`)
	if _, err := LoadBlackholeSection(path); err == nil {
		t.Fatal("LoadBlackholeSection accepted a broken config file")
	}
}
