package app

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/lsp"
	"github.com/kryoz/ksh/internal/mcp"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/rtk"
	"github.com/kryoz/ksh/internal/skills"
	"github.com/kryoz/ksh/internal/web"
)

const (
	panelKindBool    = "bool"
	panelKindInt     = "int"
	panelKindSeconds = "seconds"
	panelKindSelect  = "select"

	panelDynamicModels  = "models"
	panelDynamicEfforts = "efforts"

	restartNote       = "Saved to the project config; takes effect on the next session or project switch."
	globalRestartNote = "Saved to the global config; takes effect on the next session or project switch."
	tasksGlobalNote   = "Global task queue settings; changes apply immediately to the running manager."
	tasksReadOnlyNote = "Global setting: switch to Global defaults to edit."
)

type panelOption struct {
	Value string `json:"value"`
	Label string `json:"label"`
}

type panelField struct {
	Key            string        `json:"key"`
	Label          string        `json:"label"`
	Kind           string        `json:"kind"`
	Value          any           `json:"value"`
	ScopedValue    any           `json:"scopedValue"`
	InheritedValue any           `json:"inheritedValue"`
	ProjectValue   any           `json:"projectValue"`
	Default        any           `json:"default"`
	Source         string        `json:"source"`
	Options        []panelOption `json:"options,omitempty"`
	Min            *int          `json:"min,omitempty"`
	Max            *int          `json:"max,omitempty"`
	Env            string        `json:"env,omitempty"`
	Note           string        `json:"note,omitempty"`
	ReadOnly       bool          `json:"readOnly,omitempty"`
}

type panelSection struct {
	Key    string       `json:"key"`
	Label  string       `json:"label"`
	Live   bool         `json:"live"`
	Note   string       `json:"note,omitempty"`
	Fields []panelField `json:"fields"`
}

type panelScope struct {
	Key    string `json:"key"`
	Label  string `json:"label"`
	Config string `json:"config"`
}

type configPanelData struct {
	Scope         string         `json:"scope"`
	Scopes        []panelScope   `json:"scopes"`
	Config        string         `json:"config"`
	GlobalConfig  string         `json:"globalConfig"`
	ProjectConfig string         `json:"projectConfig"`
	Sections      []panelSection `json:"sections"`
}

type panelValues struct {
	research      child.Config
	todoist       child.Config
	advisor       advisor.Config
	allowAll      bool
	rtk           rtk.Config
	blackhole     blackhole.Config
	lsp           lsp.Config
	web           web.Config
	mcp           mcp.Config
	memory        memory.Config
	skills        skills.Config
	tasks         config.TasksConfig
	catalog       *config.Catalog
	globalConfig  string
	projectConfig string
	rawGlobal     map[string]json.RawMessage
	rawProject    map[string]json.RawMessage
	env           []string
}

type panelFieldSpec struct {
	key        string
	label      string
	kind       string
	options    []panelOption
	dynamic    string
	min        int
	max        int
	bounded    bool
	env        string
	note       string
	emptyLabel string
	get        func(panelValues) any
	def        any
}

type panelSectionSpec struct {
	key        string
	label      string
	live       bool
	note       string
	globalOnly bool
	fields     []panelFieldSpec
}

// ConfigPanel reports the editable sections of the project config.json with the
// values the open project runs on, the built-in defaults and the vocabularies
// of every pick. The panel is declarative so the web client needs no per-key code.
func (a *App) ConfigPanel() (json.RawMessage, error) {
	return a.ConfigPanelFor("")
}

// ConfigPanelFor reports the same schema for one config scope: project or global.
func (a *App) ConfigPanelFor(scope string) (json.RawMessage, error) {
	target, err := normalizePanelScope(scope)
	if err != nil {
		return nil, err
	}
	return a.configPanelFor(a.current(), target)
}

