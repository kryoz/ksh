package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/tools"
)

func TestAppRunsWithFakeModel(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if application.Model().ID != "demo" {
		t.Fatalf("Model().ID = %q, want demo", application.Model().ID)
	}
	// The page reader, the language server checks and the memory tools are on by
	// default; the search tool needs a configured backend, which the isolated
	// test home does not provide.
	if got := application.Agent.Tools().Names(); len(got) != 16 {
		t.Fatalf("Tools().Names() = %v, want sixteen tools", got)
	}

	if err := application.Agent.Prompt(context.Background(), "hello"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	settled := false
	for event := range application.Agent.Events() {
		if event.Type == protocol.EventAgentSettled {
			settled = true
			break
		}
	}
	if !settled {
		t.Fatal("agent never settled")
	}

	messages := application.Agent.Messages()
	if len(messages) != 2 || messages[0].Content != "hello" {
		t.Fatalf("messages = %+v", messages)
	}
}

// TestAppRTKReportsOptimizer covers the wiring of the feature into the app:
// the /rtk report is text the server renders, and an unknown action fails.
func TestAppRTKReportsOptimizer(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tests := []struct {
		action string
		want   string
	}{
		{action: "show", want: "read compaction=off"},
		{action: "stats", want: "no data yet"},
		{action: "help", want: "usage: /rtk"},
	}

	for _, test := range tests {
		report, err := application.RTK(context.Background(), test.action)
		if err != nil {
			t.Fatalf("RTK(%q) error = %v", test.action, err)
		}
		var payload struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal(report, &payload); err != nil {
			t.Fatalf("RTK(%q) report is not the expected shape: %v", test.action, err)
		}
		if !strings.Contains(payload.Text, test.want) {
			t.Fatalf("RTK(%q) = %q, want it to contain %q", test.action, payload.Text, test.want)
		}
	}

	if _, err := application.RTK(context.Background(), "teleport"); err == nil {
		t.Fatal("RTK accepted an unknown action")
	}
}

// TestAppDetectLangStoresTheLanguage covers the /detect-lang command: the scan
// picks the language that owns the source, the project config carries it, and
// the report says whether a built-in prompt exists for it.
func TestAppDetectLangStoresTheLanguage(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	cases := []struct {
		name        string
		source      string
		want        string
		wantProfile bool
	}{
		{name: "a go project gets its profile", source: "main.go", want: "go", wantProfile: true},
		{name: "a language with no profile is stored too", source: "app.py", want: "python", wantProfile: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			isolateGlobalConfig(t)
			writeProject(t, root, "demo")
			writeSource(t, root, tc.source, strings.Repeat("x", 2000))
			writeSource(t, root, "run.sh", "echo hi\n")

			application, err := app.New(app.Options{Root: root})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			defer func() { _ = application.Close() }()

			raw, err := application.DetectLang(context.Background())
			if err != nil {
				t.Fatalf("DetectLang() error = %v", err)
			}

			var payload struct {
				Language string `json:"language"`
				Config   string `json:"config"`
				Profile  bool   `json:"profile"`
				Text     string `json:"text"`
			}
			if err := json.Unmarshal(raw, &payload); err != nil {
				t.Fatalf("DetectLang() report is not the expected shape: %v", err)
			}
			if payload.Language != tc.want {
				t.Fatalf("language = %q, want %q", payload.Language, tc.want)
			}
			if payload.Profile != tc.wantProfile {
				t.Fatalf("profile = %v, want %v", payload.Profile, tc.wantProfile)
			}

			data, err := os.ReadFile(filepath.Join(root, ".ksh", "config.json"))
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			if !strings.Contains(string(data), `"primaryProjectLang": "`+tc.want+`"`) {
				t.Fatalf("the project config = %s, want primaryProjectLang %q", data, tc.want)
			}
			if !strings.Contains(payload.Text, "primary language: "+tc.want) {
				t.Fatalf("report = %q, want it to name the language", payload.Text)
			}
		})
	}
}

