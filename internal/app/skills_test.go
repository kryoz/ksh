package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/skills"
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

	// The catalog travels as records too: a panel draws the name, the side the
	// skill came from, the description and the file the model reads. A named
	// skill is one file, so it carries no list.
	report := skillsReport(t, application, "")
	if len(report.Items) != 1 {
		t.Fatalf("catalog report carries %d items, want 1", len(report.Items))
	}
	item := report.Items[0]
	if item.Name != "deploy" || item.Scope != skills.ScopeProject || item.Description != "Ship the project" {
		t.Fatalf("catalog item = %+v", item)
	}
	if want := filepath.Join(skillDir, skills.FileName); item.Path != want {
		t.Fatalf("catalog item path = %q, want %q", item.Path, want)
	}
	if named := skillsReport(t, application, "deploy"); len(named.Items) != 0 {
		t.Fatalf("named report carries %d items, want none", len(named.Items))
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

// TestAppNewSessionReadsSkillsAgain pins that a skill added while a client runs
// stays out of the open conversation and joins the catalog of the next session.
func TestAppNewSessionReadsSkillsAgain(t *testing.T) {
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()
	compiledSystem(t, application)

	skillDir := filepath.Join(root, ".ksh", "skills", "fresh")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	body := "---\nname: fresh\ndescription: Fresh skill\n---\n\nDo it.\n"
	if err := os.WriteFile(filepath.Join(skillDir, skills.FileName), []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if strings.Contains(skillsText(t, application, ""), "fresh [project]") {
		t.Fatal("the new skill is in force before the rotation, want the rotation to bring it in")
	}
	if _, err := application.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if !strings.Contains(skillsText(t, application, ""), "fresh [project]") {
		t.Fatalf("catalog after NewSession has no fresh skill:\n%s", skillsText(t, application, ""))
	}
	plan, err := application.Agent.Compiler().Compile(nil, nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}
	if !strings.Contains(plan.System, "fresh [project]") {
		t.Fatal("the prompt after NewSession carries no fresh skill")
	}
}

// skillsReport runs the skills command of the app and returns the whole report.
func skillsReport(t *testing.T, application *app.App, name string) protocol.SkillsReport {
	t.Helper()

	raw, err := application.Skills(context.Background(), name)
	if err != nil {
		t.Fatalf("Skills(%q) error = %v", name, err)
	}
	var report protocol.SkillsReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}

	return report
}

// skillsText runs the skills command of the app and returns its report text.
func skillsText(t *testing.T, application *app.App, name string) string {
	t.Helper()

	return skillsReport(t, application, name).Text
}
