package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/skills"
)

// EnvSkillsEnabled switches the skills feature off for one run without editing
// configuration.
const EnvSkillsEnabled = "KSH_SKILLS_ENABLED"

// SkillsFile is the on-disk shape of the skills section of config.json. The
// boolean is a pointer so an explicit false survives the merge over a default
// true.
type SkillsFile struct {
	Enabled *bool    `json:"enabled"`
	Dirs    []string `json:"dirs"`
}

// SkillsSection is the shape of a config file, narrowed to the skills section.
type SkillsSection struct {
	Skills SkillsFile `json:"skills"`
}

// LoadSkillsSection reads the section of one config file.
func LoadSkillsSection(path string) (SkillsFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return SkillsFile{}, nil
	}
	if err != nil {
		return SkillsFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section SkillsSection
	if err := json.Unmarshal(data, &section); err != nil {
		return SkillsFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Skills, nil
}

// LoadSkills merges the skills sections of the config files in order, over the
// built-in defaults, then applies the environment override. The roots of both
// files are kept: a project adds its own skills to the global ones.
func LoadSkills(paths ...string) (skills.Config, error) {
	merged := skills.DefaultConfig()

	for _, path := range paths {
		file, err := LoadSkillsSection(path)
		if err != nil {
			return merged, err
		}

		if file.Enabled != nil {
			merged.Enabled = *file.Enabled
		}
		merged.Dirs = append(merged.Dirs, file.Dirs...)
	}

	if value := strings.TrimSpace(os.Getenv(EnvSkillsEnabled)); value != "" {
		merged.Enabled = truthy(value)
	}

	return merged, nil
}
