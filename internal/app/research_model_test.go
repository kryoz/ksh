package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/protocol"
)

// TestResearchRoleModelConfig pins the whole path from config.json to the wire:
// the research section's model and effort override the catalog and the parent.
func TestResearchRoleModelConfig(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	models := `{"default":"demo","models":[
		{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},
		{"id":"small","provider":"fake","contextWindow":2048,"maxOutput":64,"reasoningEffort":"low"}
	]}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(models), 0o600); err != nil {
		t.Fatalf("writing models.json: %v", err)
	}
	configBody := `{"research":{"enabled":true,"model":"small","reasoningEffort":"high"}}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(configBody), 0o600); err != nil {
		t.Fatalf("writing config.json: %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, err := application.Research(context.Background(), "goal", "", "", nil)
	if err != nil {
		t.Fatalf("Research() error = %v", err)
	}
	var report struct {
		Model           string `json:"model"`
		ReasoningEffort string `json:"reasoning_effort"`
		Text            string `json:"text"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding research report: %v", err)
	}
	if report.Model != "small" || report.ReasoningEffort != "high" {
		t.Fatalf("report model/effort = %q/%q, want small/high", report.Model, report.ReasoningEffort)
	}
	if !strings.Contains(report.Text, "model: small (effort high)") {
		t.Fatalf("report text = %q, want the model and effort named", report.Text)
	}
}

// TestUnknownChildModelWarnsAndFallsBack pins the boundary: a bad model id in
// an enabled role never stops the project from starting, and the fallback to
// the parent's model is announced instead of happening silently.
func TestUnknownChildModelWarnsAndFallsBack(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	configBody := `{"research":{"enabled":true,"model":"missing"}}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(configBody), 0o600); err != nil {
		t.Fatalf("writing config.json: %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	var warned bool
	deadline := time.After(2 * time.Second)
	for !warned {
		select {
		case <-deadline:
			t.Fatal("no warning about the unknown research model")
		case event := <-application.Agent.Events():
			if event.Type != protocol.EventLog {
				continue
			}
			var data protocol.LogData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			if data.Level == "warn" && strings.Contains(data.Message, "research") && strings.Contains(data.Message, "missing") {
				warned = true
			}
		}
	}

	raw, err := application.Research(context.Background(), "goal", "", "", nil)
	if err != nil {
		t.Fatalf("Research() error = %v", err)
	}
	var report struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding research report: %v", err)
	}
	if report.Model != "demo" {
		t.Fatalf("report model = %q, want the parent's model demo", report.Model)
	}
}

// TestDeprecatedBudgetRequestsWarns pins the transition key: an old config is
// announced at the boundary instead of silently switching to the new deadline.
func TestDeprecatedBudgetRequestsWarns(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"),
		[]byte(`{"research":{"enabled":true,"budgetRequests":2}}`), 0o600); err != nil {
		t.Fatalf("writing config.json: %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	deadline := time.After(2 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("no warning about the deprecated budgetRequests key")
		case event := <-application.Agent.Events():
			if event.Type != protocol.EventLog {
				continue
			}
			var data protocol.LogData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				continue
			}
			if data.Level == "warn" && strings.Contains(data.Message, "budgetRequests") {
				return
			}
		}
	}
}
