package app_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
)

func TestConfigPanelTasksGlobalLiveApply(t *testing.T) {
	// t.Setenv forbids t.Parallel: the test isolates the global config.
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	var applied config.TasksConfig
	calls := 0
	application, err := app.New(app.Options{
		Root: root,
		TaskConfigApply: func(cfg config.TasksConfig) {
			applied = cfg
			calls++
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	project := decodePanelSnapshot(t, mustPanel(t, application))
	foundSection := false
	for _, section := range project.Sections {
		if section.Key != "tasks" {
			continue
		}
		foundSection = true
		if section.Live || len(section.Fields) != 3 {
			t.Fatalf("project tasks section = %+v, want 3 read-only fields", section)
		}
		for _, field := range section.Fields {
			if !field.ReadOnly || !strings.Contains(field.Note, "Global setting") {
				t.Fatalf("project tasks field %q = %+v, want readOnly", field.Key, field)
			}
		}
	}
	if !foundSection {
		t.Fatal("tasks section missing from the panel")
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Changes: []protocol.ConfigChange{change("tasks", "enabled", "true")},
	}); err == nil || !strings.Contains(err.Error(), "global setting") {
		t.Fatalf("project scope tasks write error = %v, want global-only refusal", err)
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope: "global",
		Changes: []protocol.ConfigChange{
			change("tasks", "enabled", "true"),
			change("tasks", "maxWorkers", "4"),
			change("tasks", "pauseReservationMs", "1234"),
		},
	}); err != nil {
		t.Fatalf("SetConfigPanel(global tasks) error = %v", err)
	}
	if calls != 1 || !applied.Enabled || applied.MaxWorkers != 4 || applied.PauseReservationMs != 1234 {
		t.Fatalf("live apply got calls=%d cfg=%+v, want enabled/4/1234 once", calls, applied)
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope:   "global",
		Changes: []protocol.ConfigChange{change("tasks", "maxWorkers", "0")},
	}); err == nil {
		t.Fatal("maxWorkers=0 was accepted")
	}
}
func newPanelApp(t *testing.T) (*app.App, string) {
	t.Helper()

	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	return application, filepath.Join(root, ".ksh", "config.json")
}