func (a *App) configPanelFor(proj *project, scope string) (json.RawMessage, error) {
	vals, err := a.panelValuesFor(proj)
	if err != nil {
		return nil, err
	}
	specs := panelSpecs()
	sections := make([]panelSection, 0, len(specs))
	for _, spec := range specs {
		live, note := spec.live, spec.note
		if spec.globalOnly {
			if scope == protocol.ConfigScopeGlobal {
				live, note = true, tasksGlobalNote
			} else {
				live, note = false, tasksReadOnlyNote
			}
		} else if scope == protocol.ConfigScopeGlobal {
			live, note = false, globalRestartNote
		}
		section := panelSection{Key: spec.key, Label: spec.label, Live: live, Note: note}
		for _, field := range spec.fields {
			built := buildPanelField(field, vals, spec.key, scope)
			if spec.globalOnly && scope != protocol.ConfigScopeGlobal {
				built.ReadOnly = true
				built.Note = tasksReadOnlyNote
			}
			section.Fields = append(section.Fields, built)
		}
		sections = append(sections, section)
	}
	out, err := json.Marshal(configPanelData{
		Scope: scope,
		Scopes: []panelScope{
			{Key: protocol.ConfigScopeGlobal, Label: "Global defaults", Config: vals.globalConfig},
			{Key: protocol.ConfigScopeProject, Label: "This project", Config: vals.projectConfig},
		},
		Config:        panelTargetConfig(vals, scope),
		GlobalConfig:  vals.globalConfig,
		ProjectConfig: vals.projectConfig,
		Sections:      sections,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the config panel: %w", err)
	}

	return out, nil
}

// SetConfigPanel validates the changes against the panel schema, writes them in
// one atomic pass to the targeted scope's config.json and applies the live
// sections of the open project for the project scope. A validation or live
// failure restores the previous file.
func (a *App) SetConfigPanel(params protocol.SetConfigParams) (json.RawMessage, error) {
	if len(params.Changes) == 0 {
		return nil, fmt.Errorf("no settings to save")
	}
	scope, err := normalizePanelScope(params.Scope)
	if err != nil {
		return nil, err
	}
	a.configMu.Lock()
	defer a.configMu.Unlock()

	proj := a.current()
	vals, err := a.panelValuesFor(proj)
	if err != nil {
		return nil, err
	}
	specs := panelSpecs()
	bySection := map[string]config.SectionChanges{}
	for _, change := range params.Changes {
		sectionSpec, field, ok := findPanelField(specs, change.Section, change.Key)
		if !ok {
			return nil, fmt.Errorf("unknown setting %s.%s", change.Section, change.Key)
		}
		if sectionSpec.globalOnly && scope != protocol.ConfigScopeGlobal {
			return nil, fmt.Errorf("%s.%s is a global setting: select the global scope to edit it", change.Section, change.Key)
		}
		if field.env != "" && hasPanelEnv(vals.env, field.env) {
			return nil, fmt.Errorf("%s.%s is overridden by %s", change.Section, change.Key, field.env)
		}
		value, err := decodePanelValue(field, vals, change.Value)
		if err != nil {
			return nil, fmt.Errorf("%s.%s: %w", change.Section, change.Key, err)
		}
		stored := value
		// An empty model or effort removes the key so the global default
		// rules again, the same way SetAdvisor clears reasoningEffort.
		if value == "" && (change.Section == "advisor" && (change.Key == "model" || change.Key == "reasoningEffort") ||
			change.Section == "memory" && change.Key == "consolidate.model") {
			stored = nil
		}
		if bySection[change.Section] == nil {
			bySection[change.Section] = config.SectionChanges{}
		}
		bySection[change.Section][change.Key] = stored
	}

	path := panelTargetConfig(vals, scope)
	before, readErr := os.ReadFile(path)
	if readErr != nil && !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("reading config %s: %w", path, readErr)
	}
	if err := config.WriteSections(path, bySection); err != nil {
		return nil, err
	}
	rollback := func(err error) error {
		if rbErr := restorePanelConfig(path, before, readErr); rbErr != nil {
			return fmt.Errorf("%w (restoring config.json: %v)", err, rbErr)
		}
		return err
	}

	// Global defaults must be self-contained: validating them against the open
	// project's merged state would accept a global advisor with no model.
	advCfg, err := panelAdvisorFor(vals, scope)
	if err != nil {
		return nil, rollback(err)
	}
	catalog := proj.catalog
	if scope == protocol.ConfigScopeGlobal {
		catalog, err = config.LoadCatalog(filepath.Join(proj.globalDir, "models.json"))
		if err != nil {
			return nil, rollback(err)
		}
	}
	if err := validatePanelAdvisor(advCfg, catalog); err != nil {
		return nil, rollback(err)
	}
	if bySection["tasks"] != nil {
		tasksCfg, err := config.LoadTasks(vals.globalConfig)
		if err != nil {
			return nil, rollback(err)
		}
		a.applyTasksConfig(tasksCfg)
	}
	if scope == protocol.ConfigScopeProject {
		if err := a.applyPanelLive(proj, vals, bySection, advCfg); err != nil {
			return nil, rollback(err)
		}
	}

	return a.configPanelFor(proj, scope)
}

func (a *App) applyTasksConfig(cfg config.TasksConfig) {
	if a.build.TaskConfigApply != nil {
		a.build.TaskConfigApply(cfg)
	}
}

// applyPanelLive swaps the runtime state of the live sections after config.json
// is written. Advisor runs first: its runtime build is the only step that can
// fail, so a failure leaves the other live sections untouched.
func (a *App) applyPanelLive(proj *project, vals panelValues, bySection map[string]config.SectionChanges, advCfg advisor.Config) error {
	if bySection["advisor"] != nil {
		rt, err := startAdvisorWith(proj, a.Agent, a.analyzer, advCfg)
		if err != nil {
			return err
		}
		proj.stopAdvisor(a.Agent)
		proj.advisor = rt
		if rt != nil {
			a.Agent.SetTurnEndHook(rt.Notify)
		}
		proj.advisorConfig = advCfg
	}
	if bySection["research"] != nil {
		cfg, err := panelChildFor(vals, "research")
		if err != nil {
			return err
		}
		model, backend, modelErr := childBackend(proj.catalog, cfg)
		if modelErr != nil {
			model, backend = provider.Model{}, nil
		}
		proj.researchConfig = cfg
		opts := proj.childOptions(a.Agent, a.analyzer, model, backend)
		proj.setResearchRunner(child.New(a.Agent, child.ResearchRole(), cfg, opts, nil))
	}
	if bySection["todoist"] != nil {
		cfg, err := panelChildFor(vals, "todoist")
		if err != nil {
			return err
		}
		model, backend, modelErr := childBackend(proj.catalog, cfg)
		if modelErr != nil {
			model, backend = provider.Model{}, nil
		}
		proj.todoistConfig = cfg
		opts := proj.childOptions(a.Agent, a.analyzer, model, backend)
		opts.Notify = proj.checks
		proj.setTodoistRunner(child.New(a.Agent, child.TodoistRole(), cfg, opts, nil))
	}
	return nil
}

