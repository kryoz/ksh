package skills_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/skills"
)

// writeSkill puts one SKILL.md into a skill root and returns its path.
func writeSkill(t *testing.T, dir, name, body string) string {
	t.Helper()

	skillDir := filepath.Join(dir, name)
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatalf("MkdirAll(%s): %v", skillDir, err)
	}
	path := filepath.Join(skillDir, skills.FileName)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile(%s): %v", path, err)
	}

	return path
}

func TestLoadDiscoversAndOrders(t *testing.T) {
	projectDir := t.TempDir()
	globalDir := t.TempDir()
	root := t.TempDir()

	writeSkill(t, filepath.Join(projectDir, "skills"), "deploy",
		"---\nname: deploy\ndescription: Ship the   project\n---\n\nRun the deploy steps.\n")
	writeSkill(t, filepath.Join(projectDir, "skills"), "alpha",
		"---\ndescription: First skill\n---\n\nBody.\n")
	writeSkill(t, filepath.Join(globalDir, "skills"), "beta",
		"---\ndescription: Global skill\n---\n\nBody.\n")
	// Not a skill: no SKILL.md inside, and a hidden directory is skipped.
	if err := os.MkdirAll(filepath.Join(projectDir, "skills", "notes"), 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeSkill(t, filepath.Join(projectDir, "skills"), ".hidden", "---\ndescription: hidden\n---\n")

	set := skills.Load(skills.Config{Enabled: true}, globalDir, projectDir, root)

	got := set.List()
	names := make([]string, 0, len(got))
	for _, skill := range got {
		names = append(names, string(skill.Name))
	}
	want := []string{"alpha", "beta", "deploy"}
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Fatalf("names = %v, want %v in catalog order", names, want)
	}

	deploy, ok := set.Get("deploy")
	if !ok {
		t.Fatal("Get(deploy) = false, want the skill")
	}
	if deploy.Description != "Ship the project" {
		t.Fatalf("description = %q, want the whitespace collapsed", deploy.Description)
	}
	if deploy.Scope != skills.ScopeProject {
		t.Fatalf("scope = %q, want the project side", deploy.Scope)
	}
	if beta, _ := set.Get("beta"); beta.Scope != skills.ScopeGlobal {
		t.Fatalf("beta scope = %q, want the global side", beta.Scope)
	}
	if len(set.List()) != 3 {
		t.Fatalf("skills = %v, want three of them", names)
	}
}

func TestLoadSkipsBrokenSkills(t *testing.T) {
	root := t.TempDir()
	skillsDir := filepath.Join(root, ".ksh", "skills")

	writeSkill(t, skillsDir, "nodesc", "---\nname: nodesc\n---\nbody\n")
	writeSkill(t, skillsDir, "nofm", "just a body, no frontmatter\n")
	writeSkill(t, skillsDir, "Bad_Name", "---\ndescription: x\n---\n")
	writeSkill(t, skillsDir, "mismatch", "---\nname: other\ndescription: x\n---\n")
	writeSkill(t, skillsDir, "off", "---\ndescription: x\nenabled: false\n---\n")
	writeSkill(t, skillsDir, "longdesc", "---\ndescription: "+strings.Repeat("a", 1025)+"\n---\n")
	writeSkill(t, skillsDir, "good", "---\ndescription: Fine\n---\n")

	set := skills.Load(skills.Config{Enabled: true}, "", filepath.Join(root, ".ksh"), root)

	if len(set.List()) != 1 || set.List()[0].Name != "good" {
		t.Fatalf("skills = %+v, want only the valid one", set.List())
	}
	report, err := set.Status("")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	for _, want := range []string{"description is required", "no YAML frontmatter",
		"is not a skill name", `name "other" does not match its directory`, "over the 1024 character limit"} {
		if !strings.Contains(report, want) {
			t.Fatalf("report has no %q:\n%s", want, report)
		}
	}
	if strings.Contains(report, "off") {
		t.Fatalf("report names a switched-off skill:\n%s", report)
	}
}