func panelValue(t *testing.T, raw json.RawMessage, section, key string) any {
	t.Helper()

	var data struct {
		Sections []struct {
			Key    string `json:"key"`
			Fields []struct {
				Key   string `json:"key"`
				Value any    `json:"value"`
			} `json:"fields"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decoding panel: %v", err)
	}
	for _, sec := range data.Sections {
		if sec.Key != section {
			continue
		}
		for _, field := range sec.Fields {
			if field.Key == key {
				return field.Value
			}
		}
	}
	t.Fatalf("panel is missing %s.%s", section, key)

	return nil
}

func change(section, key, value string) protocol.ConfigChange {
	return protocol.ConfigChange{Section: section, Key: key, Value: json.RawMessage(value)}
}

func TestConfigPanelValidation(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		params  protocol.SetConfigParams
		wantErr string
	}{
		{
			name:    "empty changes",
			params:  protocol.SetConfigParams{},
			wantErr: "no settings",
		},
		{
			name:    "unknown section",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("ghost", "enabled", "true")}},
			wantErr: "unknown setting ghost.enabled",
		},
		{
			name:    "unknown key",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("research", "ghost", "1")}},
			wantErr: "unknown setting research.ghost",
		},
		{
			name:    "out of range number",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("research", "reportMaxChars", "10")}},
			wantErr: "outside 500..100000",
		},
		{
			name:    "wrong number type",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("research", "reportMaxChars", `"lots"`)}},
			wantErr: "expected an integer",
		},
		{
			name:    "unknown choice",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("research", "mode", `"teleport"`)}},
			wantErr: "unknown choice",
		},
		{
			name:    "unknown model",
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("research", "model", `"missing"`)}},
			wantErr: "unknown choice",
		},
		{
			name:    "env override cannot be written",
			env:     map[string]string{"KSH_RTK_ENABLED": "0"},
			params:  protocol.SetConfigParams{Changes: []protocol.ConfigChange{change("rtk", "enabled", "true")}},
			wantErr: "overridden by KSH_RTK_ENABLED",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			application, path := newPanelApp(t)
			_, err := application.SetConfigPanel(tc.params)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("SetConfigPanel() error = %v, want %q", err, tc.wantErr)
			}
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				data, readErr := os.ReadFile(path)
				if readErr != nil {
					t.Fatalf("ReadFile: %v", readErr)
				}
				if strings.Contains(string(data), "enabled") && tc.name == "empty changes" {
					t.Fatalf("config.json was written: %s", data)
				}
			}
		})
	}
}

func TestConfigPanelLiveApply(t *testing.T) {
	tests := []struct {
		name     string
		steps    []protocol.SetConfigParams
		checks   map[string]any
		fileKeys map[string]any
		tool     string
		hasTool  bool
	}{
		{
			name: "research deadline survives a second save",
			steps: []protocol.SetConfigParams{
				{Changes: []protocol.ConfigChange{
					change("research", "enabled", "true"),
					change("research", "timeoutMs", "120"),
					change("research", "reportMaxChars", "8000"),
				}},
				{Changes: []protocol.ConfigChange{change("research", "reportMaxChars", "9000")}},
			},
			checks: map[string]any{
				"research.enabled":        true,
				"research.timeoutMs":      float64(120),
				"research.reportMaxChars": float64(9000),
			},
			fileKeys: map[string]any{
				"research.enabled":        true,
				"research.timeoutMs":      float64(120000),
				"research.reportMaxChars": float64(9000),
			},
			tool:    "research",
			hasTool: true,
		},
		{
			name: "todoist can be enabled and disabled live",
			steps: []protocol.SetConfigParams{
				{Changes: []protocol.ConfigChange{change("todoist", "enabled", "false")}},
				{Changes: []protocol.ConfigChange{change("todoist", "enabled", "true"), change("todoist", "timeoutMs", "60")}},
			},
			checks: map[string]any{
				"todoist.enabled":   true,
				"todoist.timeoutMs": float64(60),
			},
			fileKeys: map[string]any{"todoist.timeoutMs": float64(60000)},
		},
		{
			name: "advisor budget and interval",
			steps: []protocol.SetConfigParams{
				{Changes: []protocol.ConfigChange{
					change("advisor", "budgetRequests", "20"),
					change("advisor", "reviewInterval", "7"),
				}},
			},
			checks: map[string]any{
				"advisor.budgetRequests": float64(20),
				"advisor.reviewInterval": float64(7),
			},
			fileKeys: map[string]any{"advisor.budgetRequests": float64(20)},
		},
		{
			name: "nested restart-only key and permission bypass",
			steps: []protocol.SetConfigParams{
				{Changes: []protocol.ConfigChange{
					change("rtk", "outputCompaction.truncate.maxChars", "20000"),
					change("permissions", "allowAll", "true"),
				}},
			},
			checks: map[string]any{"permissions.allowAll": true},
			fileKeys: map[string]any{
				"permissions.allowAll": true,
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			application, path := newPanelApp(t)
			before, err := application.ConfigPanel()
			if err != nil {
				t.Fatalf("ConfigPanel() error = %v", err)
			}
			for _, step := range tc.steps {
				if _, err := application.SetConfigPanel(step); err != nil {
					t.Fatalf("SetConfigPanel() error = %v", err)
				}
			}
			after, err := application.ConfigPanel()
			if err != nil {
				t.Fatalf("ConfigPanel() error = %v", err)
			}
			for key, want := range tc.checks {
				parts := strings.SplitN(key, ".", 2)
				if got := panelValue(t, after, parts[0], parts[1]); got != want {
					t.Fatalf("panel %s = %v (%T), want %v", key, got, got, want)
				}
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			var doc map[string]any
			if err := json.Unmarshal(data, &doc); err != nil {
				t.Fatalf("Unmarshal: %v", err)
			}
			for key, want := range tc.fileKeys {
				parts := strings.Split(key, ".")
				node := any(doc)
				for _, part := range parts {
					obj, ok := node.(map[string]any)
					if !ok {
						t.Fatalf("config.json %s is not an object", key)
					}
					node, ok = obj[part]
					if !ok {
						t.Fatalf("config.json is missing %s", key)
					}
				}
				if node != want {
					t.Fatalf("config.json %s = %v, want %v", key, node, want)
				}
			}
			if tc.name == "nested restart-only key and permission bypass" {
				got := doc["rtk"].(map[string]any)["outputCompaction"].(map[string]any)["truncate"].(map[string]any)["maxChars"]
				if got != float64(20000) {
					t.Fatalf("config.json rtk.outputCompaction.truncate.maxChars = %v, want 20000", got)
				}
			}
			if tc.tool != "" {
				_, ok := application.Agent.Tools().Get(tc.tool)
				if ok != tc.hasTool {
					t.Fatalf("tool %q present = %v, want %v", tc.tool, ok, tc.hasTool)
				}
			}
			if string(before) == string(after) && len(tc.steps) > 0 {
				t.Fatal("the panel snapshot did not change after a save")
			}
		})
	}
}

func TestConfigPanelEnvReadOnly(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		section string
		key     string
		wantEnv string
	}{
		{name: "research enabled", env: map[string]string{"KSH_RESEARCH_ENABLED": "0"}, section: "research", key: "enabled", wantEnv: "KSH_RESEARCH_ENABLED"},
		{name: "research mode", env: map[string]string{"KSH_RESEARCH_MODE": "fresh"}, section: "research", key: "mode", wantEnv: "KSH_RESEARCH_MODE"},
		{name: "todoist enabled", env: map[string]string{"KSH_TODOIST_ENABLED": "0"}, section: "todoist", key: "enabled", wantEnv: "KSH_TODOIST_ENABLED"},
		{name: "advisor enabled", env: map[string]string{"KSH_ADVISOR_ENABLED": "0"}, section: "advisor", key: "enabled", wantEnv: "KSH_ADVISOR_ENABLED"},
		{name: "advisor model", env: map[string]string{"KSH_ADVISOR_MODEL": "demo"}, section: "advisor", key: "model", wantEnv: "KSH_ADVISOR_MODEL"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for key, value := range tc.env {
				t.Setenv(key, value)
			}
			application, _ := newPanelApp(t)
			raw, err := application.ConfigPanel()
			if err != nil {
				t.Fatalf("ConfigPanel() error = %v", err)
			}
			field := panelFieldMeta(t, raw, tc.section, tc.key)
			if !field.ReadOnly || field.Env != tc.wantEnv {
				t.Fatalf("%s.%s = %+v, want readOnly with env %s", tc.section, tc.key, field, tc.wantEnv)
			}
			if !strings.Contains(field.Note, "Overridden by "+tc.wantEnv) {
				t.Fatalf("note %q is missing the override", field.Note)
			}
			if _, err := application.SetConfigPanel(protocol.SetConfigParams{
				Changes: []protocol.ConfigChange{change(tc.section, tc.key, "true")},
			}); err == nil || !strings.Contains(err.Error(), "overridden by "+tc.wantEnv) {
				t.Fatalf("SetConfigPanel() error = %v, want the override refusal", err)
			}
		})
	}
}

func TestConfigPanelEmptyEnvFileValueIsNotAnOverride(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("KSH_RTK_ENABLED=\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	writeProject(t, root, "demo")
	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	raw, err := application.ConfigPanel()
	if err != nil {
		t.Fatalf("ConfigPanel() error = %v", err)
	}
	if field := panelFieldMeta(t, raw, "rtk", "enabled"); field.ReadOnly {
		t.Fatalf("an empty env value marked rtk.enabled readOnly: %+v", field)
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Changes: []protocol.ConfigChange{change("rtk", "enabled", "false")},
	}); err != nil {
		t.Fatalf("SetConfigPanel() error = %v", err)
	}
}

func TestConfigPanelWritableSectionsAreAtomic(t *testing.T) {
	application, path := newPanelApp(t)
	// A non-object parent makes the rtk write fail after validation, so no
	// advisor key may land in config.json either.
	if err := os.WriteFile(path, []byte(`{"rtk":{"outputCompaction":5}}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	_, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("advisor", "budgetRequests", "20"),
		change("rtk", "outputCompaction.enabled", "true"),
	}})
	if err == nil || !strings.Contains(err.Error(), "not an object") {
		t.Fatalf("SetConfigPanel() error = %v, want the nested path failure", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(data), "budgetRequests") {
		t.Fatalf("a failed save wrote advisor keys: %s", data)
	}
}

