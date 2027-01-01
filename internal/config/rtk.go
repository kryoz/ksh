package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/rtk"
)

// Environment overrides of the rtk section. An operator switches the feature
// off for one run without editing configuration.
const (
	EnvRTKEnabled = "KSH_RTK_ENABLED"
	EnvRTKMode    = "KSH_RTK_MODE"
	EnvRTKBinary  = "KSH_RTK_BINARY"
)

// RTKFile is the on-disk shape of the rtk section of config.json. Booleans are
// pointers so an explicit false survives the merge over a default true.
type RTKFile struct {
	Enabled            *bool          `json:"enabled"`
	Mode               string         `json:"mode"`
	GuardWhenMissing   *bool          `json:"guardWhenMissing"`
	ShowRewriteNotices *bool          `json:"showRewriteNotices"`
	Binary             string         `json:"binary"`
	OutputCompaction   *RTKOutputFile `json:"outputCompaction"`
}

// RTKOutputFile is the output compaction subsection.
type RTKOutputFile struct {
	Enabled               *bool             `json:"enabled"`
	StripAnsi             *bool             `json:"stripAnsi"`
	ReadCompaction        *RTKSwitch        `json:"readCompaction"`
	SourceCodeFilteringOn *bool             `json:"sourceCodeFilteringEnabled"`
	SourceCodeFiltering   string            `json:"sourceCodeFiltering"`
	AggregateTestOutput   *bool             `json:"aggregateTestOutput"`
	FilterBuildOutput     *bool             `json:"filterBuildOutput"`
	CompactGitOutput      *bool             `json:"compactGitOutput"`
	AggregateLinterOutput *bool             `json:"aggregateLinterOutput"`
	GroupSearchOutput     *bool             `json:"groupSearchOutput"`
	TrackSavings          *bool             `json:"trackSavings"`
	SmartTruncate         *RTKSmartTruncate `json:"smartTruncate"`
	Truncate              *RTKTruncate      `json:"truncate"`
}

// RTKSwitch is a subsection that only carries a switch.
type RTKSwitch struct {
	Enabled *bool `json:"enabled"`
}

// RTKSmartTruncate is the line-based truncation subsection.
type RTKSmartTruncate struct {
	Enabled  *bool `json:"enabled"`
	MaxLines int   `json:"maxLines"`
}

// RTKTruncate is the character budget subsection.
type RTKTruncate struct {
	Enabled  *bool `json:"enabled"`
	MaxChars int   `json:"maxChars"`
}

// RTKSection is the shape of a config file, narrowed to the rtk section.
type RTKSection struct {
	RTK RTKFile `json:"rtk"`
}

// LoadRTKSection reads the section of one config file.
func LoadRTKSection(path string) (RTKFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return RTKFile{}, nil
	}
	if err != nil {
		return RTKFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section RTKSection
	if err := json.Unmarshal(data, &section); err != nil {
		return RTKFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.RTK, nil
}

// LoadRTK merges the rtk sections of the config files in order over the
// built-in defaults, then applies the environment overrides.
func LoadRTK(paths ...string) (rtk.Config, error) {
	merged := rtk.DefaultConfig()

	for _, path := range paths {
		file, err := LoadRTKSection(path)
		if err != nil {
			return merged, err
		}
		merged = mergeRTK(merged, file)
	}

	return applyRTKEnv(merged).Normalized(), nil
}

func mergeRTK(into rtk.Config, file RTKFile) rtk.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Mode != "" {
		into.Mode = file.Mode
	}
	if file.GuardWhenMissing != nil {
		into.GuardWhenMissing = *file.GuardWhenMissing
	}
	if file.ShowRewriteNotices != nil {
		into.ShowRewriteNotices = *file.ShowRewriteNotices
	}
	if file.Binary != "" {
		into.Binary = expandConfigValue(file.Binary)
	}
	if file.OutputCompaction != nil {
		into.Compaction = mergeRTKOutput(into.Compaction, *file.OutputCompaction)
	}

	return into
}

func mergeRTKOutput(into rtk.Compaction, file RTKOutputFile) rtk.Compaction {
	for _, pair := range []struct {
		from *bool
		to   *bool
	}{
		{file.Enabled, &into.Enabled},
		{file.StripAnsi, &into.StripAnsi},
		{file.SourceCodeFilteringOn, &into.SourceFilteringOn},
		{file.AggregateTestOutput, &into.AggregateTestOutput},
		{file.FilterBuildOutput, &into.FilterBuildOutput},
		{file.CompactGitOutput, &into.CompactGitOutput},
		{file.AggregateLinterOutput, &into.AggregateLinterOutput},
		{file.GroupSearchOutput, &into.GroupSearchOutput},
		{file.TrackSavings, &into.TrackSavings},
	} {
		if pair.from != nil {
			*pair.to = *pair.from
		}
	}
	if file.SourceCodeFiltering != "" {
		into.SourceFiltering = file.SourceCodeFiltering
	}
	if file.ReadCompaction != nil && file.ReadCompaction.Enabled != nil {
		into.ReadCompaction = *file.ReadCompaction.Enabled
	}
	if file.SmartTruncate != nil {
		if file.SmartTruncate.Enabled != nil {
			into.SmartTruncateEnabled = *file.SmartTruncate.Enabled
		}
		if file.SmartTruncate.MaxLines > 0 {
			into.SmartTruncateMaxLines = file.SmartTruncate.MaxLines
		}
	}
	if file.Truncate != nil {
		if file.Truncate.Enabled != nil {
			into.TruncateEnabled = *file.Truncate.Enabled
		}
		if file.Truncate.MaxChars > 0 {
			into.TruncateMaxChars = file.Truncate.MaxChars
		}
	}

	return into
}

// applyRTKEnv overlays the documented environment overrides.
func applyRTKEnv(into rtk.Config) rtk.Config {
	if value := strings.TrimSpace(os.Getenv(EnvRTKEnabled)); value != "" {
		into.Enabled = Truthy(value)
	}
	if mode := strings.TrimSpace(os.Getenv(EnvRTKMode)); mode != "" {
		into.Mode = mode
	}
	if binary := strings.TrimSpace(os.Getenv(EnvRTKBinary)); binary != "" {
		into.Binary = binary
	}

	return into
}

// Truthy reports whether a string environment value enables a switch: only
// "0", "false", "no" and "off" mean off, so the config loaders share one rule.
func Truthy(value string) bool {
	switch strings.ToLower(value) {
	case "0", "false", "no", "off":
		return false
	default:
		return true
	}
}
