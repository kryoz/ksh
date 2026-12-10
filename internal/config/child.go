package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/child"
)

// ChildFile is the on-disk shape of a child-run section of config.json
// (research, todoist). Booleans are pointers so an explicit false survives
// the merge over a default.
type ChildFile struct {
	Enabled         *bool  `json:"enabled"`
	Mode            string `json:"mode"`
	BudgetRequests  int    `json:"budgetRequests"`
	ReportMaxChars  int    `json:"reportMaxChars"`
	PrefixSupportMs int    `json:"prefixSupportMs"`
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

// loadChildConfig merges the named section of the config files in order over
// the built-in defaults, then applies the environment overrides.
func loadChildConfig(section string, defaults child.Config, enabledEnv, modeEnv string, paths ...string) (child.Config, error) {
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
		merged = mergeChildConfig(merged, file)
	}

	if value := strings.TrimSpace(os.Getenv(enabledEnv)); value != "" {
		merged.Enabled = truthy(value)
	}
	if modeEnv != "" {
		if mode := strings.TrimSpace(os.Getenv(modeEnv)); mode != "" {
			merged.Mode = mode
		}
	}

	return merged.Normalized(), nil
}

func mergeChildConfig(into child.Config, file ChildFile) child.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Mode != "" {
		into.Mode = file.Mode
	}
	if file.BudgetRequests > 0 {
		into.BudgetRequests = file.BudgetRequests
	}
	if file.ReportMaxChars > 0 {
		into.ReportMaxChars = file.ReportMaxChars
	}
	if file.PrefixSupportMs > 0 {
		into.PrefixSupportMs = file.PrefixSupportMs
	}

	return into
}