func TestConfigPanelClearsAdvisorModel(t *testing.T) {
	application, path := newPanelApp(t)
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("advisor", "model", `"demo"`),
		change("advisor", "enabled", "true"),
	}}); err != nil {
		t.Fatalf("SetConfigPanel() error = %v", err)
	}
	if got := panelValue(t, mustPanel(t, application), "advisor", "model"); got != "demo" {
		t.Fatalf("advisor.model = %v, want demo", got)
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("advisor", "enabled", "false"),
		change("advisor", "model", `""`),
	}}); err != nil {
		t.Fatalf("SetConfigPanel() error = %v", err)
	}
	if got := panelValue(t, mustPanel(t, application), "advisor", "model"); got != "" {
		t.Fatalf("advisor.model = %v, want empty", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(data), `"model"`) {
		t.Fatalf("clearing advisor.model left the key in config.json: %s", data)
	}
}

func TestConfigPanelConsolidateModel(t *testing.T) {
	application, path := newPanelApp(t)
	if got := panelValue(t, mustPanel(t, application), "memory", "consolidate.model"); got != "" {
		t.Fatalf("memory.consolidate.model = %v, want empty by default", got)
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("memory", "consolidate.model", `"demo"`),
	}}); err != nil {
		t.Fatalf("SetConfigPanel() error = %v", err)
	}
	if got := readConsolidateModel(t, path); got != "demo" {
		t.Fatalf("memory.consolidate.model in config.json = %q, want demo", got)
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("memory", "consolidate.model", `"no-such-model"`),
	}}); err == nil {
		t.Fatal("unknown consolidate model was accepted")
	}
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{Changes: []protocol.ConfigChange{
		change("memory", "consolidate.model", `""`),
	}}); err != nil {
		t.Fatalf("SetConfigPanel(clear) error = %v", err)
	}
	if got := readConsolidateModel(t, path); got != "" {
		t.Fatalf("memory.consolidate.model in config.json = %q, want empty", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(data), `"model"`) {
		t.Fatalf("clearing consolidate.model left the key in config.json: %s", data)
	}
}

