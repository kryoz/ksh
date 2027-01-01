package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/protocol"
)

// TestAppSetProjectLoadsTheProject covers the project switch: the .ksh of the
// opened directory, its AGENTS.md, its model catalog, its tools and its session
// family replace the ones the run started with, the way they would on a `ksh`
// started in that directory.
func TestAppSetProjectLoadsTheProject(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")

	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")
	// The second project speaks with its own voice, so a switch that did not
	// rebuild the prompt is visible in the compiled layers.
	if err := os.WriteFile(filepath.Join(second, ".ksh", "SYSTEM.md"),
		[]byte("Second project rules.\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	report, err := application.SetProject(second)
	if err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	var switched struct {
		Root        string `json:"root"`
		SessionPath string `json:"session_path"`
		Model       string `json:"model"`
		Config      string `json:"config"`
	}
	if err := json.Unmarshal(report, &switched); err != nil {
		t.Fatalf("SetProject() report is not the expected shape: %v", err)
	}
	if switched.Root != second {
		t.Fatalf("root = %q, want %q", switched.Root, second)
	}
	if switched.Config != filepath.Join(second, ".ksh") {
		t.Fatalf("config = %q, want the .ksh of the opened project", switched.Config)
	}
	if switched.Model != "demo" {
		t.Fatalf("model = %q, want the catalog of the opened project", switched.Model)
	}
	if !strings.Contains(filepath.Base(switched.SessionPath), "second-") {
		t.Fatalf("session_path = %q, want a file of the opened project's family", switched.SessionPath)
	}
	if application.Root() != second {
		t.Fatalf("Root() = %q, want %q", application.Root(), second)
	}

	// The state names the project for the clients, and the switch says it out
	// loud: a status line shows the directory, not its path.
	if got, want := application.Agent.State().Project, filepath.Base(second); got != want {
		t.Fatalf("State().Project = %q, want %q", got, want)
	}
	announced := false
	for len(application.Agent.Events()) > 0 {
		if event := <-application.Agent.Events(); event.Type == protocol.EventProjectChange {
			announced = true
		}
	}
	if !announced {
		t.Fatal("the switch emitted no project_change event")
	}

	// The prompt the agent compiles now is the one a fresh app on that root
	// compiles: slots, context files and the environment layer of the project.
	got := promptLayers(t, application)
	fresh, err := app.New(app.Options{Root: second})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = fresh.Close() }()
	if want := promptLayers(t, fresh); !reflect.DeepEqual(got, want) {
		t.Fatalf("prompt layers = %v, want the layers of a run started in the project: %v", got, want)
	}

	// The tools write inside the opened project and refuse the one left behind.
	writeTool, ok := application.Agent.Tools().Get("write")
	if !ok {
		t.Fatal("Tools().Get(\"write\") not found")
	}
	args, err := json.Marshal(map[string]string{
		"path":    filepath.Join(first, "notes.txt"),
		"content": "written after the switch",
	})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	result, err := writeTool.Execute(context.Background(), args, nil)
	if err != nil {
		t.Fatalf("write.Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "outside the project root") {
		t.Fatalf("write result = %+v, want the old project refused as outside the root", result)
	}

	// The switch keeps the install's recents: the opened project is the newest.
	roots := recentRoots(t)
	if len(roots) < 2 || roots[0] != second || roots[1] != first {
		t.Fatalf("recents = %v, want the opened project above the one it replaced", roots)
	}
}

// TestAppSetProjectRefusals covers the switches a client must not get away with:
// the project that is already open, a path that is not a directory, and the
// picker that lists the directories to pick from.
func TestAppSetProjectRefusals(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")
	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")
	loose := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(loose, []byte("not a directory\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tests := []struct {
		name string
		path string
	}{
		{name: "no path", path: ""},
		{name: "a file is not a project", path: loose},
		{name: "a directory that is not there", path: filepath.Join(t.TempDir(), "missing")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := application.SetProject(test.path); err == nil {
				t.Fatalf("SetProject(%q) error = nil, want a refusal", test.path)
			}
		})
	}

	if _, err := application.SetProject(second); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	if _, err := application.SetProject(second); err == nil {
		t.Fatal("SetProject() on the open project succeeded, want a refusal")
	}

	// The picker opens on the siblings of the open project and marks the
	// directories that carry a project mark.
	list, err := application.ListProjects("")
	if err != nil {
		t.Fatalf("ListProjects() error = %v", err)
	}
	var got app.ProjectList
	if err := json.Unmarshal(list, &got); err != nil {
		t.Fatalf("ListProjects() is not the expected shape: %v", err)
	}
	if got.Root != second || got.At != filepath.Dir(second) {
		t.Fatalf("list = %+v, want the siblings of the open project", got)
	}
	var picked bool
	for _, dir := range got.Dirs {
		if dir.Path == second {
			picked = dir.Project
		}
	}
	if !picked {
		t.Fatalf("dirs = %+v, want the opened project marked as a project", got.Dirs)
	}
	var recent bool
	for _, ref := range got.Recent {
		if ref.Path == second && ref.Active {
			recent = true
		}
	}
	if !recent {
		t.Fatalf("recent = %+v, want the open project listed as active", got.Recent)
	}
}

// TestAppForgetProject covers taking one root out of the recent-project list: the
// row leaves the picker, the other rows keep their order, a directory that is
// already gone is forgotten the same, and the open project is refused.
func TestAppForgetProject(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")
	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")
	gone := filepath.Join(t.TempDir(), "gone")

	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if _, err := application.SetProject(second); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	// A root of a directory that no longer exists is the row a user most wants
	// gone, so it goes into the list the way recordProject would have left it.
	recordRecentRoot(t, gone)

	tests := []struct {
		name    string
		path    string
		removed bool
		refused bool
	}{
		{name: "a root that is in the list", path: first, removed: true},
		{name: "a root whose directory is gone", path: gone, removed: true},
		{name: "the open project is refused", path: second, refused: true},
		{name: "a root that was never recorded", path: filepath.Join(t.TempDir(), "stranger")},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			report, err := application.ForgetProject(test.path)
			if test.refused {
				if err == nil {
					t.Fatalf("ForgetProject(%q) = %s, want a refusal", test.path, report)
				}

				return
			}
			if err != nil {
				t.Fatalf("ForgetProject(%q) error = %v", test.path, err)
			}
			var got struct {
				Forgotten string `json:"forgotten"`
				Removed   bool   `json:"removed"`
			}
			if err := json.Unmarshal(report, &got); err != nil {
				t.Fatalf("ForgetProject() report is not the expected shape: %v", err)
			}
			if got.Removed != test.removed {
				t.Fatalf("removed = %v, want %v", got.Removed, test.removed)
			}
			if got.Forgotten != test.path {
				t.Fatalf("forgotten = %q, want %q", got.Forgotten, test.path)
			}
		})
	}

	roots := recentRoots(t)
	want := []string{second}
	if !reflect.DeepEqual(roots, want) {
		t.Fatalf("recents = %v, want %v", roots, want)
	}
	// The directory on disk is left alone: forgetting is a write to the list.
	if !isExistingDir(second) {
		t.Fatalf("%s is gone from disk, want the directory untouched", second)
	}
}

