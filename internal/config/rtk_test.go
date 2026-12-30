package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/rtk"
)

func TestLoadRTK(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvRTKEnabled, "")
	t.Setenv(EnvRTKMode, "")
	t.Setenv(EnvRTKBinary, "")

	global := writeConfig(t, "global", `{"rtk":{"enabled":true,"mode":"suggest","outputCompaction":{"truncate":{"maxChars":4000},"readCompaction":{"enabled":true}}}}`)
	project := writeConfig(t, "project", `{"rtk":{"guardWhenMissing":false,"outputCompaction":{"aggregateTestOutput":false,"truncate":{"maxChars":99}}}}`)
	missing := filepath.Join(t.TempDir(), "config.json")

	cfg, err := LoadRTK(global, project, missing)
	if err != nil {
		t.Fatalf("LoadRTK: %v", err)
	}

	if cfg.Mode != rtk.ModeSuggest {
		t.Fatalf("mode = %q, want the global setting to survive the merge", cfg.Mode)
	}
	if cfg.GuardWhenMissing {
		t.Fatal("guardWhenMissing = true, want the project override to win")
	}
	if !cfg.Compaction.ReadCompaction {
		t.Fatal("readCompaction = false, want the global setting to survive the merge")
	}
	if cfg.Compaction.AggregateTestOutput {
		t.Fatal("aggregateTestOutput = true, want the project override to win")
	}
	// 99 is below the floor, so the clamp, not the file, decides the budget.
	if cfg.Compaction.TruncateMaxChars != 1000 {
		t.Fatalf("truncate maxChars = %d, want the clamp floor 1000", cfg.Compaction.TruncateMaxChars)
	}
}

func TestLoadRTKDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := LoadRTK(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("LoadRTK: %v", err)
	}
	if cfg != rtk.DefaultConfig().Normalized() {
		t.Fatalf("config = %+v, want the built-in defaults", cfg)
	}
}

func TestLoadRTKEnvOverride(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvRTKEnabled, "0")
	t.Setenv(EnvRTKBinary, "/opt/rtk")

	cfg, err := LoadRTK()
	if err != nil {
		t.Fatalf("LoadRTK: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the environment override to switch the feature off")
	}
	if cfg.Binary != "/opt/rtk" {
		t.Fatalf("binary = %q, want the environment override", cfg.Binary)
	}
}

func TestLoadRTKSectionBrokenFile(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "broken", `{"rtk":`)
	if _, err := LoadRTKSection(path); err == nil {
		t.Fatal("LoadRTKSection accepted a broken config file")
	}
}

func writeConfig(t *testing.T, name, body string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), name+".json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}

	return path
}
