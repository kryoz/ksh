package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/advisor"
)

func TestLoadAdvisorDefaults(t *testing.T) {
	cfg, err := LoadAdvisor(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if cfg.Enabled || cfg.ReviewMode != advisor.ReviewModeTurn || cfg.ReviewInterval != 5 {
		t.Fatalf("defaults = %+v", cfg)
	}
	if cfg.MaxNotesPerUpdate != 4 || cfg.BudgetRequests != 12 || cfg.ImmuneTurns != 3 {
		t.Fatalf("defaults = %+v", cfg)
	}
}

func TestLoadAdvisorMergesAndClamps(t *testing.T) {
	dir := t.TempDir()
	global := filepath.Join(dir, "global.json")
	project := filepath.Join(dir, "project.json")
	if err := os.WriteFile(global, []byte(`{"advisor":{"enabled":true,"model":"review-model","reviewInterval":0,"maxNotesPerUpdate":99,"continueSeverity":"bogus","reasoningEffort":"high"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(project, []byte(`{"advisor":{"reviewInterval":2}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadAdvisor(global, project)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if !cfg.Enabled || cfg.Model != "review-model" {
		t.Fatalf("merged = %+v", cfg)
	}
	if cfg.ReviewInterval != 2 {
		t.Fatalf("ReviewInterval = %d, want project override 2", cfg.ReviewInterval)
	}
	if cfg.MaxNotesPerUpdate != 32 {
		t.Fatalf("MaxNotesPerUpdate = %d, want clamp 32", cfg.MaxNotesPerUpdate)
	}
	if cfg.ContinueSeverity != advisor.SeverityBlocker {
		t.Fatalf("ContinueSeverity = %q, want blocker fallback for a bogus value", cfg.ContinueSeverity)
	}
	if cfg.ReasoningEffort != "high" {
		t.Fatalf("ReasoningEffort = %q, want high", cfg.ReasoningEffort)
	}
}

func TestLoadAdvisorDropsBogusReasoningEffort(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	if err := os.WriteFile(path, []byte(`{"advisor":{"reasoningEffort":"bogus"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadAdvisor(path)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if cfg.ReasoningEffort != "" {
		t.Fatalf("ReasoningEffort = %q, want empty for a bogus value", cfg.ReasoningEffort)
	}
}

func TestLoadAdvisorEnvOverrides(t *testing.T) {
	t.Setenv(EnvAdvisorEnabled, "true")
	t.Setenv(EnvAdvisorModel, "env-model")
	cfg, err := LoadAdvisor()
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if !cfg.Enabled || cfg.Model != "env-model" {
		t.Fatalf("env override = %+v", cfg)
	}
}

func TestWriteAdvisorEnabledRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ksh", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteAdvisorEnabled(path, true); err != nil {
		t.Fatalf("WriteAdvisorEnabled(true) error = %v", err)
	}
	cfg, err := LoadAdvisor(path)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if !cfg.Enabled {
		t.Fatalf("after write true, Enabled = %v", cfg.Enabled)
	}
	if err := WriteAdvisorEnabled(path, false); err != nil {
		t.Fatalf("WriteAdvisorEnabled(false) error = %v", err)
	}
	cfg, err = LoadAdvisor(path)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if cfg.Enabled {
		t.Fatalf("after write false, Enabled = %v", cfg.Enabled)
	}
}

func TestWriteAdvisorTuningRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".ksh", "config.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := WriteAdvisorReviewInterval(path, 3); err != nil {
		t.Fatalf("WriteAdvisorReviewInterval: %v", err)
	}
	if err := WriteAdvisorMaxNotesPerUpdate(path, 2); err != nil {
		t.Fatalf("WriteAdvisorMaxNotesPerUpdate: %v", err)
	}
	if err := WriteAdvisorImmuneTurns(path, 0); err != nil {
		t.Fatalf("WriteAdvisorImmuneTurns: %v", err)
	}
	if err := WriteAdvisorContinueSeverity(path, "concern"); err != nil {
		t.Fatalf("WriteAdvisorContinueSeverity: %v", err)
	}
	if err := WriteAdvisorReviewMode(path, "agent-end"); err != nil {
		t.Fatalf("WriteAdvisorReviewMode: %v", err)
	}
	cfg, err := LoadAdvisor(path)
	if err != nil {
		t.Fatalf("LoadAdvisor() error = %v", err)
	}
	if cfg.ReviewInterval != 3 || cfg.MaxNotesPerUpdate != 2 || cfg.ImmuneTurns != 0 || cfg.ContinueSeverity != "concern" || cfg.ReviewMode != "agent-end" {
		t.Fatalf("tuning = %+v, want interval 3, maxNotes 2, immune 0, continue concern, mode agent-end", cfg)
	}
}
