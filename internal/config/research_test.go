package config

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/research"
)

func TestLoadResearchMergesLayers(t *testing.T) {
	t.Parallel()

	global := writeConfig(t, "global", `{"research":{"enabled":true,"mode":"clone","budgetRequests":5}}`)
	project := writeConfig(t, "project", `{"research":{"budgetRequests":3,"reportMaxChars":900}}`)
	missing := filepath.Join(t.TempDir(), "config.json")

	cfg, err := LoadResearch(global, project, missing)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the global setting to survive the merge")
	}
	if cfg.Mode != research.ModeClone {
		t.Fatalf("mode = %q, want the global setting to survive the merge", cfg.Mode)
	}
	if cfg.BudgetRequests != 3 {
		t.Fatalf("budgetRequests = %d, want the project override to win", cfg.BudgetRequests)
	}
	if cfg.ReportMaxChars != 900 {
		t.Fatalf("reportMaxChars = %d, want the project override to win", cfg.ReportMaxChars)
	}
}

func TestLoadResearchDefaults(t *testing.T) {
	t.Parallel()

	cfg, err := LoadResearch(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if cfg != research.DefaultConfig().Normalized() {
		t.Fatalf("config = %+v, want the built-in defaults", cfg)
	}
}

// TestLoadResearchExplicitFalseSurvivesTheMerge pins the pointer fields: a
// project that switches the mode off must be heard over a global that turned it
// on.
func TestLoadResearchExplicitFalseSurvivesTheMerge(t *testing.T) {
	t.Parallel()

	global := writeConfig(t, "global", `{"research":{"enabled":true}}`)
	project := writeConfig(t, "project", `{"research":{"enabled":false}}`)

	cfg, err := LoadResearch(global, project)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the project's explicit false to win")
	}
}

func TestLoadResearchEnvOverride(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.

	t.Setenv(EnvResearchEnabled, "1")
	t.Setenv(EnvResearchMode, research.ModeClone)

	cfg, err := LoadResearch()
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the environment override to switch the mode on")
	}
	if cfg.Mode != research.ModeClone {
		t.Fatalf("mode = %q, want the environment override", cfg.Mode)
	}
}

func TestLoadResearchClampsAndNormalizes(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "clamped", `{"research":{"mode":"teleport","budgetRequests":9999,"reportMaxChars":1}}`)

	cfg, err := LoadResearch(path)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if cfg.Mode != research.ModeFresh {
		t.Fatalf("mode = %q, want an unknown mode normalized to fresh", cfg.Mode)
	}
	if cfg.BudgetRequests != 64 {
		t.Fatalf("budgetRequests = %d, want the clamp ceiling 64", cfg.BudgetRequests)
	}
	if cfg.ReportMaxChars != 500 {
		t.Fatalf("reportMaxChars = %d, want the clamp floor 500", cfg.ReportMaxChars)
	}
}

func TestLoadResearchSectionBrokenFile(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "broken", `{"research":`)
	if _, err := LoadResearchSection(path); err == nil {
		t.Fatal("LoadResearchSection accepted a broken config file")
	}
}
