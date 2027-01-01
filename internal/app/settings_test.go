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

// TestAppSwitchModelKeepsProjectEffort pins the model switch of the rail
// pick: the project effort saved with SetEffort survives a switch to a model
// whose catalog entry has no effort, instead of falling back to the endpoint
// default.
func TestAppSwitchModelKeepsProjectEffort(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	catalog := `{"default":"demo","models":[
		{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},
		{"id":"other","provider":"fake","contextWindow":4096,"maxOutput":64,"reasoningEffort":"low"}
	]}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	writeProjectConfig(t, root, `{"reasoningEffort":"high"}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("initial ReasoningEffort = %q, want the project value", got)
	}
	if err := application.SwitchModel("other"); err != nil {
		t.Fatalf("SwitchModel() error = %v", err)
	}
	if got := application.Model().ID; got != "other" {
		t.Fatalf("Model() = %q, want %q", got, "other")
	}
	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort after switch = %q, want the project value, not the catalog value", got)
	}
	if err := application.SwitchModel("missing"); err == nil {
		t.Fatal("SwitchModel(missing) error = nil, want a refusal")
	}
}

// TestAppEffortWithReasoningOff pins the priority of the model switch over the
// effort command: a non-empty effort is refused before anything is saved, while
// clearing the project key stays available.
func TestAppEffortWithReasoningOff(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	catalog := `{"default":"demo","models":[{"id":"demo","provider":"fake","reasoning":false,"contextWindow":4096,"maxOutput":64}]}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	writeProjectConfig(t, root, `{"reasoningEffort":"high","primaryProjectLang":"go"}`)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if _, err := application.SetEffort("low"); err == nil || !strings.Contains(err.Error(), "reasoning is switched off") {
		t.Fatalf("SetEffort(low) error = %v, want a refusal naming the switch", err)
	}
	var saved map[string]any
	if err := json.Unmarshal([]byte(readProjectConfig(t, root)), &saved); err != nil {
		t.Fatalf("decoding the config: %v", err)
	}
	if saved["reasoningEffort"] != "high" {
		t.Fatalf("the config is %v, want the saved effort untouched", saved)
	}
	if got := application.Model().ReasoningEffort; got != "high" {
		t.Fatalf("ReasoningEffort = %q, want the running model untouched", got)
	}

	if _, err := application.SetEffort(""); err != nil {
		t.Fatalf("SetEffort() error = %v, want clearing the project key to succeed", err)
	}
	saved = map[string]any{}
	if err := json.Unmarshal([]byte(readProjectConfig(t, root)), &saved); err != nil {
		t.Fatalf("decoding the config: %v", err)
	}
	if _, ok := saved["reasoningEffort"]; ok {
		t.Fatalf("the config is %v, want the effort key removed", saved)
	}
	if saved["primaryProjectLang"] != "go" {
		t.Fatalf("the config is %v, want the other key kept", saved)
	}
}

// TestAppDefaultModel pins the default model of an install: the command writes the
// key of the global catalog, a later run without --model opens on it, and a model
// the global catalog does not declare is refused, because a default that file does
// not know stops the loader.
func TestAppDefaultModel(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	home := t.TempDir()
	t.Setenv("HOME", home)

	globalDir := filepath.Join(home, ".ksh")
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	catalog := `{"default":"demo","models":[
		{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},
		{"id":"other","provider":"fake","contextWindow":4096,"maxOutput":64}
	]}`
	if err := os.WriteFile(filepath.Join(globalDir, "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if got := application.Model().ID; got != "demo" {
		t.Fatalf("Model() = %q, want the catalog default", got)
	}

	raw, err := application.SetDefaultModel("other")
	if err != nil {
		t.Fatalf("SetDefaultModel() error = %v", err)
	}
	if !strings.Contains(string(raw), `"model":"other"`) {
		t.Fatalf("the report is %s, want the saved model", raw)
	}

	saved, err := os.ReadFile(filepath.Join(globalDir, "models.json"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !strings.Contains(string(saved), `"default": "other"`) {
		t.Fatalf("the catalog is %s, want the saved default", saved)
	}
	if !strings.Contains(string(saved), `"id": "other"`) {
		t.Fatalf("the catalog is %s, want the model entries kept", saved)
	}

	// The next run of the install opens on the saved default.
	next, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = next.Close() }()

	if got := next.Model().ID; got != "other" {
		t.Fatalf("the next run opened on %q, want the saved default", got)
	}

	if _, err := application.SetDefaultModel("missing"); err == nil {
		t.Fatal("SetDefaultModel(missing) error = nil, want a refusal")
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

// TestAppChangeStyle pins the change style of the running app: the command
// writes the project config, rebuilds the prompt of the running session and
// swaps the style layer, refuses an unknown style, and restrained removes
// the key, leaving the default layer in place.
func TestAppChangeStyle(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if got, styles := application.Style(); got != "" || len(styles) != 2 {
		t.Fatalf("Style() = %q, %v, want the restrained default and two styles", got, styles)
	}
	if !promptHasLayer(t, application, "builtin://style/restrained") {
		t.Fatal("the running prompt carries no restrained style layer")
	}

	if _, err := application.SetStyle("creative"); err != nil {
		t.Fatalf("SetStyle(creative) error = %v", err)
	}
	if data := readProjectConfig(t, root); !strings.Contains(data, `"promptStyle": "creative"`) {
		t.Fatalf("the config is %s, want the style saved", data)
	}
	if got, _ := application.Style(); got != "creative" {
		t.Fatalf("Style() = %q, want the style the command set", got)
	}
	if !promptHasLayer(t, application, "builtin://style/creative") {
		t.Fatal("the running prompt carries no creative style layer")
	}

	if _, err := application.SetStyle("bold"); err == nil {
		t.Fatal("SetStyle(bold) error = nil, want a refusal: no such style")
	}

	// Restrained is the default: the key goes, the layer stays.
	if _, err := application.SetStyle("restrained"); err != nil {
		t.Fatalf("SetStyle(restrained) error = %v", err)
	}
	if data := readProjectConfig(t, root); strings.Contains(data, "promptStyle") {
		t.Fatalf("the config is %s, want the style key removed", data)
	}
	if !promptHasLayer(t, application, "builtin://style/restrained") {
		t.Fatal("restrained left the running prompt without a style layer")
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
