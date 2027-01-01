package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/advisor"
)

// Environment overrides of the advisor section.
const (
	EnvAdvisorEnabled = "KSH_ADVISOR_ENABLED"
	EnvAdvisorModel   = "KSH_ADVISOR_MODEL"
)

// AdvisorFile is the on-disk shape of the advisor section of config.json.
// Booleans and numbers are pointers so an explicit value survives the merge
// over a default, including an explicit false and an explicit 0.
type AdvisorFile struct {
	Enabled           *bool  `json:"enabled"`
	Model             string `json:"model"`
	ReviewMode        string `json:"reviewMode"`
	ReviewInterval    *int   `json:"reviewInterval"`
	ContinueSeverity  string `json:"continueSeverity"`
	ImmuneTurns       *int   `json:"immuneTurns"`
	MaxNotesPerUpdate *int   `json:"maxNotesPerUpdate"`
	BudgetRequests    *int   `json:"budgetRequests"`
	ReasoningEffort   string `json:"reasoningEffort"`
}

// advisorSection is the shape of a config file, narrowed to the advisor
// section.
type advisorSection struct {
	Advisor AdvisorFile `json:"advisor"`
}

// LoadAdvisorFiles merges the advisor sections of the config files in order
// over the built-in defaults, without applying environment overrides.
func LoadAdvisorFiles(paths ...string) (advisor.Config, error) {
	merged := advisor.DefaultConfig()
	for _, path := range paths {
		file, err := loadAdvisorSection(path)
		if err != nil {
			return merged, err
		}
		merged = mergeAdvisorConfig(merged, file)
	}
	return merged.Normalized(), nil
}

// LoadAdvisor merges the advisor sections of the config files in order over
// the built-in defaults, then applies the environment overrides.
func LoadAdvisor(paths ...string) (advisor.Config, error) {
	merged, err := LoadAdvisorFiles(paths...)
	if err != nil {
		return merged, err
	}
	if value := strings.TrimSpace(os.Getenv(EnvAdvisorEnabled)); value != "" {
		merged.Enabled = Truthy(value)
	}
	if value := strings.TrimSpace(os.Getenv(EnvAdvisorModel)); value != "" {
		merged.Model = value
	}
	return merged.Normalized(), nil
}

func loadAdvisorSection(path string) (AdvisorFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return AdvisorFile{}, nil
	}
	if err != nil {
		return AdvisorFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}
	var section advisorSection
	if err := json.Unmarshal(data, &section); err != nil {
		return AdvisorFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}
	return section.Advisor, nil
}

func mergeAdvisorConfig(into advisor.Config, file AdvisorFile) advisor.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Model != "" {
		into.Model = file.Model
	}
	if file.ReviewMode != "" {
		into.ReviewMode = file.ReviewMode
	}
	if file.ReviewInterval != nil {
		into.ReviewInterval = *file.ReviewInterval
	}
	if file.ContinueSeverity != "" {
		into.ContinueSeverity = file.ContinueSeverity
	}
	if file.ImmuneTurns != nil {
		into.ImmuneTurns = *file.ImmuneTurns
	}
	if file.MaxNotesPerUpdate != nil {
		into.MaxNotesPerUpdate = *file.MaxNotesPerUpdate
	}
	if file.BudgetRequests != nil {
		into.BudgetRequests = *file.BudgetRequests
	}
	if file.ReasoningEffort != "" {
		into.ReasoningEffort = file.ReasoningEffort
	}
	return into
}

// WriteAdvisorEnabled stores advisor.enabled in one config file, keeping every
// other key. It is the write the tools-main button and /advisor on|off make:
// the choice is a project setting, so it lands in the project config and the
// global config stays the default every project inherits.
func WriteAdvisorEnabled(path string, enabled bool) error {
	return writeAdvisorKey(path, "enabled", enabled, false)
}

func WriteAdvisorModel(path, model string) error {
	return writeAdvisorKey(path, "model", model, false)
}

// WriteAdvisorReviewInterval stores advisor.reviewInterval in one config file.
func WriteAdvisorReviewInterval(path string, interval int) error {
	return writeAdvisorKey(path, "reviewInterval", interval, false)
}

// WriteAdvisorMaxNotesPerUpdate stores advisor.maxNotesPerUpdate in one config file.
func WriteAdvisorMaxNotesPerUpdate(path string, maxNotes int) error {
	return writeAdvisorKey(path, "maxNotesPerUpdate", maxNotes, false)
}

// WriteAdvisorImmuneTurns stores advisor.immuneTurns in one config file.
func WriteAdvisorImmuneTurns(path string, immuneTurns int) error {
	return writeAdvisorKey(path, "immuneTurns", immuneTurns, false)
}

// WriteAdvisorContinueSeverity stores advisor.continueSeverity in one config file.
func WriteAdvisorContinueSeverity(path, severity string) error {
	return writeAdvisorKey(path, "continueSeverity", severity, false)
}

// WriteAdvisorReviewMode stores advisor.reviewMode in one config file.
func WriteAdvisorReviewMode(path, reviewMode string) error {
	return writeAdvisorKey(path, "reviewMode", reviewMode, false)
}

// WriteAdvisorReasoningEffort stores advisor.reasoningEffort in one config
// file. An empty effort removes the key, so the catalog value of the model
// rules again, the way WriteReasoningEffort removes the top-level key.
func WriteAdvisorReasoningEffort(path, effort string) error {
	return writeAdvisorKey(path, "reasoningEffort", effort, effort == "")
}

// WriteAdvisorBudgetRequests stores advisor.budgetRequests in one config file.
func WriteAdvisorBudgetRequests(path string, budget int) error {
	return writeAdvisorKey(path, "budgetRequests", budget, false)
}

// writeAdvisorKey writes one key of the advisor section, keeping every other
// key of the file.
func writeAdvisorKey(path, key string, value any, remove bool) error {
	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("parsing config %s: %w", path, err)
		}
		fields = doc
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading config %s: %w", path, err)
	}
	var section map[string]json.RawMessage
	if raw, ok := fields["advisor"]; ok {
		if err := json.Unmarshal(raw, &section); err != nil {
			return fmt.Errorf("parsing advisor section of %s: %w", path, err)
		}
	}
	if section == nil {
		section = map[string]json.RawMessage{}
	}
	if remove {
		delete(section, key)
	} else {
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encoding advisor.%s: %w", key, err)
		}
		section[key] = encoded
	}
	raw, err := json.Marshal(section)
	if err != nil {
		return fmt.Errorf("encoding advisor section: %w", err)
	}
	fields["advisor"] = raw
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return fmt.Errorf("creating the config directory of %s: %w", path, err)
	}
	return writeConfigAtomic(path, out)
}

func dirOf(path string) string {
	return filepath.Dir(path)
}