func readConsolidateModel(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	var doc struct {
		Memory struct {
			Consolidate struct {
				Model string `json:"model"`
			} `json:"consolidate"`
		} `json:"memory"`
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("parsing config: %v", err)
	}
	return doc.Memory.Consolidate.Model
}

func mustPanel(t *testing.T, application *app.App) json.RawMessage {
	t.Helper()
	raw, err := application.ConfigPanel()
	if err != nil {
		t.Fatalf("ConfigPanel() error = %v", err)
	}
	return raw
}

func panelFieldMeta(t *testing.T, raw json.RawMessage, section, key string) struct {
	ReadOnly bool   `json:"readOnly"`
	Env      string `json:"env"`
	Note     string `json:"note"`
} {
	t.Helper()
	var data struct {
		Sections []struct {
			Key    string `json:"key"`
			Fields []struct {
				Key      string `json:"key"`
				ReadOnly bool   `json:"readOnly"`
				Env      string `json:"env"`
				Note     string `json:"note"`
			} `json:"fields"`
		} `json:"sections"`
	}
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decoding panel: %v", err)
	}
	for _, sec := range data.Sections {
		if sec.Key != section {
			continue
		}
		for _, field := range sec.Fields {
			if field.Key == key {
				return struct {
					ReadOnly bool   `json:"readOnly"`
					Env      string `json:"env"`
					Note     string `json:"note"`
				}{ReadOnly: field.ReadOnly, Env: field.Env, Note: field.Note}
			}
		}
	}
	t.Fatalf("panel is missing %s.%s", section, key)
	return struct {
		ReadOnly bool   `json:"readOnly"`
		Env      string `json:"env"`
		Note     string `json:"note"`
	}{}
}

