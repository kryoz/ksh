package config

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/child"
)

func TestLoadResearchMergesLayers(t *testing.T) {
	t.Parallel()

	global := writeConfig(t, "global", `{"research":{"enabled":true,"mode":"clone","model":"small","reasoningEffort":"low","timeoutMs":5000}}`)
	project := writeConfig(t, "project", `{"research":{"model":"fast","reasoningEffort":"high","timeoutMs":3000,"reportMaxChars":900}}`)
	missing := filepath.Join(t.TempDir(), "config.json")

	cfg, err := LoadResearch(global, project, missing)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the global setting to survive the merge")
	}
	if cfg.Mode != child.ModeClone {
		t.Fatalf("mode = %q, want the global setting to survive the merge", cfg.Mode)
	}
	if cfg.Model != "fast" {
		t.Fatalf("model = %q, want the project override to win", cfg.Model)
	}
	if cfg.ReasoningEffort != "high" {
		t.Fatalf("reasoningEffort = %q, want the project override to win", cfg.ReasoningEffort)
	}
	if cfg.TimeoutMs != 3000 {
		t.Fatalf("timeoutMs = %d, want the project override to win", cfg.TimeoutMs)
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
	if cfg != child.DefaultConfig().Normalized() {
		t.Fatalf("config = %+v, want the built-in defaults", cfg)
	}
	if cfg.TimeoutMs != 600000 {
		t.Fatalf("timeoutMs = %d, want the 10-minute default", cfg.TimeoutMs)
	}
}

// TestLoadResearchExplicitFalseSurvivesTheMerge pins the pointer fields: an
// explicit false or an explicit zero deadline must be heard over a global that
// turned the role on or gave it a deadline.
func TestLoadResearchExplicitFalseSurvivesTheMerge(t *testing.T) {
	t.Parallel()

	global := writeConfig(t, "global", `{"research":{"enabled":true,"timeoutMs":5000}}`)
	project := writeConfig(t, "project", `{"research":{"enabled":false,"timeoutMs":0}}`)

	cfg, err := LoadResearch(global, project)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if cfg.Enabled {
		t.Fatal("enabled = true, want the project's explicit false to win")
	}
	if cfg.TimeoutMs != 0 {
		t.Fatalf("timeoutMs = %d, want the project's explicit 0 to remove the deadline", cfg.TimeoutMs)
	}
}

func TestLoadResearchEnvOverride(t *testing.T) {
	// t.Setenv is process-wide, so this test does not run in parallel.
	t.Setenv(EnvResearchEnabled, "1")
	t.Setenv(EnvResearchMode, child.ModeClone)

	cfg, err := LoadResearch()
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if !cfg.Enabled {
		t.Fatal("enabled = false, want the environment override to switch the mode on")
	}
	if cfg.Mode != child.ModeClone {
		t.Fatalf("mode = %q, want the environment override", cfg.Mode)
	}
}

func TestLoadResearchClampsAndNormalizes(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "clamped", `{"research":{"mode":"teleport","timeoutMs":99999999,"reasoningEffort":"bogus","reportMaxChars":1}}`)

	cfg, err := LoadResearch(path)
	if err != nil {
		t.Fatalf("LoadResearch: %v", err)
	}
	if cfg.Mode != child.ModeFresh {
		t.Fatalf("mode = %q, want an unknown mode normalized to fresh", cfg.Mode)
	}
	if cfg.TimeoutMs != 3600000 {
		t.Fatalf("timeoutMs = %d, want the clamp ceiling 3600000", cfg.TimeoutMs)
	}
	if cfg.ReasoningEffort != "" {
		t.Fatalf("reasoningEffort = %q, want an unknown effort dropped", cfg.ReasoningEffort)
	}
	if cfg.ReportMaxChars != 500 {
		t.Fatalf("reportMaxChars = %d, want the clamp floor 500", cfg.ReportMaxChars)
	}
}

func TestLoadResearchSectionBrokenFile(t *testing.T) {
	t.Parallel()

	path := writeConfig(t, "broken", `{"research":`)
	if _, err := LoadResearch(path); err == nil {
		t.Fatal("LoadResearch accepted a broken config file")
	}
}

// TestLoadResearchLegacyAndNegativeBounds pins the transition from the retired
// request budget to the wall-clock deadline: a bad value must never turn off
// the bound by accident.
func TestLoadResearchLegacyAndNegativeBounds(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		global      string
		project     string
		wantTimeout int
		wantModel   string
		wantWarning string
	}{
		{
			name:        "negative timeout keeps the built-in deadline",
			project:     `{"research":{"enabled":true,"timeoutMs":-5}}`,
			wantTimeout: 600000,
			wantWarning: "timeoutMs is negative",
		},
		{
			name:        "negative timeout keeps the global deadline",
			global:      `{"research":{"timeoutMs":5000}}`,
			project:     `{"research":{"timeoutMs":-5}}`,
			wantTimeout: 5000,
			wantWarning: "timeoutMs is negative",
		},
		{
			name:        "retired budget caps the deadline",
			project:     `{"research":{"enabled":true,"budgetRequests":2}}`,
			wantTimeout: 120000,
			wantWarning: "budgetRequests is deprecated",
		},
		{
			name:        "explicit timeout wins over the retired budget",
			project:     `{"research":{"enabled":true,"budgetRequests":2,"timeoutMs":3000}}`,
			wantTimeout: 3000,
			wantWarning: "budgetRequests is deprecated",
		},
		{
			name:        "model is trimmed",
			project:     `{"research":{"model":" small "}}`,
			wantTimeout: 600000,
			wantModel:   "small",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var paths []string
			if tc.global != "" {
				paths = append(paths, writeConfig(t, "global", tc.global))
			}
			paths = append(paths, writeConfig(t, "project", tc.project))

			cfg, err := LoadResearch(paths...)
			if err != nil {
				t.Fatalf("LoadResearch: %v", err)
			}
			if cfg.TimeoutMs != tc.wantTimeout {
				t.Fatalf("timeoutMs = %d, want %d", cfg.TimeoutMs, tc.wantTimeout)
			}
			if cfg.Model != tc.wantModel {
				t.Fatalf("model = %q, want %q", cfg.Model, tc.wantModel)
			}
			if !strings.Contains(cfg.Warning, tc.wantWarning) {
				t.Fatalf("warning = %q, want it to contain %q", cfg.Warning, tc.wantWarning)
			}
		})
	}
}
