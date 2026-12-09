package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/research"
)

// Environment overrides of the research section. An operator switches the
// feature on for one run without editing configuration.
const (
	EnvResearchEnabled = "KSH_RESEARCH_ENABLED"
	EnvResearchMode    = "KSH_RESEARCH_MODE"
)

// ResearchFile is the on-disk shape of the research section of config.json.
// Booleans are pointers so an explicit false survives the merge over a default.
type ResearchFile struct {
	Enabled         *bool  `json:"enabled"`
	Mode            string `json:"mode"`
	BudgetRequests  int    `json:"budgetRequests"`
	ReportMaxChars  int    `json:"reportMaxChars"`
	PrefixSupportMs int    `json:"prefixSupportMs"`
}

// ResearchSection is the shape of a config file, narrowed to the research section.
type ResearchSection struct {
	Research ResearchFile `json:"research"`
}

// LoadResearchSection reads the section of one config file.
func LoadResearchSection(path string) (ResearchFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return ResearchFile{}, nil
	}
	if err != nil {
		return ResearchFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section ResearchSection
	if err := json.Unmarshal(data, &section); err != nil {
		return ResearchFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Research, nil
}

// LoadResearch merges the research sections of the config files in order over
// the built-in defaults, then applies the environment overrides.
func LoadResearch(paths ...string) (research.Config, error) {
	merged := research.DefaultConfig()

	for _, path := range paths {
		file, err := LoadResearchSection(path)
		if err != nil {
			return merged, err
		}

		merged = mergeResearch(merged, file)
	}

	return applyResearchEnv(merged).Normalized(), nil
}

func mergeResearch(into research.Config, file ResearchFile) research.Config {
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

// applyResearchEnv overlays the documented environment overrides.
func applyResearchEnv(into research.Config) research.Config {
	if value := strings.TrimSpace(os.Getenv(EnvResearchEnabled)); value != "" {
		into.Enabled = truthy(value)
	}
	if mode := strings.TrimSpace(os.Getenv(EnvResearchMode)); mode != "" {
		into.Mode = mode
	}

	return into
}