func newScopedPanelApp(t *testing.T) (*app.App, string, string) {
	t.Helper()

	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatalf("UserHomeDir() error = %v", err)
	}
	return application, filepath.Join(home, ".ksh", "config.json"), filepath.Join(root, ".ksh", "config.json")
}

type panelFieldState struct {
	Value          any    `json:"value"`
	ScopedValue    any    `json:"scopedValue"`
	InheritedValue any    `json:"inheritedValue"`
	Default        any    `json:"default"`
	Source         string `json:"source"`
}

type panelSnapshot struct {
	Scope         string `json:"scope"`
	Config        string `json:"config"`
	GlobalConfig  string `json:"globalConfig"`
	ProjectConfig string `json:"projectConfig"`
	Scopes        []struct {
		Key    string `json:"key"`
		Label  string `json:"label"`
		Config string `json:"config"`
	} `json:"scopes"`
	Sections []struct {
		Key    string `json:"key"`
		Live   bool   `json:"live"`
		Note   string `json:"note"`
		Fields []struct {
			Key            string `json:"key"`
			Value          any    `json:"value"`
			ScopedValue    any    `json:"scopedValue"`
			InheritedValue any    `json:"inheritedValue"`
			Default        any    `json:"default"`
			Source         string `json:"source"`
			ReadOnly       bool   `json:"readOnly"`
			Note           string `json:"note"`
		} `json:"fields"`
	} `json:"sections"`
}

func decodePanelSnapshot(t *testing.T, raw json.RawMessage) panelSnapshot {
	t.Helper()
	var data panelSnapshot
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatalf("decoding panel: %v", err)
	}
	return data
}

func (s panelSnapshot) state(section, key string) panelFieldState {
	for _, sec := range s.Sections {
		if sec.Key != section {
			continue
		}
		for _, field := range sec.Fields {
			if field.Key == key {
				return panelFieldState{
					Value:          field.Value,
					ScopedValue:    field.ScopedValue,
					InheritedValue: field.InheritedValue,
					Default:        field.Default,
					Source:         field.Source,
				}
			}
		}
	}
	panic("panel is missing " + section + "." + key)
}

func readConfigDoc(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("ReadFile(%s): %v", path, err)
	}
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatalf("Unmarshal(%s): %v", path, err)
	}
	return doc
}

func configPathValue(doc map[string]any, path string) any {
	var node any = doc
	for _, part := range strings.Split(path, ".") {
		obj, ok := node.(map[string]any)
		if !ok {
			return nil
		}
		node, ok = obj[part]
		if !ok {
			return nil
		}
	}
	return node
}