// TestAppPicksUpTheStoredLanguage pins the point of the command: a session
// started after the language was stored carries the built-in profile in its
// system prompt, and a session started before it does not.
func TestAppPicksUpTheStoredLanguage(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeSource(t, root, "main.go", strings.Repeat("x", 2000))

	before, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	report, _, err := before.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	if strings.Contains(string(report), "system_lang") {
		t.Fatalf("the report of a project with no stored language carries a profile: %s", report)
	}
	if _, err := before.DetectLang(context.Background()); err != nil {
		t.Fatalf("DetectLang() error = %v", err)
	}
	if err := before.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	after, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = after.Close() }()

	report, _, err = after.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	if !strings.Contains(string(report), "builtin://system_lang/go") {
		t.Fatalf("the report of a go project carries no go profile: %s", report)
	}
}

func TestAppAnalyticsBlocksBadTemplate(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "broken")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if _, _, err := application.Agent.Preview(); err == nil {
		t.Fatal("Preview() expected a template error")
	}
}

func TestAppRejectsUnknownModel(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	if _, err := app.New(app.Options{Root: root, ModelID: "nope"}); err == nil {
		t.Fatal("New() expected an error for an unknown model")
	}
}

func TestAppSessionSelection(t *testing.T) {
	// t.Setenv forbids t.Parallel: the tests isolate the global config.
	cases := []struct {
		name string
		run  func(t *testing.T, root string) *app.App
		// keep says the run must reopen the previous file instead of starting
		// a fresh one.
		keep bool
	}{
		{
			name: "plain run starts a new session",
			run: func(t *testing.T, root string) *app.App {
				opened, err := app.New(app.Options{Root: root})
				if err != nil {
					t.Fatalf("New() error = %v", err)
				}

				return opened
			},
		},
		{
			name: "continue opens the most recent session",
			run: func(t *testing.T, root string) *app.App {
				opened, err := app.New(app.Options{Root: root, Continue: true})
				if err != nil {
					t.Fatalf("New() error = %v", err)
				}

				return opened
			},
			keep: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			isolateGlobalConfig(t)
			writeProject(t, root, "demo")

			first, err := app.New(app.Options{Root: root})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			if _, err := first.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "kept"}); err != nil {
				t.Fatalf("AppendMessage() error = %v", err)
			}
			firstPath := first.Session().Path()
			_ = first.Close()

			second := tc.run(t, root)
			defer func() { _ = second.Close() }()

			reopened := second.Session().Path() == firstPath
			if reopened != tc.keep {
				t.Fatalf("session path = %s, reopened = %v, want reopened = %v",
					second.Session().Path(), reopened, tc.keep)
			}
			messages := second.Session().Messages()
			if !tc.keep && len(messages) != 0 {
				t.Fatalf("messages = %d, want a fresh session", len(messages))
			}
			if tc.keep && (len(messages) != 1 || messages[0].Content != "kept") {
				t.Fatalf("messages = %+v, want the previous conversation", messages)
			}
		})
	}
}

func TestAppNewSessionRotatesInPlace(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if _, err := application.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "first"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	previous := application.Session().Path()

	path, err := application.NewSession()
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if path == previous {
		t.Fatalf("NewSession() path = %s, want a new file", path)
	}
	if application.Session().Path() != path {
		t.Fatalf("Session().Path() = %s, want the new file", application.Session().Path())
	}
	if len(application.Agent.Messages()) != 0 {
		t.Fatalf("messages = %+v, want an empty conversation", application.Agent.Messages())
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want no file for a session that wrote nothing", path, err)
	}
}