func restorePanelConfig(path string, before []byte, readErr error) error {
	if os.IsNotExist(readErr) {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(path, before, 0o600)
}

func (a *App) panelValuesFor(proj *project) (panelValues, error) {
	if proj == nil {
		return panelValues{}, fmt.Errorf("app: no project is open")
	}
	var err error
	vals := panelValues{
		rtk:           proj.rtkConfig,
		blackhole:     proj.blackholeConfig,
		lsp:           proj.lspConfig,
		web:           proj.webConfig,
		mcp:           proj.mcpConfig,
		memory:        proj.memoryConfig,
		skills:        proj.skillsConfig,
		research:      proj.researchConfig,
		todoist:       proj.todoistConfig,
		advisor:       proj.advisorConfig,
		catalog:       proj.catalog,
		globalConfig:  filepath.Join(proj.globalDir, "config.json"),
		projectConfig: filepath.Join(proj.projectDir, "config.json"),
		env:           proj.env,
	}
	if vals.rawGlobal, err = loadPanelDoc(vals.globalConfig); err != nil {
		return vals, err
	}
	if vals.rawProject, err = loadPanelDoc(vals.projectConfig); err != nil {
		return vals, err
	}
	if vals.tasks, err = config.LoadTasks(vals.globalConfig); err != nil {
		return vals, err
	}
	if vals.allowAll, err = config.LoadPermissionsAllowAll(vals.globalConfig, vals.projectConfig); err != nil {
		return vals, err
	}
	return vals, nil
}

func buildPanelField(spec panelFieldSpec, vals panelValues, sectionKey, scope string) panelField {
	field := panelField{
		Key:            spec.key,
		Label:          spec.label,
		Kind:           spec.kind,
		Value:          spec.get(vals),
		ScopedValue:    panelScopedValue(spec, vals, sectionKey, scope),
		InheritedValue: panelInheritedValue(spec, vals, sectionKey, scope),
		ProjectValue:   panelProjectValue(spec, vals, sectionKey),
		Default:        spec.def,
		Source:         panelFieldSource(spec, vals, sectionKey, scope),
		Env:            spec.env,
		Note:           spec.note,
	}
	if spec.bounded {
		field.Min, field.Max = intPtr(spec.min), intPtr(spec.max)
	}
	if len(spec.options) > 0 {
		field.Options = spec.options
	}
	switch spec.dynamic {
	case panelDynamicModels:
		field.Options = modelOptions(vals.catalog, spec.emptyLabel)
	case panelDynamicEfforts:
		field.Options = effortOptions()
	}
	if spec.env != "" && hasPanelEnv(vals.env, spec.env) {
		field.ReadOnly = true
		field.Note = "Overridden by " + spec.env + "."
		if spec.note != "" {
			field.Note += " " + spec.note
		}
	}
	return field
}

func modelOptions(catalog *config.Catalog, emptyLabel string) []panelOption {
	options := []panelOption{{Value: "", Label: emptyLabel}}
	if catalog != nil {
		for _, model := range catalog.List() {
			label := model.Name
			if label == "" {
				label = model.ID
			}
			options = append(options, panelOption{Value: model.ID, Label: label})
		}
	}
	return options
}

func effortOptions() []panelOption {
	options := []panelOption{{Value: "", Label: "endpoint default"}}
	for _, effort := range provider.Efforts() {
		options = append(options, panelOption{Value: effort, Label: effort})
	}
	return options
}

func findPanelField(specs []panelSectionSpec, sectionKey, key string) (panelSectionSpec, panelFieldSpec, bool) {
	for _, section := range specs {
		if section.key != sectionKey {
			continue
		}
		for _, field := range section.fields {
			if field.key == key {
				return section, field, true
			}
		}
	}
	return panelSectionSpec{}, panelFieldSpec{}, false
}

func decodePanelValue(field panelFieldSpec, vals panelValues, raw json.RawMessage) (any, error) {
	if len(raw) == 0 {
		return nil, fmt.Errorf("a value is required")
	}
	// A null change removes the key from the targeted scope so it inherits again.
	if string(raw) == "null" {
		return nil, nil
	}
	switch field.kind {
	case panelKindBool:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("expected a boolean: %w", err)
		}
		return value, nil
	case panelKindInt, panelKindSeconds:
		var value int
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("expected an integer: %w", err)
		}
		if field.bounded && (value < field.min || value > field.max) {
			return nil, fmt.Errorf("value %d is outside %d..%d", value, field.min, field.max)
		}
		if field.kind == panelKindSeconds {
			if int64(value) > math.MaxInt/1000 {
				return nil, fmt.Errorf("value %d is too large", value)
			}
			return value * 1000, nil
		}
		return value, nil
	case panelKindSelect:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, fmt.Errorf("expected a string: %w", err)
		}
		options := field.options
		switch field.dynamic {
		case panelDynamicModels:
			options = modelOptions(vals.catalog, "")
		case panelDynamicEfforts:
			options = effortOptions()
		}
		for _, option := range options {
			if option.Value == value {
				return value, nil
			}
		}
		return nil, fmt.Errorf("unknown choice %q", value)
	}
	return nil, fmt.Errorf("unsupported field kind %q", field.kind)
}

