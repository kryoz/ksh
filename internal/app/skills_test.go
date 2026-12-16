package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
)

// TestAppSkillsReportsTheCatalog covers the /skills command end to end: the
// skill file on disk reaches the report, the tooling layer of the prompt, and
// the text of one skill file.
func TestAppSkillsReportsTheCatalog(t *testing.T) {
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")

	skillDir := filepath.Join(root, ".ksh", "skills", "deploy")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	body := "---\nname: deploy\ndescription: Ship the project\n---\n\nRun the steps.\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	catalog := skillsText(t, application, "")
	if !strings.Contains(catalog, "deploy [project]") {
		t.Fatalf("report has no catalog line:\n%s", catalog)
	}
	if !strings.Contains(catalog, "Ship the project") {
		t.Fatalf("report has no description:\n%s", catalog)
	}

	one := skillsText(t, application, "deploy")
	if !strings.Contains(one, "Run the steps.") {
		t.Fatalf("report has no skill file text:\n%s", one)
	}

	// The catalog is prompt bytes: it rides the pinned tooling note, so the
	// model is told which files exist without paying for their bodies.
	plan, err := application.Agent.Compiler().Compile(nil, nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if !strings.Contains(plan.System, "deploy [project]") {
		t.Fatalf("the system prompt carries no skills catalog:\n%s", plan.System)
	}
}

// skillsText runs the skills command of the app and returns its report text.
func skillsText(t *testing.T, application *app.App, name string) string {
	t.Helper()

	raw, err := application.Skills(context.Background(), name)
	if err != nil {
		t.Fatalf("Skills(%q) error = %v", name, err)
	}
	var data struct {
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}

	return data.Text
}
