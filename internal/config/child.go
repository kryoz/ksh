package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/child"
)

const (
	// legacyBudgetTimeoutMs is the ceiling per call of the retired
	// budgetRequests key, so a config that still sets it stays bounded.
	legacyBudgetTimeoutMs = 60000
	maxLegacyBudgetCalls  = 60
)

// ChildFile is the on-disk shape of a child-run section of config.json
// (research, todoist). Booleans are pointers so an explicit false survives
// the merge over a default.
type ChildFile struct {
	Enabled         *bool  `json:"enabled"`
	Mode            string `json:"mode"`
	Model           string `json:"model"`
	ReasoningEffort string `json:"reasoningEffort"`
	ReportMaxChars  int    `json:"reportMaxChars"`
	PrefixSupportMs int    `json:"prefixSupportMs"`
	TimeoutMs       *int   `json:"timeoutMs"`
	BudgetRequests  *int   `json:"budgetRequests"`
}

// childSections is the shape of one config file, narrowed to the child-run
// sections: a file can carry both roles at once.
type childSections struct {
	Research ChildFile `json:"research"`
	Todoist  ChildFile `json:"todoist"`
}

// loadChildSections reads the child-run sections of one config file. A
// missing file contributes nothing.
func loadChildSections(path string) (childSections, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return childSections{}, nil
	}
	if err != nil {
		return childSections{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var sections childSections
	if err := json.Unmarshal(data, &sections); err != nil {
		return childSections{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return sections, nil
}

// loadChildFiles merges the named section of the config files in order over
// the built-in defaults, without applying environment overrides.
func loadChildFiles(section string, defaults child.Config, paths ...string) (child.Config, error) {
	merged := defaults

	for _, path := range paths {
		sections, err := loadChildSections(path)
		if err != nil {
			return merged, err
		}
		file := sections.Research
		if section == "todoist" {
			file = sections.Todoist
		}
		merged = mergeChildConfig(section, merged, file)
	}

	return merged.Normalized(), nil
}

// loadChildConfig merges the named section of the config files in order over
// the built-in defaults, then applies the environment overrides.
func loadChildConfig(section string, defaults child.Config, enabledEnv, modeEnv string, paths ...string) (child.Config, error) {
	merged, err := loadChildFiles(section, defaults, paths...)
	if err != nil {
		return merged, err
	}
	if value := strings.TrimSpace(os.Getenv(enabledEnv)); value != "" {
		merged.Enabled = Truthy(value)
	}
	if modeEnv != "" {
		if mode := strings.TrimSpace(os.Getenv(modeEnv)); mode != "" {
			merged.Mode = mode
		}
	}

	return merged.Normalized(), nil
}

func mergeChildConfig(section string, into child.Config, file ChildFile) child.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Mode != "" {
		into.Mode = file.Mode
	}
	if model := strings.TrimSpace(file.Model); model != "" {
		into.Model = model
	}
	if file.ReasoningEffort != "" {
		into.ReasoningEffort = file.ReasoningEffort
	}
	if file.ReportMaxChars > 0 {
		into.ReportMaxChars = file.ReportMaxChars
	}
	if file.PrefixSupportMs > 0 {
		into.PrefixSupportMs = file.PrefixSupportMs
	}
	if file.TimeoutMs != nil {
		if *file.TimeoutMs < 0 {
			into.Warning = appendWarning(into.Warning, fmt.Sprintf("%s.timeoutMs is negative (%d); keeping the previous deadline", section, *file.TimeoutMs))
		} else {
			into.TimeoutMs = *file.TimeoutMs
		}
	}
	if file.BudgetRequests != nil {
		into.Warning = appendWarning(into.Warning, fmt.Sprintf("%s.budgetRequests is deprecated; set %s.timeoutMs instead", section, section))
		// ponytail: one minute per retired call until configs migrate; replaces
		// the old request cap with a wall-clock ceiling of the same order.
		if file.TimeoutMs == nil && *file.BudgetRequests > 0 && *file.BudgetRequests <= maxLegacyBudgetCalls {
			if cap := *file.BudgetRequests * legacyBudgetTimeoutMs; cap < into.TimeoutMs {
				into.TimeoutMs = cap
			}
		}
	}

	return into
}

func appendWarning(current, text string) string {
	if strings.Contains(current, text) {
		return current
	}
	if current == "" {
		return text
	}

	return current + "; " + text
}