func normalizePanelScope(scope string) (string, error) {
	if scope == "" || scope == protocol.ConfigScopeProject {
		return protocol.ConfigScopeProject, nil
	}
	if scope == protocol.ConfigScopeGlobal {
		return protocol.ConfigScopeGlobal, nil
	}
	return "", fmt.Errorf("unknown config scope %q", scope)
}

func panelTargetConfig(vals panelValues, scope string) string {
	if scope == protocol.ConfigScopeGlobal {
		return vals.globalConfig
	}
	return vals.projectConfig
}

func loadPanelDoc(path string) (map[string]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return map[string]json.RawMessage{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading config %s: %w", path, err)
	}
	doc := map[string]json.RawMessage{}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	if doc == nil {
		doc = map[string]json.RawMessage{}
	}
	return doc, nil
}

func lookupPanelKey(doc map[string]json.RawMessage, section, dotted string) (any, bool) {
	raw, ok := doc[section]
	if !ok {
		return nil, false
	}
	var node any
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil, false
	}
	cur := node
	for _, part := range strings.Split(dotted, ".") {
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		cur, ok = obj[part]
		if !ok {
			return nil, false
		}
	}
	return cur, true
}

// normalizePanelScoped converts a raw config.json value into the unit the panel
// shows: seconds fields are stored as milliseconds in the files.
func normalizePanelScoped(kind string, raw any) any {
	if raw == nil {
		return nil
	}
	switch kind {
	case panelKindBool:
		switch value := raw.(type) {
		case bool:
			return value
		case string:
			return config.Truthy(value)
		}
	case panelKindInt, panelKindSeconds:
		var num int
		switch value := raw.(type) {
		case float64:
			if value != math.Trunc(value) {
				return nil
			}
			num = int(value)
		case string:
			parsed, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil {
				return nil
			}
			num = parsed
		default:
			return nil
		}
		if kind == panelKindSeconds {
			return num / 1000
		}
		return num
	case panelKindSelect:
		if value, ok := raw.(string); ok {
			return value
		}
	}
	return nil
}

func panelScopedValue(spec panelFieldSpec, vals panelValues, sectionKey, scope string) any {
	doc := vals.rawProject
	if scope == protocol.ConfigScopeGlobal {
		doc = vals.rawGlobal
	}
	raw, ok := lookupPanelKey(doc, sectionKey, spec.key)
	if !ok {
		return nil
	}
	return normalizePanelScoped(spec.kind, raw)
}

// panelInheritedValue is what applies when the selected scope's key is removed:
// the global file for the project scope, the built-in default for global.
func panelInheritedValue(spec panelFieldSpec, vals panelValues, sectionKey, scope string) any {
	if scope == protocol.ConfigScopeProject {
		if raw, ok := lookupPanelKey(vals.rawGlobal, sectionKey, spec.key); ok {
			return normalizePanelScoped(spec.kind, raw)
		}
	}
	return spec.def
}

func panelProjectValue(spec panelFieldSpec, vals panelValues, sectionKey string) any {
	raw, ok := lookupPanelKey(vals.rawProject, sectionKey, spec.key)
	if !ok {
		return nil
	}
	return normalizePanelScoped(spec.kind, raw)
}

func panelFieldSource(spec panelFieldSpec, vals panelValues, sectionKey, scope string) string {
	if spec.env != "" && hasPanelEnv(vals.env, spec.env) {
		return "env"
	}
	if scope == protocol.ConfigScopeGlobal {
		if _, ok := lookupPanelKey(vals.rawGlobal, sectionKey, spec.key); ok {
			return "global"
		}
		return "default"
	}
	if _, ok := lookupPanelKey(vals.rawProject, sectionKey, spec.key); ok {
		return "project"
	}
	if _, ok := lookupPanelKey(vals.rawGlobal, sectionKey, spec.key); ok {
		return "global"
	}
	return "default"
}