// TestAppNewSessionReadsConfigAgain pins what a session rotation re-reads: a
// config edit made while the client runs must stay out of the running
// conversation and come into force for the conversation the rotation opens.
func TestAppNewSessionReadsConfigAgain(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	cases := []struct {
		name string
		// edit lays the configuration change on disk while the app is running.
		edit func(t *testing.T, root string)
		// inForce reports the change in the running app.
		inForce func(t *testing.T, application *app.App) bool
	}{
		{
			name: "mcp server",
			edit: func(t *testing.T, root string) {
				writeProjectConfig(t, root, `{"mcp":{"servers":{"demo":{"command":"ksh-no-such-mcp"}}}}`)
			},
			inForce: func(_ *testing.T, application *app.App) bool {
				return strings.Contains(strings.Join(application.MCPReport(), "\n"), `"demo"`)
			},
		},
		{
			name: "feature tool",
			edit: func(t *testing.T, root string) {
				writeProjectConfig(t, root, `{"research":{"enabled":true}}`)
			},
			inForce: func(_ *testing.T, application *app.App) bool {
				_, ok := application.Agent.Tools().Get("research")

				return ok
			},
		},
		{
			name: "prompt slot",
			edit: func(t *testing.T, root string) {
				path := filepath.Join(root, ".ksh", "SYSTEM.md")
				if err := os.WriteFile(path, []byte("Be verbose.\n"), 0o600); err != nil {
					t.Fatalf("writing %s: %v", path, err)
				}
			},
			inForce: func(t *testing.T, application *app.App) bool {
				return strings.Contains(compiledSystem(t, application), "Be verbose.")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			isolateGlobalConfig(t)
			writeProject(t, root, "demo")

			application, err := app.New(app.Options{Root: root})
			if err != nil {
				t.Fatalf("New() error = %v", err)
			}
			defer func() { _ = application.Close() }()
			// The prompt files are read at the first compile: the conversation the
			// edit lands on is one that has already compiled its prompt.
			compiledSystem(t, application)

			tc.edit(t, root)
			if tc.inForce(t, application) {
				t.Fatal("the edited config is in force before the rotation, want the rotation to bring it in")
			}

			if _, err := application.NewSession(); err != nil {
				t.Fatalf("NewSession() error = %v", err)
			}
			if !tc.inForce(t, application) {
				t.Fatal("NewSession() kept the config the app started with, want the edited one")
			}
		})
	}
}

// compiledSystem compiles the request of the running app and returns the system
// layers glued, which is where a prompt-slot edit shows up.
func compiledSystem(t *testing.T, application *app.App) string {
	t.Helper()

	plan, err := application.Agent.Compiler().Compile(nil, nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}

	var out strings.Builder
	for _, layer := range plan.Layers {
		out.WriteString(layer.Text)
	}

	return out.String()
}

func TestAppDeleteSessions(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	appendLine(t, application, "one")
	first := application.Session().Path()

	if _, err := application.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	appendLine(t, application, "two")
	active := application.Session().Path()

	if _, err := application.DeleteSession(active); err == nil {
		t.Fatal("DeleteSession() of the open session = nil, want it refused")
	}
	deleted, err := application.DeleteSession(first)
	if err != nil {
		t.Fatalf("DeleteSession(%s) error = %v", first, err)
	}
	if deleted != first {
		t.Fatalf("DeleteSession(%s) = %s, want the deleted path", first, deleted)
	}
	if _, statErr := os.Stat(first); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want the file gone", first, statErr)
	}

	list, err := application.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(list) != 1 || list[0].Path != active {
		t.Fatalf("ListSessions() = %+v, want the open session alone", list)
	}

	// A third session of the family gives delete_all one file to take: the open
	// one stays.
	if _, err := application.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	appendLine(t, application, "three")

	open := application.Session().Path()
	removed, err := application.DeleteSessions()
	if err != nil {
		t.Fatalf("DeleteSessions() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("DeleteSessions() removed = %d, want the one closed session", removed)
	}
	if _, statErr := os.Stat(open); statErr != nil {
		t.Fatalf("Stat(%s) = %v, want the open session kept", open, statErr)
	}
	if _, statErr := os.Stat(active); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want the closed session gone", active, statErr)
	}
	list, err = application.ListSessions()
	if err != nil {
		t.Fatalf("ListSessions() error = %v", err)
	}
	if len(list) != 1 || list[0].Path != open {
		t.Fatalf("ListSessions() = %+v, want the open session alone", list)
	}
}

// appendLine writes one message into the app's session, which is the moment the
// file of a session comes to life: an empty session is a name, not a file.
func appendLine(t *testing.T, application *app.App, text string) {
	t.Helper()

	msg := provider.Message{Role: provider.RoleUser, Content: text}
	if _, err := application.Session().AppendMessage(msg); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
}

// isolateGlobalConfig points the home directory at an empty directory, so the
// tests read only the project they built. Without it a developer's own
// ~/.ksh joins every configuration merge.
func isolateGlobalConfig(t *testing.T) {
	t.Helper()

	t.Setenv("HOME", t.TempDir())
}