// TestAppRecentProjectsAreCapped covers the five-row ceiling of the picker's
// recent list: a list written by an older install shows only the newest five,
// and a switch keeps the file at five with the opened root on top.
func TestAppRecentProjectsAreCapped(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")

	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	roots := []string{first}
	for i := 0; i < 7; i++ {
		roots = append(roots, filepath.Join(t.TempDir(), fmt.Sprintf("older-%d", i)))
	}
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir() error = %v", err)
	}
	data, err := json.MarshalIndent(map[string][]string{"projects": roots}, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent() error = %v", err)
	}
	path := filepath.Join(home, ".ksh", "projects.json")
	if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	raw, err := application.ListProjects("")
	if err != nil {
		t.Fatalf("ListProjects() error = %v", err)
	}
	var list app.ProjectList
	if err := json.Unmarshal(raw, &list); err != nil {
		t.Fatalf("ListProjects() is not the expected shape: %v", err)
	}
	want := roots[:5]
	if len(list.Recent) != len(want) {
		t.Fatalf("recent = %+v, want the newest %v", list.Recent, want)
	}
	for i, ref := range list.Recent {
		if ref.Path != want[i] {
			t.Fatalf("recent[%d] = %q, want %q", i, ref.Path, want[i])
		}
	}

	sixth := t.TempDir()
	writeProject(t, sixth, "demo")
	if _, err := application.SetProject(sixth); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	want = append([]string{sixth}, want[:4]...)
	if stored := recentRoots(t); !reflect.DeepEqual(stored, want) {
		t.Fatalf("recents = %v, want %v", stored, want)
	}
}

