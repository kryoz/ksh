package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/blackhole"
)

// Environment overrides of the blackhole section. An operator switches the
// feature off for one run without editing configuration.
const (
	EnvBlackholeEnabled      = "KSH_BLACKHOLE_ENABLED"
	EnvBlackholeRecallChar   = "KSH_BLACKHOLE_RECALL_MAX_CHARS"
	EnvBlackholeIndexEnabled = "KSH_BLACKHOLE_INDEX_ENABLED"
)

// BlackholeFile is the on-disk shape of the blackhole section of config.json.
// The boolean is a pointer so an explicit false survives the merge over a
// default true.
type BlackholeFile struct {
	Enabled        *bool `json:"enabled"`
	RecallMaxChars int   `json:"recallMaxChars"`
	IndexEnabled   *bool `json:"indexEnabled"`
}

// BlackholeSection is the shape of a config file, narrowed to the blackhole
// section.
type BlackholeSection struct {
	Blackhole BlackholeFile `json:"blackhole"`
}

// LoadBlackholeSection reads the section of one config file.
func LoadBlackholeSection(path string) (BlackholeFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return BlackholeFile{}, nil
	}
	if err != nil {
		return BlackholeFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section BlackholeSection
	if err := json.Unmarshal(data, &section); err != nil {
		return BlackholeFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Blackhole, nil
}

// LoadBlackhole merges the blackhole sections of the config files in order over
// the built-in defaults, then applies the environment overrides.
func LoadBlackhole(paths ...string) (blackhole.Config, error) {
	merged := blackhole.DefaultConfig()

	for _, path := range paths {
		file, err := LoadBlackholeSection(path)
		if err != nil {
			return merged, err
		}
		if file.Enabled != nil {
			merged.Enabled = *file.Enabled
		}
		if file.RecallMaxChars > 0 {
			merged.RecallMaxChars = file.RecallMaxChars
		}
		if file.IndexEnabled != nil {
			merged.IndexEnabled = *file.IndexEnabled
		}
	}

	if value := strings.TrimSpace(os.Getenv(EnvBlackholeEnabled)); value != "" {
		merged.Enabled = Truthy(value)
	}
	if value := strings.TrimSpace(os.Getenv(EnvBlackholeRecallChar)); value != "" {
		if chars, convErr := strconv.Atoi(value); convErr == nil && chars > 0 {
			merged.RecallMaxChars = chars
		}
	}
	if value := strings.TrimSpace(os.Getenv(EnvBlackholeIndexEnabled)); value != "" {
		merged.IndexEnabled = Truthy(value)
	}

	return merged.Normalized(), nil
}