func writeProject(t *testing.T, root, modelID string) {
	t.Helper()

	dir := filepath.Join(root, ".ksh")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}

	catalog := `{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64}]}`
	if err := os.WriteFile(filepath.Join(dir, "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SYSTEM.md"), []byte("Be terse.\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	system := "Head for {{ cwd }}."
	if modelID == "broken" {
		system = "Head for {{ missing_variable }}."
	}
	if err := os.WriteFile(filepath.Join(dir, "SYSTEM_HEAD.md"), []byte(system+"\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	agents := "# project rules\nUse the tools.\n"
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte(agents), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if !strings.Contains(agents, "tools") {
		t.Fatal("fixture is broken")
	}
}

// writeCatalog replaces the model catalog of the project, laying the model ids a
// test switches between over the one writeProject builds.
func writeCatalog(t *testing.T, root, catalog string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// writeSource lays one source file of the project on disk, creating the
// directories it needs.
func writeSource(t *testing.T, root, name, content string) {
	t.Helper()

	full := filepath.Join(root, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatalf("MkdirAll(%s) error = %v", name, err)
	}
	if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile(%s) error = %v", name, err)
	}
}

// TestAppPromptCarriesRootContextAndEnvironment checks the two built-in pieces of
// the prompt end to end: AGENTS.md is read from the project root, and the
// environment layer names the project and the clock without tripping the
// volatile-prefix rule that would block the request.
func TestAppPromptCarriesRootContextAndEnvironment(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("Keep diffs small.\n"), 0o600); err != nil {
		t.Fatalf("writing AGENTS.md: %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	raw, verdict, err := application.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	if verdict == "block" {
		t.Fatalf("verdict = block, want the pinned environment layer to pass analytics: %s", raw)
	}

	var report struct {
		Sections []struct {
			Slot string `json:"slot"`
			Path string `json:"path"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}

	var contextLayer, environment bool
	for _, section := range report.Sections {
		switch {
		case section.Slot == "context" && strings.HasSuffix(section.Path, "AGENTS.md"):
			contextLayer = true
		case section.Slot == "system_head" && section.Path == "builtin://environment":
			environment = true
		}
	}
	if !contextLayer {
		t.Fatalf("sections = %s, want the project root AGENTS.md as a context layer", raw)
	}
	if !environment {
		t.Fatalf("sections = %s, want the built-in environment layer", raw)
	}
}

// TestAppResearchWiring covers the mode switched on: the tool joins the
// registry, and the /research command answers with a rendered report.
func TestAppResearchWiring(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	enableResearch(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if got := application.Agent.Tools().Names(); len(got) != 17 {
		t.Fatalf("Tools().Names() = %v, want the research tool added", got)
	}

	var activity []string
	report, err := application.Research(context.Background(), "what is here?", "", "", func(chunk string) {
		activity = append(activity, chunk)
	})
	if err != nil {
		t.Fatalf("Research() error = %v", err)
	}
	var payload struct {
		Mode string `json:"mode"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(report, &payload); err != nil {
		t.Fatalf("Research() report is not the expected shape: %v", err)
	}
	if payload.Mode != "fresh" {
		t.Fatalf("mode = %q, want fresh", payload.Mode)
	}
	if !strings.Contains(payload.Text, "research mode: fresh") {
		t.Fatalf("report = %q, want the mode declared in words", payload.Text)
	}
	if len(activity) == 0 || !strings.Contains(activity[0], `"kind":"head"`) ||
		!strings.Contains(activity[0], `"role":"research"`) {
		t.Fatalf("activity = %q, want the child stream to reach the caller", activity)
	}

	if !hasToolingNote(t, application) {
		t.Fatal("the tooling note layer is missing, so the model is never told about the research tool")
	}
}

// TestAppResearchRefusedWhenOff pins the default: a plain run has no research
// tool and says so on the command.
func TestAppResearchRefusedWhenOff(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	for _, name := range application.Agent.Tools().Names() {
		if name == "research" {
			t.Fatal("the research tool is registered while the mode is off")
		}
	}
	if _, err := application.Research(context.Background(), "goal", "", "", nil); err == nil {
		t.Fatal("Research() accepted a run while the mode is off")
	}
	// The tooling note is not the signal here: the todoist role ships on, so a
	// plain run carries its note. The research signal is the registry and the
	// command above; a run with no child roles at all is pinned by
	// TestAppTodoistOffLeavesTheTodoSchemaWhole.
}

// enableResearch writes the project config section that switches the mode on.
func enableResearch(t *testing.T, root string) {
	t.Helper()

	body := `{"research":{"enabled":true,"budgetRequests":2}}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("writing the research config: %v", err)
	}
}

// TestAppTodoistWiring covers the role switched on: the run op joins the todo
// schema and the tooling note names the delegation.
func TestAppTodoistWiring(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	enableTodoist(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tool, ok := application.Agent.Tools().Get("todo")
	if !ok {
		t.Fatalf("Tools().Names() = %v, want the todo tool", application.Agent.Tools().Names())
	}
	if !strings.Contains(string(tool.Schema()), `"run"`) {
		t.Fatal("the todo schema hides run while the role is on")
	}
	if !hasToolingNote(t, application) {
		t.Fatal("the tooling note layer is missing, so the model is never told about the run op")
	}
}

// TestAppTodoistOffLeavesTheTodoSchemaWhole pins the switch back off: with the
// section disabled the todo tool is a pure list manager, and a run with no
// child role at all pays nothing in the tooling layer.
func TestAppTodoistOffLeavesTheTodoSchemaWhole(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	disableTodoist(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tool, ok := application.Agent.Tools().Get("todo")
	if !ok {
		t.Fatalf("Tools().Names() = %v, want the todo tool", application.Agent.Tools().Names())
	}
	if strings.Contains(string(tool.Schema()), `"run"`) {
		t.Fatal("the todo schema offers run while the role is switched off")
	}
	if hasToolingNote(t, application) {
		t.Fatal("the tooling note is present while no child role is on, so a plain run pays for a tool it has not")
	}
}

// enableTodoist writes the project config section that switches the role on.
func enableTodoist(t *testing.T, root string) {
	t.Helper()

	body := `{"todoist":{"enabled":true,"budgetRequests":2}}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("writing the todoist config: %v", err)
	}
}

// disableTodoist writes the project config section that switches the role off.
func disableTodoist(t *testing.T, root string) {
	t.Helper()

	// The compaction feature is off here too: the test measures the tooling note
	// the child roles add, and a plain run must pay for no feature guidance.
	body := `{"todoist":{"enabled":false},"blackhole":{"enabled":false}}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("writing the todoist config: %v", err)
	}
}

// TestAppTodoistOnByDefault pins the built-in default: a session that keeps a
// todo list can delegate a task without editing configuration, so the run op is
// in the schema and the model is told about it.
func TestAppTodoistOnByDefault(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tool, ok := application.Agent.Tools().Get("todo")
	if !ok {
		t.Fatalf("Tools().Names() = %v, want the todo tool", application.Agent.Tools().Names())
	}
	if !strings.Contains(string(tool.Schema()), `"run"`) {
		t.Fatal("the todo schema hides run, want the work role on by default")
	}
	if !hasToolingNote(t, application) {
		t.Fatal("the tooling note layer is missing, so the model is never told about the run op")
	}
}

// hasToolingNote reports whether the compiled prompt carries the feature guidance
// layer, the place the model is told about a tool the schema just gained.
func hasToolingNote(t *testing.T, application *app.App) bool {
	t.Helper()

	raw, _, err := application.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	var report struct {
		Sections []struct {
			Slot string `json:"slot"`
			Path string `json:"path"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}

	for _, section := range report.Sections {
		if section.Slot == "tooling" && section.Path == "builtin://tooling_note" {
			return true
		}
	}

	return false
}

// TestAppTodoListSurvivesSessionSwitch covers the wiring of the todo tool:
// a committed list lands in the session file, a reopened session hydrates it,
// and a fresh session starts with a clean list.
func TestAppTodoListSurvivesSessionSwitch(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	sessionPath := filepath.Join(root, "session.jsonl")
	want := []tools.TodoPhase{
		{Name: "A", Tasks: []tools.TodoTask{
			{Content: "one", Status: tools.TodoInProgress},
			{Content: "two", Status: tools.TodoPending},
		}},
	}

	first, err := app.New(app.Options{Root: root, SessionPath: sessionPath})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	tool, ok := first.Agent.Tools().Get("todo")
	if !ok {
		t.Fatal("the todo tool is not registered")
	}
	result, err := tool.Execute(context.Background(),
		json.RawMessage(`{"op":"init","list":[{"phase":"A","items":["one","two"]}]}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("Execute(init) = %+v, %v", result, err)
	}
	if got := first.Todos.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Todos.Snapshot() = %+v, want %+v", got, want)
	}
	if err := first.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	second, err := app.New(app.Options{Root: root, SessionPath: sessionPath})
	if err != nil {
		t.Fatalf("New() on the saved session error = %v", err)
	}
	defer func() { _ = second.Close() }()
	if got := second.Todos.Snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("reopened Todos.Snapshot() = %+v, want %+v", got, want)
	}

	tool, ok = second.Agent.Tools().Get("todo")
	if !ok {
		t.Fatal("the reopened app lost the todo tool")
	}
	result, err = tool.Execute(context.Background(), json.RawMessage(`{"op":"done","task":"one"}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("Execute(done) = %+v, %v", result, err)
	}

	if _, err := second.NewSession(); err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if got := second.Todos.Snapshot(); len(got) != 0 {
		t.Fatalf("Todos.Snapshot() after NewSession() = %+v, want empty", got)
	}
}

// TestAppResumedSessionKeepsItsClock pins the reason a resumed conversation
// re-prefills: a reopened session stamps its environment layer with the clock
// of its own start, read from the session file name, and not with the clock of
// the run that reopened it. Same bytes, so the engine keeps the prefix it holds.
func TestAppResumedSessionKeepsItsClock(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")

	// A session file named with a clock long past, the way a resumed one is.
	path := filepath.Join(t.TempDir(), "demo-20010203-040506.789.jsonl")

	application, err := app.New(app.Options{Root: root, SessionPath: path})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	want := time.Date(2001, 2, 3, 4, 5, 6, 789_000_000, time.UTC)
	if got := application.Agent.Compiler().ChildOptions().Stamp; !got.Equal(want) {
		t.Fatalf("Compiler stamp = %v, want the clock of the session file", got)
	}
}

// TestAppSessionKeepsItsModel pins that a conversation runs on the model it was
// started with: the model a session records comes back with it, and the default of
// the project does not overwrite it.
func TestAppSessionKeepsItsModel(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	isolateGlobalConfig(t)
	root := t.TempDir()
	writeProject(t, root, "demo")
	writeCatalog(t, root, `{"default":"demo","models":[`+
		`{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},`+
		`{"id":"other","provider":"fake","contextWindow":4096,"maxOutput":64}]}`)

	first, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	other, known := first.Catalog().Get("other")
	if !known {
		t.Fatal("the catalog has no model other")
	}
	first.Agent.SetModel(other)
	appendLine(t, first, "kept")
	path := first.Session().Path()
	if err := first.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	// A reopened conversation opens on the model it ran on, not on the default.
	reopened, err := app.New(app.Options{Root: root, SessionPath: path})
	if err != nil {
		t.Fatalf("New() on the saved session error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if got := reopened.Model().ID; got != "other" {
		t.Fatalf("reopened Model().ID = %q, want the model the session recorded", got)
	}
	if _, err := reopened.Session().AppendMessage(provider.Message{
		Role: provider.RoleUser, Content: "a line of the reopened run",
	}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	// A model named for the run is not overruled by the session.
	pinned, err := app.New(app.Options{Root: root, SessionPath: path, ModelID: "demo"})
	if err != nil {
		t.Fatalf("New(ModelID) error = %v", err)
	}
	defer func() { _ = pinned.Close() }()
	if got := pinned.Model().ID; got != "demo" {
		t.Fatalf("Model().ID = %q, want the model the run asked for", got)
	}

	// Resuming into a running app is the same event: the conversation brings its
	// model with it, over the model the app was on.
	live, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() for the resume error = %v", err)
	}
	defer func() { _ = live.Close() }()
	if got := live.Model().ID; got != "demo" {
		t.Fatalf("Model().ID = %q, want the project default before a resume", got)
	}
	if _, err := live.ResumeSession(path); err != nil {
		t.Fatalf("ResumeSession() error = %v", err)
	}
	if got := live.Model().ID; got != "other" {
		t.Fatalf("Model().ID after resume = %q, want the model the session recorded", got)
	}
}