// recordRecentRoot puts one root into the recent-project list of the isolated
// test home, the way a run that worked in it would have.
func recordRecentRoot(t *testing.T, root string) {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir() error = %v", err)
	}
	path := filepath.Join(home, ".ksh", "projects.json")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading the recent-project list: %v", err)
	}

	var doc struct {
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing the recent-project list: %v", err)
	}
	doc.Projects = append(doc.Projects, root)

	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent() error = %v", err)
	}
	if err := os.WriteFile(path, append(out, '\n'), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// isExistingDir reports whether a path is a directory that is there.
func isExistingDir(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}

// promptLayers is the prompt of the running agent as the analytics see it: the
// slot, scope and path of every layer, which is what a project switch replaces.
func promptLayers(t *testing.T, application *app.App) []string {
	t.Helper()

	raw, _, err := application.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	var report struct {
		Sections []struct {
			Slot  string `json:"slot"`
			Scope string `json:"scope"`
			Path  string `json:"path"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("Preview() report is not the expected shape: %v", err)
	}

	out := make([]string, 0, len(report.Sections))
	for _, section := range report.Sections {
		out = append(out, section.Slot+"/"+section.Scope+"/"+section.Path)
	}

	return out
}

// recentRoots reads the recent-project list of the isolated test home.
func recentRoots(t *testing.T) []string {
	t.Helper()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(home, ".ksh", "projects.json"))
	if err != nil {
		t.Fatalf("reading the recent-project list: %v", err)
	}

	var doc struct {
		Projects []string `json:"projects"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing the recent-project list: %v", err)
	}

	return doc.Projects
}

// TestAppSetProjectCarriedModelKeepsProjectEffort pins the carried-model
// switch: a model carried into a project with a saved reasoningEffort key
// opens with that effort, not with the catalog value of the carried entry.
func TestAppSetProjectCarriedModelKeepsProjectEffort(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")
	catalog := `{"default":"demo","models":[
		{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},
		{"id":"other","provider":"fake","contextWindow":4096,"maxOutput":64,"reasoningEffort":"low"}
	]}`
	writeCatalog(t, first, catalog)

	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")
	writeCatalog(t, second, catalog)
	writeProjectConfig(t, second, `{"reasoningEffort":"high"}`)

	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	other, known := application.Catalog().Get("other")
	if !known {
		t.Fatal("the catalog has no model other")
	}
	application.Agent.SetModel(other)
	if _, err := application.SetProject(second); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	if got := application.Model().ID; got != "other" {
		t.Fatalf("Model().ID = %q, want the carried other", got)
	}
	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort = %q, want the project value, not the catalog value", got)
	}
}

// TestAppSetProjectSameModelAppliesProjectEffort pins the same-id switch: the
// current model is the default of both projects, so the id check alone would
// skip the switch and the new project's effort would never land.
func TestAppSetProjectSameModelAppliesProjectEffort(t *testing.T) {
	isolateGlobalConfig(t)
	first := t.TempDir()
	writeProject(t, first, "demo")
	catalog := `{"default":"demo","models":[
		{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64}
	]}`
	writeCatalog(t, first, catalog)
	second := filepath.Join(t.TempDir(), "second")
	if err := os.MkdirAll(second, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	writeProject(t, second, "demo")
	writeCatalog(t, second, catalog)
	writeProjectConfig(t, second, `{"reasoningEffort":"high"}`)
	application, err := app.New(app.Options{Root: first})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()
	if _, err := application.SetProject(second); err != nil {
		t.Fatalf("SetProject() error = %v", err)
	}
	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort = %q, want the project value", got)
	}
}
