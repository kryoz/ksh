package config

import (
	"github.com/kryoz/ksh/internal/child"
)

// Environment overrides of the research section. An operator switches the
// feature on for one run without editing configuration.
const (
	EnvResearchEnabled = "KSH_RESEARCH_ENABLED"
	EnvResearchMode    = "KSH_RESEARCH_MODE"
)

// LoadResearchFiles merges the research sections of the config files over the
// built-in defaults, without applying environment overrides.
func LoadResearchFiles(paths ...string) (child.Config, error) {
	return loadChildFiles("research", child.DefaultConfig(), paths...)
}

// LoadResearch merges the research sections of the config files in order over
// the built-in defaults, then applies the environment overrides.
func LoadResearch(paths ...string) (child.Config, error) {
	return loadChildConfig("research", child.DefaultConfig(), EnvResearchEnabled, EnvResearchMode, paths...)
}