func TestConfigPanelScopes(t *testing.T) {
	application, globalPath, projectPath := newScopedPanelApp(t)

	project := decodePanelSnapshot(t, mustPanel(t, application))
	if project.Scope != "project" || project.Config != projectPath {
		t.Fatalf("default panel scope = %q (%s), want project (%s)", project.Scope, project.Config, projectPath)
	}
	if len(project.Scopes) != 2 || project.Scopes[0].Key != "global" || project.Scopes[1].Key != "project" {
		t.Fatalf("panel scopes = %+v, want global and project", project.Scopes)
	}
	if project.Scopes[0].Config != globalPath || project.Scopes[1].Config != projectPath {
		t.Fatalf("scope paths = %+v, want %s and %s", project.Scopes, globalPath, projectPath)
	}
	if _, err := application.ConfigPanelFor("other"); err == nil || !strings.Contains(err.Error(), "unknown config scope") {
		t.Fatalf("ConfigPanelFor(other) error = %v, want unknown config scope", err)
	}

	global := decodePanelSnapshot(t, mustPanelFor(t, application, "global"))
	if global.Scope != "global" || global.Config != globalPath {
		t.Fatalf("global panel scope = %q (%s)", global.Scope, global.Config)
	}
	for _, section := range global.Sections {
		if section.Key == "tasks" {
			if !section.Live || !strings.Contains(section.Note, "immediately") {
				t.Fatalf("global tasks section = live %v, note %q, want live apply", section.Live, section.Note)
			}
			continue
		}
		if section.Live {
			t.Fatalf("global section %q is live", section.Key)
		}
		if !strings.Contains(section.Note, "global config") {
			t.Fatalf("global section %q note = %q, want the restart note", section.Key, section.Note)
		}
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope: "global",
		Changes: []protocol.ConfigChange{
			change("research", "enabled", "true"),
			change("research", "timeoutMs", "120"),
			change("rtk", "outputCompaction.truncate.maxChars", "20000"),
		},
	}); err != nil {
		t.Fatalf("SetConfigPanel(global) error = %v", err)
	}
	if doc := readConfigDoc(t, projectPath); doc != nil {
		t.Fatalf("a global write touched the project config: %v", doc)
	}
	doc := readConfigDoc(t, globalPath)
	if configPathValue(doc, "research.enabled") != true || configPathValue(doc, "research.timeoutMs") != float64(120000) {
		t.Fatalf("global config research = %v, want enabled and 120000ms", doc["research"])
	}
	if got := configPathValue(doc, "rtk.outputCompaction.truncate.maxChars"); got != float64(20000) {
		t.Fatalf("global nested key = %v, want 20000", got)
	}

	// Global defaults are written to disk, but the open project keeps running
	// on the snapshot it was built with until the next session or switch.
	project = decodePanelSnapshot(t, mustPanel(t, application))
	if got := project.state("research", "enabled"); got.Value != false || got.InheritedValue != true || got.Source != "global" {
		t.Fatalf("project research.enabled after global write = %+v, want false with global inheritance true", got)
	}
	global = decodePanelSnapshot(t, mustPanelFor(t, application, "global"))
	if got := global.state("research", "enabled"); got.ScopedValue != true || got.InheritedValue != false || got.Source != "global" {
		t.Fatalf("global research.enabled = %+v, want scoped true", got)
	}
	if got := global.state("research", "timeoutMs"); got.ScopedValue != float64(120) {
		t.Fatalf("global timeoutMs in seconds = %+v, want 120", got.ScopedValue)
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Changes: []protocol.ConfigChange{change("research", "enabled", "false")},
	}); err != nil {
		t.Fatalf("SetConfigPanel(project) error = %v", err)
	}
	if got := readConfigDoc(t, projectPath); configPathValue(got, "research.enabled") != false {
		t.Fatalf("project config = %v, want explicit false", got)
	}
	project = decodePanelSnapshot(t, mustPanel(t, application))
	if got := project.state("research", "enabled"); got.ScopedValue != false || got.Source != "project" {
		t.Fatalf("project research.enabled = %+v, want scoped false", got)
	}
	global = decodePanelSnapshot(t, mustPanelFor(t, application, "global"))
	if got := global.state("research", "enabled"); got.ScopedValue != true || got.Value != false {
		t.Fatalf("global research.enabled = %+v, want scoped true and running false", got)
	}

	// A null change removes only the targeted scope's key.
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Changes: []protocol.ConfigChange{{Section: "research", Key: "enabled", Value: json.RawMessage("null")}},
	}); err != nil {
		t.Fatalf("SetConfigPanel(reset project) error = %v", err)
	}
	project = decodePanelSnapshot(t, mustPanel(t, application))
	if got := project.state("research", "enabled"); got.ScopedValue != nil || got.InheritedValue != true || got.Source != "global" {
		t.Fatalf("project research.enabled after reset = %+v, want global inheritance", got)
	}
	if got := configPathValue(readConfigDoc(t, projectPath), "research.enabled"); got != nil {
		t.Fatalf("project config still has research.enabled = %v", got)
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope:   "global",
		Changes: []protocol.ConfigChange{{Section: "research", Key: "enabled", Value: json.RawMessage("null")}},
	}); err != nil {
		t.Fatalf("SetConfigPanel(reset global) error = %v", err)
	}
	global = decodePanelSnapshot(t, mustPanelFor(t, application, "global"))
	if got := global.state("research", "enabled"); got.ScopedValue != nil || got.InheritedValue != false || got.Source != "default" {
		t.Fatalf("global research.enabled after reset = %+v, want default inheritance", got)
	}
}

