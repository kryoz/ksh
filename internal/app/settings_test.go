package app_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
)

// TestAppReasoningEffort pins the effort of the running model: the project config
// overrides the catalog value at startup, the command moves the running model for
// the session, and a name the harness does not know is refused.
func TestAppReasoningEffort(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeProjectConfig(t, root, `{"reasoningEffort":"low"}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if got := application.Model().ReasoningEffort; got != "low" {
		t.Fatalf("ReasoningEffort = %q, want the project value", got)
	}

	raw, err := application.SetEffort("high")
	if err != nil {
		t.Fatalf("SetEffort() error = %v", err)
	}
	if !strings.Contains(string(raw), `"effort":"high"`) {
		t.Fatalf("the report is %s, want the new effort", raw)
	}
	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort = %q, want the value the command set", got)
	}

	// The choice is saved to the project config, so a restart asks the same effort.
	if data := readProjectConfig(t, root); !strings.Contains(data, `"reasoningEffort": "high"`) {
		t.Fatalf("the config is %s, want the saved effort", data)
	}

	if _, err := application.SetEffort("ultra"); err == nil {
		t.Fatal("SetEffort(ultra) error = nil, want a refusal")
	}

	// The empty effort removes the project key: the catalog value of the model
	// rules again, and the file keeps its other keys.
	writeProjectConfig(t, root, `{"reasoningEffort":"high","primaryProjectLang":"go"}`)
	if _, err := application.SetEffort(""); err != nil {
		t.Fatalf("SetEffort() error = %v", err)
	}
	data := readProjectConfig(t, root)
	if strings.Contains(data, "reasoningEffort") {
		t.Fatalf("the config is %s, want the effort key removed", data)
	}
	if !strings.Contains(data, `"primaryProjectLang": "go"`) {
		t.Fatalf("the config is %s, want the other key kept", data)
	}
}

// readProjectConfig returns the project config file as text.
func readProjectConfig(t *testing.T, root string) string {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(root, ".ksh", "config.json"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}

	return string(data)
}

// TestAppLanguageTemplate pins the language template of the running app: the
// command writes the project config, rebuilds the prompt of the running session,
// resolves an alias to the profile that covers it, refuses a language with no
// template, and "none" removes the key, leaving the authored slots alone.
func TestAppLanguageTemplate(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	language, languages := application.Lang()
	if language != "" {
		t.Fatalf("Lang() = %q, want no template at startup", language)
	}
	if len(languages) == 0 {
		t.Fatal("Lang() offers no template to pick")
	}

	if _, err := application.SetLang("go"); err != nil {
		t.Fatalf("SetLang(go) error = %v", err)
	}
	if data := readProjectConfig(t, root); !strings.Contains(data, `"primaryProjectLang": "go"`) {
		t.Fatalf("the config is %s, want the language saved", data)
	}
	if got, _ := application.Lang(); got != "go" {
		t.Fatalf("Lang() = %q, want the language the command set", got)
	}
	if !promptHasLayer(t, application, "builtin://system_lang/go") {
		t.Fatal("the running prompt carries no Go template")
	}

	// An alias resolves to the profile that covers it, not to a missing file.
	if _, err := application.SetLang("kotlin"); err != nil {
		t.Fatalf("SetLang(kotlin) error = %v", err)
	}
	if !promptHasLayer(t, application, "builtin://system_lang/kotlin") {
		t.Fatal("the alias left the running prompt without a template")
	}

	if _, err := application.SetLang("python"); err == nil {
		t.Fatal("SetLang(python) error = nil, want a refusal: no built-in template")
	}

	// "none" removes the key: the authored slots stand alone.
	if _, err := application.SetLang("none"); err != nil {
		t.Fatalf("SetLang(none) error = %v", err)
	}
	if data := readProjectConfig(t, root); strings.Contains(data, "primaryProjectLang") {
		t.Fatalf("the config is %s, want the language key removed", data)
	}
	if promptHasLayer(t, application, "builtin://system_lang/kotlin") {
		t.Fatal("the removed template is still in the running prompt")
	}
	if !promptHasLayer(t, application, filepath.Join(root, ".ksh", "SYSTEM.md")) {
		t.Fatal("removing the template dropped an authored slot file")
	}
}

// writeProjectConfig stores one config file of the project.
func writeProjectConfig(t *testing.T, root, body string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(root, ".ksh", "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// promptHasLayer reports whether the compiled prompt of the running app carries a
// layer built from the path.
func promptHasLayer(t *testing.T, application *app.App, path string) bool {
	t.Helper()

	raw, _, err := application.Agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}

	var report struct {
		Sections []struct {
			Path string `json:"path"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}

	for _, section := range report.Sections {
		if section.Path == path {
			return true
		}
	}

	return false
}