func panelEnvValue(env []string, key string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	prefix := key + "="
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, prefix); ok {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

// panelAdvisorFor reads the advisor section from disk after a write, so removed
// keys and the merged global/project state are both reflected. Global defaults
// are validated on their own: the open project must not supply what they lack.
func panelAdvisorFor(vals panelValues, scope string) (advisor.Config, error) {
	if scope == protocol.ConfigScopeGlobal {
		return config.LoadAdvisorFiles(vals.globalConfig)
	}
	cfg, err := config.LoadAdvisorFiles(vals.globalConfig, vals.projectConfig)
	if err != nil {
		return cfg, err
	}
	if value := panelEnvValue(vals.env, config.EnvAdvisorEnabled); value != "" {
		cfg.Enabled = config.Truthy(value)
	}
	if value := panelEnvValue(vals.env, config.EnvAdvisorModel); value != "" {
		cfg.Model = value
	}
	return cfg.Normalized(), nil
}

func panelChildFor(vals panelValues, section string) (child.Config, error) {
	var (
		cfg child.Config
		err error
	)
	switch section {
	case "research":
		cfg, err = config.LoadResearchFiles(vals.globalConfig, vals.projectConfig)
		if err == nil {
			if value := panelEnvValue(vals.env, config.EnvResearchEnabled); value != "" {
				cfg.Enabled = config.Truthy(value)
			}
			if value := panelEnvValue(vals.env, config.EnvResearchMode); value != "" {
				cfg.Mode = value
			}
			cfg = cfg.Normalized()
		}
	case "todoist":
		cfg, err = config.LoadTodoistFiles(vals.globalConfig, vals.projectConfig)
		if err == nil {
			if value := panelEnvValue(vals.env, config.EnvTodoistEnabled); value != "" {
				cfg.Enabled = config.Truthy(value)
			}
			cfg = cfg.Normalized()
		}
	}
	return cfg, err
}

func validatePanelAdvisor(cfg advisor.Config, catalog *config.Catalog) error {
	if cfg.Enabled && cfg.Model == "" {
		return fmt.Errorf("advisor has no model: set advisor.model in config.json or pass a model")
	}
	if cfg.Model != "" {
		if _, ok := catalog.Get(cfg.Model); !ok {
			return fmt.Errorf("advisor model %q is not in the catalog", cfg.Model)
		}
	}
	if !provider.ValidEffort(cfg.ReasoningEffort) {
		return fmt.Errorf("unknown reasoning effort %q", cfg.ReasoningEffort)
	}
	return nil
}
func intPtr(value int) *int {
	return &value
}

func optList(values ...string) []panelOption {
	options := make([]panelOption, 0, len(values))
	for _, value := range values {
		options = append(options, panelOption{Value: value, Label: value})
	}
	return options
}

// hasPanelEnv reports whether an override is active in the process or came from
// the project's env files, which buildProject applies for the build alone.
func hasPanelEnv(env []string, key string) bool {
	return panelEnvValue(env, key) != ""
}
func childFields(def child.Config, get func(panelValues) child.Config, enabledEnv, modeEnv string) []panelFieldSpec {
	return []panelFieldSpec{
		{key: "enabled", label: "Enabled", kind: panelKindBool, env: enabledEnv,
			get: func(v panelValues) any { return get(v).Enabled }, def: def.Enabled},
		{key: "mode", label: "Mode", kind: panelKindSelect, env: modeEnv,
			options: []panelOption{{Value: child.ModeFresh, Label: "fresh"}},
			note:    "The declared clone mode is not implemented.",
			get:     func(v panelValues) any { return get(v).Mode }, def: def.Mode},
		{key: "model", label: "Model", kind: panelKindSelect, dynamic: panelDynamicModels, emptyLabel: "parent model",
			note: "Empty uses the parent's model.",
			get:  func(v panelValues) any { return get(v).Model }, def: ""},
		{key: "reasoningEffort", label: "Reasoning effort", kind: panelKindSelect, dynamic: panelDynamicEfforts,
			get: func(v panelValues) any { return get(v).ReasoningEffort }, def: ""},
		{key: "reportMaxChars", label: "Report limit (chars)", kind: panelKindInt, min: 500, max: 100000, bounded: true,
			get: func(v panelValues) any { return get(v).ReportMaxChars }, def: def.ReportMaxChars},
		{key: "prefixSupportMs", label: "Prefix probe deadline (ms)", kind: panelKindInt, min: 100, max: 60000, bounded: true,
			get: func(v panelValues) any { return get(v).PrefixSupportMs }, def: def.PrefixSupportMs},
		{key: "timeoutMs", label: "Run deadline (seconds, 0 = no limit)", kind: panelKindSeconds, min: 0, max: 3600, bounded: true,
			get: func(v panelValues) any { return get(v).TimeoutMs / 1000 }, def: def.TimeoutMs / 1000},
	}
}

func panelSpecs() []panelSectionSpec {
	rtkDef := rtk.DefaultConfig()
	bhDef := blackhole.DefaultConfig()
	lspDef := lsp.DefaultConfig()
	webDef := web.DefaultConfig()
	mcpDef := mcp.DefaultConfig()
	memDef := memory.DefaultConfig()
	skillsDef := skills.DefaultConfig()
	tasksDef := config.DefaultTasksConfig()
	advDef := advisor.DefaultConfig()

	return []panelSectionSpec{
		{
			key: "tasks", label: "Task queue", live: true, globalOnly: true,
			fields: []panelFieldSpec{
				{key: "enabled", label: "Auto-start queued tasks", kind: panelKindBool,
					get: func(v panelValues) any { return v.tasks.Enabled }, def: tasksDef.Enabled},
				{key: "maxWorkers", label: "Max workers", kind: panelKindInt, min: 1, max: 1000, bounded: true,
					get: func(v panelValues) any { return v.tasks.MaxWorkers }, def: tasksDef.MaxWorkers},
				{key: "pauseReservationMs", label: "Pause reservation (ms, 0 = none)", kind: panelKindInt, min: 0, max: 3600000, bounded: true,
					get: func(v panelValues) any { return v.tasks.PauseReservationMs }, def: tasksDef.PauseReservationMs},
			},
		},
		{
			key: "research", label: "Research subagent", live: true,
			fields: childFields(child.DefaultConfig(), func(v panelValues) child.Config { return v.research }, config.EnvResearchEnabled, config.EnvResearchMode),
		},
		{
			key: "todoist", label: "Todoist subagent", live: true,
			fields: childFields(child.DefaultTodoistConfig(), func(v panelValues) child.Config { return v.todoist }, config.EnvTodoistEnabled, ""),
		},
		{
			key: "advisor", label: "Advisor", live: true,
			note: "Background reviewer; changes restart the watcher immediately.",
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool, env: config.EnvAdvisorEnabled,
					get: func(v panelValues) any { return v.advisor.Enabled }, def: advDef.Enabled},
				{key: "model", label: "Model", kind: panelKindSelect, dynamic: panelDynamicModels, emptyLabel: "none", env: config.EnvAdvisorModel,
					note: "Required when the advisor is enabled.",
					get:  func(v panelValues) any { return v.advisor.Model }, def: ""},
				{key: "reasoningEffort", label: "Reasoning effort", kind: panelKindSelect, dynamic: panelDynamicEfforts,
					get: func(v panelValues) any { return v.advisor.ReasoningEffort }, def: ""},
				{key: "reviewMode", label: "Review mode", kind: panelKindSelect,
					options: []panelOption{{Value: advisor.ReviewModeTurn, Label: "Every turn"}, {Value: advisor.ReviewModeAgentEnd, Label: "Only at agent end"}},
					get:     func(v panelValues) any { return v.advisor.ReviewMode }, def: advDef.ReviewMode},
				{key: "reviewInterval", label: "Review every Nth turn", kind: panelKindInt, min: 1, max: 16, bounded: true,
					get: func(v panelValues) any { return v.advisor.ReviewInterval }, def: advDef.ReviewInterval},
				{key: "maxNotesPerUpdate", label: "Max notes per review", kind: panelKindInt, min: 1, max: 32, bounded: true,
					get: func(v panelValues) any { return v.advisor.MaxNotesPerUpdate }, def: advDef.MaxNotesPerUpdate},
				{key: "immuneTurns", label: "Immune turns after an interrupt", kind: panelKindInt, min: 0, max: 16, bounded: true,
					get: func(v panelValues) any { return v.advisor.ImmuneTurns }, def: advDef.ImmuneTurns},
				{key: "continueSeverity", label: "Severity that wakes an idle agent", kind: panelKindSelect,
					options: []panelOption{{Value: advisor.SeverityNit, Label: "nit"}, {Value: advisor.SeverityConcern, Label: "concern"}, {Value: advisor.SeverityBlocker, Label: "blocker"}},
					get:     func(v panelValues) any { return v.advisor.ContinueSeverity }, def: advDef.ContinueSeverity},
				{key: "budgetRequests", label: "Model calls per review", kind: panelKindInt, min: 1, max: 64, bounded: true,
					get: func(v panelValues) any { return v.advisor.BudgetRequests }, def: advDef.BudgetRequests},
			},
		},
		{
			key: "permissions", label: "Permissions", live: true,
			fields: []panelFieldSpec{
				{key: "allowAll", label: "Allow all gated tools without asking", kind: panelKindBool,
					note: "Turning this on skips the approval gate for the whole project.",
					get:  func(v panelValues) any { return v.allowAll }, def: false},
			},
		},
		{
			key: "rtk", label: "Output optimizer (rtk)", note: restartNote,
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool, env: "KSH_RTK_ENABLED",
					get: func(v panelValues) any { return v.rtk.Enabled }, def: rtkDef.Enabled},
				{key: "mode", label: "Mode", kind: panelKindSelect, env: "KSH_RTK_MODE",
					options: []panelOption{{Value: rtk.ModeRewrite, Label: rtk.ModeRewrite}, {Value: rtk.ModeSuggest, Label: rtk.ModeSuggest}},
					get:     func(v panelValues) any { return v.rtk.Mode }, def: rtkDef.Mode},
				{key: "guardWhenMissing", label: "Pass commands through when rtk is missing", kind: panelKindBool,
					get: func(v panelValues) any { return v.rtk.GuardWhenMissing }, def: rtkDef.GuardWhenMissing},
				{key: "showRewriteNotices", label: "Announce every rewrite to the model", kind: panelKindBool,
					get: func(v panelValues) any { return v.rtk.ShowRewriteNotices }, def: rtkDef.ShowRewriteNotices},
				{key: "outputCompaction.enabled", label: "Output compaction", kind: panelKindBool,
					get: func(v panelValues) any { return v.rtk.Compaction.Enabled }, def: rtkDef.Compaction.Enabled},
				{key: "outputCompaction.readCompaction.enabled", label: "Lossy read compaction", kind: panelKindBool,
					note: "Off keeps file reads exact.",
					get:  func(v panelValues) any { return v.rtk.Compaction.ReadCompaction }, def: rtkDef.Compaction.ReadCompaction},
				{key: "outputCompaction.sourceCodeFiltering", label: "Source code filtering", kind: panelKindSelect,
					options: optList(rtk.FilterNone, rtk.FilterMinimal, rtk.FilterAggressive),
					get:     func(v panelValues) any { return v.rtk.Compaction.SourceFiltering }, def: rtkDef.Compaction.SourceFiltering},
				{key: "outputCompaction.smartTruncate.enabled", label: "Smart truncation", kind: panelKindBool,
					get: func(v panelValues) any { return v.rtk.Compaction.SmartTruncateEnabled }, def: rtkDef.Compaction.SmartTruncateEnabled},
				{key: "outputCompaction.smartTruncate.maxLines", label: "Smart truncate max lines", kind: panelKindInt, min: 40, max: 4000, bounded: true,
					get: func(v panelValues) any { return v.rtk.Compaction.SmartTruncateMaxLines }, def: rtkDef.Compaction.SmartTruncateMaxLines},
				{key: "outputCompaction.truncate.enabled", label: "Plain truncation", kind: panelKindBool,
					get: func(v panelValues) any { return v.rtk.Compaction.TruncateEnabled }, def: rtkDef.Compaction.TruncateEnabled},
				{key: "outputCompaction.truncate.maxChars", label: "Truncate max chars", kind: panelKindInt, min: 1000, max: 200000, bounded: true,
					get: func(v panelValues) any { return v.rtk.Compaction.TruncateMaxChars }, def: rtkDef.Compaction.TruncateMaxChars},
			},
		},
		{
			key: "blackhole", label: "History compaction (blackhole)", note: restartNote,
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool, env: "KSH_BLACKHOLE_ENABLED",
					get: func(v panelValues) any { return v.blackhole.Enabled }, def: bhDef.Enabled},
				{key: "recallMaxChars", label: "Recall limit (chars)", kind: panelKindInt, min: 2000, max: 200000, bounded: true,
					env: "KSH_BLACKHOLE_RECALL_MAX_CHARS",
					get: func(v panelValues) any { return v.blackhole.RecallMaxChars }, def: bhDef.RecallMaxChars},
				{key: "indexEnabled", label: "FTS5 recall index", kind: panelKindBool, env: "KSH_BLACKHOLE_INDEX_ENABLED",
					get: func(v panelValues) any { return v.blackhole.IndexEnabled }, def: bhDef.IndexEnabled},
			},
		},
		{
			key: "lsp", label: "Language servers (LSP)", note: restartNote,
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool,
					get: func(v panelValues) any { return v.lsp.Enabled }, def: lspDef.Enabled},
				{key: "settle.windowMs", label: "Post-edit settle window (ms)", kind: panelKindInt, min: 10, max: 5000, bounded: true,
					get: func(v panelValues) any { return int(v.lsp.Settle.Window / 1e6) }, def: int(lspDef.Settle.Window / 1e6)},
				{key: "check.windowMs", label: "Check settle window (ms)", kind: panelKindInt, min: 10, max: 5000, bounded: true,
					get: func(v panelValues) any { return int(v.lsp.CheckSettle.Window / 1e6) }, def: int(lspDef.CheckSettle.Window / 1e6)},
				{key: "timeouts.initializeMs", label: "Initialize timeout (seconds)", kind: panelKindSeconds, min: 1, max: 300, bounded: true,
					get: func(v panelValues) any { return int(v.lsp.Timeouts.Initialize / 1e9) }, def: int(lspDef.Timeouts.Initialize / 1e9)},
				{key: "maxPerFile", label: "Max diagnostics per file", kind: panelKindInt, min: 1, max: 1000, bounded: true,
					get: func(v panelValues) any { return v.lsp.MaxPerFile }, def: lspDef.MaxPerFile},
			},
		},
		{
			key: "web", label: "Web fetch and search", note: restartNote + " Backend URL and API keys are edited in config.json directly.",
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool,
					get: func(v panelValues) any { return v.web.Enabled }, def: webDef.Enabled},
				{key: "maxResults", label: "Max search results", kind: panelKindInt, min: 1, max: 20, bounded: true,
					get: func(v panelValues) any { return v.web.MaxResults }, def: webDef.MaxResults},
				{key: "timeoutMs", label: "HTTP timeout (seconds)", kind: panelKindSeconds, min: 1, max: 120, bounded: true,
					get: func(v panelValues) any { return int(v.web.Timeout / 1e9) }, def: int(webDef.Timeout / 1e9)},
				{key: "maxFetchLines", label: "Max fetched lines", kind: panelKindInt, min: 100, max: 20000, bounded: true,
					get: func(v panelValues) any { return v.web.MaxFetchLines }, def: webDef.MaxFetchLines},
				{key: "maxFetchBytes", label: "Max fetched bytes", kind: panelKindInt, min: 1000, max: 1000000, bounded: true,
					get: func(v panelValues) any { return v.web.MaxFetchBytes }, def: webDef.MaxFetchBytes},
			},
		},
		{
			key: "mcp", label: "MCP servers", note: restartNote + " Server commands are edited in config.json directly.",
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool, env: "KSH_MCP_ENABLED",
					get: func(v panelValues) any { return v.mcp.Enabled }, def: mcpDef.Enabled},
				{key: "timeouts.initializeMs", label: "Initialize timeout (seconds)", kind: panelKindSeconds, min: 1, max: 300, bounded: true,
					get: func(v panelValues) any { return int(v.mcp.Timeouts.Initialize / 1e9) }, def: int(mcpDef.Timeouts.Initialize / 1e9)},
				{key: "timeouts.callMs", label: "Call timeout (seconds)", kind: panelKindSeconds, min: 1, max: 600, bounded: true,
					get: func(v panelValues) any { return int(v.mcp.Timeouts.Call / 1e9) }, def: int(mcpDef.Timeouts.Call / 1e9)},
				{key: "timeouts.gateMs", label: "Gate probe timeout (seconds)", kind: panelKindSeconds, min: 1, max: 60, bounded: true,
					get: func(v panelValues) any { return int(v.mcp.Timeouts.Gate / 1e9) }, def: int(mcpDef.Timeouts.Gate / 1e9)},
				{key: "maxResultBytes", label: "Max result bytes", kind: panelKindInt, min: 1000, max: 10000000, bounded: true,
					get: func(v panelValues) any { return v.mcp.MaxResultBytes }, def: mcpDef.MaxResultBytes},
			},
		},
		{
			key: "memory", label: "Project memory", note: restartNote + " Paths and embeddings endpoints are edited in config.json directly.",
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool,
					get: func(v panelValues) any { return v.memory.Enabled }, def: memDef.Enabled},
				{key: "recall.mode", label: "Recall mode", kind: panelKindSelect,
					options: []panelOption{{Value: string(memory.ModeStaticFull), Label: "static_full"}, {Value: string(memory.ModeDelta), Label: "delta"}},
					get:     func(v panelValues) any { return string(v.memory.Recall.Mode) }, def: string(memDef.Recall.Mode)},
				{key: "recall.budgetTokens", label: "Delta budget (tokens)", kind: panelKindInt, min: 100, max: 20000, bounded: true,
					get: func(v panelValues) any { return v.memory.Recall.BudgetTokens }, def: memDef.Recall.BudgetTokens},
				{key: "recall.staticFullMaxTokens", label: "Static snapshot limit (tokens)", kind: panelKindInt, min: 100, max: 30000, bounded: true,
					get: func(v panelValues) any { return v.memory.Recall.StaticFullMaxTokens }, def: memDef.Recall.StaticFullMaxTokens},
				{key: "recall.maxHits", label: "Max recall hits", kind: panelKindInt, min: 1, max: 50, bounded: true,
					get: func(v panelValues) any { return v.memory.Recall.MaxHits }, def: memDef.Recall.MaxHits},
				{key: "gate.claimMaxChars", label: "Max claim length (chars)", kind: panelKindInt, min: 50, max: 4000, bounded: true,
					get: func(v panelValues) any { return v.memory.Gate.ClaimMaxChars }, def: memDef.Gate.ClaimMaxChars},
				{key: "gate.requireExistingSourcePath", label: "Require existing source path", kind: panelKindBool,
					get: func(v panelValues) any { return v.memory.Gate.RequireExistingSourcePath }, def: memDef.Gate.RequireExistingSourcePath},
				{key: "write.mode", label: "Write mode", kind: panelKindSelect,
					options: []panelOption{{Value: string(memory.WriteInbox), Label: "inbox"}, {Value: string(memory.WriteDirect), Label: "direct"}},
					get:     func(v panelValues) any { return string(v.memory.Write.Mode) }, def: string(memDef.Write.Mode)},
				{key: "write.maxProposalsPerSession", label: "Max proposals per session", kind: panelKindInt, min: 0, max: 200, bounded: true,
					get: func(v panelValues) any { return v.memory.Write.MaxProposalsPerSession }, def: memDef.Write.MaxProposalsPerSession},
				{key: "embeddings.enabled", label: "Hybrid search (embeddings)", kind: panelKindBool,
					get: func(v panelValues) any { return v.memory.Embeddings.Enabled }, def: memDef.Embeddings.Enabled},
				{key: "embeddings.timeoutMs", label: "Embeddings timeout (seconds)", kind: panelKindSeconds, min: 0, max: 30, bounded: true,
					get: func(v panelValues) any { return int(v.memory.Embeddings.Timeout / 1e9) }, def: int(memDef.Embeddings.Timeout / 1e9)},
				{key: "embeddings.batch", label: "Embeddings batch", kind: panelKindInt, min: 1, max: 64, bounded: true,
					get: func(v panelValues) any { return v.memory.Embeddings.Batch }, def: memDef.Embeddings.Batch},
				{key: "consolidate.model", label: "Consolidation model", kind: panelKindSelect, dynamic: panelDynamicModels, emptyLabel: "default model",
					note: "Empty uses the catalog default model.",
					get:  func(v panelValues) any { return v.memory.Consolidate.Model }, def: memDef.Consolidate.Model},
				{key: "metrics.enabled", label: "Metrics export", kind: panelKindBool,
					get: func(v panelValues) any { return v.memory.Metrics.Enabled }, def: memDef.Metrics.Enabled},
			},
		},
		{
			key: "skills", label: "Skills", note: restartNote + " Extra skill roots are edited in config.json directly.",
			fields: []panelFieldSpec{
				{key: "enabled", label: "Enabled", kind: panelKindBool, env: "KSH_SKILLS_ENABLED",
					get: func(v panelValues) any { return v.skills.Enabled }, def: skillsDef.Enabled},
			},
		},
	}
}