func mustPanelFor(t *testing.T, application *app.App, scope string) json.RawMessage {
	t.Helper()
	raw, err := application.ConfigPanelFor(scope)
	if err != nil {
		t.Fatalf("ConfigPanelFor(%s) error = %v", scope, err)
	}
	return raw
}

func TestConfigPanelGlobalAdvisorValidation(t *testing.T) {
	application, globalPath, projectPath := newScopedPanelApp(t)
	// The open project supplies a model, but global defaults must stand alone.
	if err := os.WriteFile(projectPath, []byte(`{"advisor":{"model":"demo"}}`), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	catalog := `{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64}]}`
	if err := os.WriteFile(filepath.Join(filepath.Dir(globalPath), "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile(global models.json): %v", err)
	}
	// Rebuild so the open project sees its model.
	t.Cleanup(func() { _ = application.Close() })
	_ = application.Close()
	root := filepath.Dir(filepath.Dir(projectPath))
	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	_, err = application.SetConfigPanel(protocol.SetConfigParams{
		Scope:   "global",
		Changes: []protocol.ConfigChange{change("advisor", "enabled", "true")},
	})
	if err == nil || !strings.Contains(err.Error(), "advisor has no model") {
		t.Fatalf("SetConfigPanel(global advisor enabled) error = %v, want missing model", err)
	}
	if got := configPathValue(readConfigDoc(t, globalPath), "advisor.enabled"); got != nil {
		t.Fatalf("failed global write left advisor.enabled = %v", got)
	}

	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope: "global",
		Changes: []protocol.ConfigChange{
			change("advisor", "model", `"demo"`),
			change("advisor", "enabled", "true"),
		},
	}); err != nil {
		t.Fatalf("SetConfigPanel(global advisor with model) error = %v", err)
	}
	if got := configPathValue(readConfigDoc(t, globalPath), "advisor.enabled"); got != true {
		t.Fatalf("global advisor.enabled = %v, want true", got)
	}
}

func TestConfigPanelGlobalDoesNotApplyLive(t *testing.T) {
	application, _, _ := newScopedPanelApp(t)
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Scope: "global",
		Changes: []protocol.ConfigChange{
			change("permissions", "allowAll", "true"),
			change("research", "enabled", "true"),
		},
	}); err != nil {
		t.Fatalf("SetConfigPanel(global) error = %v", err)
	}
	if _, ok := application.Agent.Tools().Get("research"); ok {
		t.Fatal("a global research.enabled write added the live research tool")
	}
	// A project-scope write still applies live.
	if _, err := application.SetConfigPanel(protocol.SetConfigParams{
		Changes: []protocol.ConfigChange{change("research", "enabled", "true")},
	}); err != nil {
		t.Fatalf("SetConfigPanel(project) error = %v", err)
	}
	if _, ok := application.Agent.Tools().Get("research"); !ok {
		t.Fatal("a project research.enabled write did not add the live research tool")
	}
}