func TestLoadProjectOwnsTheName(t *testing.T) {
	projectDir := t.TempDir()
	globalDir := t.TempDir()

	writeSkill(t, filepath.Join(projectDir, "skills"), "deploy", "---\ndescription: Project one\n---\n")
	writeSkill(t, filepath.Join(globalDir, "skills"), "deploy", "---\ndescription: Global one\n---\n")

	set := skills.Load(skills.Config{Enabled: true}, globalDir, projectDir, t.TempDir())

	if len(set.List()) != 1 {
		t.Fatalf("skills = %+v, want the project skill alone", set.List())
	}
	if got := set.List()[0].Description; got != "Project one" {
		t.Fatalf("description = %q, want the project side to win", got)
	}
	report, err := set.Status("")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !strings.Contains(report, "shadowed") {
		t.Fatalf("report = %q, want the shadowed skill named", report)
	}
}

func TestLoadExtraDirs(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, "team", "skills"), "release", "---\ndescription: From a config root\n---\n")

	set := skills.Load(skills.Config{Enabled: true, Dirs: []string{"team/skills", ""}}, "", "", root)
	if _, ok := set.Get("release"); !ok {
		t.Fatalf("skills = %+v, want the extra root scanned", set.List())
	}

	report, err := set.Status("")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !strings.Contains(report, "empty dir") {
		t.Fatalf("report = %q, want the empty config root reported", report)
	}
}

func TestNoteIsTheCatalog(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".ksh", "skills"), "deploy", "---\ndescription: Ship it\n---\n")

	set := skills.Load(skills.Config{Enabled: true}, "", filepath.Join(root, ".ksh"), root)

	note := set.Note()
	for _, want := range []string{"deploy [project]", "Ship it", filepath.Join(root, ".ksh", "skills", "deploy", "SKILL.md"), `Use the skill "go-review"`} {
		if !strings.Contains(note, want) {
			t.Fatalf("note has no %q:\n%s", want, note)
		}
	}
	if strings.Count(note, "\n") != 1 {
		t.Fatalf("note = %q, want one line per skill", note)
	}
}

func TestNoteEmptyWithoutSkills(t *testing.T) {
	set := skills.Load(skills.Config{Enabled: true}, "", t.TempDir(), t.TempDir())
	if set.Note() != "" {
		t.Fatalf("note = %q, want nothing for a project without skills", set.Note())
	}
}

func TestLoadSwitchedOff(t *testing.T) {
	root := t.TempDir()
	writeSkill(t, filepath.Join(root, ".ksh", "skills"), "deploy", "---\ndescription: Ship it\n---\n")

	set := skills.Load(skills.Config{}, "", filepath.Join(root, ".ksh"), root)
	if set.Enabled() || set.Note() != "" || len(set.List()) != 0 {
		t.Fatalf("set = %+v, want a switched-off feature to say nothing", set.List())
	}
	report, err := set.Status("")
	if err != nil {
		t.Fatalf("Status() error = %v", err)
	}
	if !strings.Contains(report, "switched off") {
		t.Fatalf("report = %q, want the switch named", report)
	}
}

func TestStatusOneSkillShowsTheFile(t *testing.T) {
	root := t.TempDir()
	body := "---\nname: deploy\ndescription: Ship it\n---\n\nRun the steps.\n"
	writeSkill(t, filepath.Join(root, ".ksh", "skills"), "deploy", body)

	set := skills.Load(skills.Config{Enabled: true}, "", filepath.Join(root, ".ksh"), root)

	report, err := set.Status("deploy")
	if err != nil {
		t.Fatalf("Status(deploy) error = %v", err)
	}
	if !strings.Contains(report, "Run the steps.") {
		t.Fatalf("report = %q, want the skill file text", report)
	}
	if _, err := set.Status("nope"); err == nil {
		t.Fatal("Status(nope) = nil error, want the unknown skill reported")
	}
}
