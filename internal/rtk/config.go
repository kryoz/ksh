// Package rtk optimizes what reaches the model: shell commands are rewritten
// to their rtk equivalents, and tool output is compacted on the way into the
// conversation. It is a Go port of the pi-rtk-optimizer extension, wired into
// the harness as a built-in feature instead of an extension.
package rtk

import "strings"

// Modes of command rewriting.
const (
	// ModeRewrite replaces the command with its rtk equivalent.
	ModeRewrite = "rewrite"
	// ModeSuggest keeps the command and only reports what rtk would run.
	ModeSuggest = "suggest"
)

// Source filtering levels for read output.
const (
	FilterNone       = "none"
	FilterMinimal    = "minimal"
	FilterAggressive = "aggressive"
)

// Bounds of the tunables. A configured value outside its range is clamped,
// not rejected: a typo in config.json must not disable the harness.
const (
	minTruncateMaxChars = 1000
	maxTruncateMaxChars = 200000
	minSmartMaxLines    = 40
	maxSmartMaxLines    = 4000
)

// Config is the runtime configuration of the optimizer.
type Config struct {
	// Enabled is the master switch for rewriting and compaction.
	Enabled bool
	// Mode is ModeRewrite or ModeSuggest.
	Mode string
	// GuardWhenMissing runs commands unchanged while the rtk binary is gone.
	GuardWhenMissing bool
	// ShowRewriteNotices reports every rewrite to the model.
	ShowRewriteNotices bool
	// Binary is the rtk executable. Empty means "rtk" on PATH.
	Binary string
	// Compaction configures the output pipeline.
	Compaction Compaction
}

// Compaction is the output pipeline configuration.
type Compaction struct {
	Enabled               bool
	StripAnsi             bool
	ReadCompaction        bool
	SourceFilteringOn     bool
	SourceFiltering       string
	AggregateTestOutput   bool
	FilterBuildOutput     bool
	CompactGitOutput      bool
	AggregateLinterOutput bool
	GroupSearchOutput     bool
	TrackSavings          bool
	SmartTruncateEnabled  bool
	SmartTruncateMaxLines int
	TruncateEnabled       bool
	TruncateMaxChars      int
}

// DefaultConfig returns the built-in configuration: rewriting on, lossy read
// compaction off. Code reads must stay exact unless the user asks otherwise.
func DefaultConfig() Config {
	return Config{
		Enabled:            true,
		Mode:               ModeRewrite,
		GuardWhenMissing:   true,
		ShowRewriteNotices: true,
		Compaction: Compaction{
			Enabled:               true,
			StripAnsi:             true,
			ReadCompaction:        false,
			SourceFilteringOn:     false,
			SourceFiltering:       FilterNone,
			AggregateTestOutput:   true,
			FilterBuildOutput:     true,
			CompactGitOutput:      true,
			AggregateLinterOutput: true,
			GroupSearchOutput:     true,
			TrackSavings:          true,
			SmartTruncateEnabled:  false,
			SmartTruncateMaxLines: 220,
			TruncateEnabled:       true,
			TruncateMaxChars:      12000,
		},
	}
}

// Normalized returns a copy with the mode and the filter level validated
// against their allow-lists and the numbers clamped to their ranges.
func (c Config) Normalized() Config {
	out := c
	if out.Mode != ModeRewrite && out.Mode != ModeSuggest {
		out.Mode = ModeRewrite
	}
	switch out.Compaction.SourceFiltering {
	case FilterNone, FilterMinimal, FilterAggressive:
	default:
		out.Compaction.SourceFiltering = FilterNone
	}
	out.Binary = strings.TrimSpace(out.Binary)
	if out.Binary == "" {
		out.Binary = "rtk"
	}
	out.Compaction.SmartTruncateMaxLines = clamp(out.Compaction.SmartTruncateMaxLines, minSmartMaxLines, maxSmartMaxLines)
	out.Compaction.TruncateMaxChars = clamp(out.Compaction.TruncateMaxChars, minTruncateMaxChars, maxTruncateMaxChars)

	return out
}

// lossyReadCompaction reports when read output can be rewritten in ways the
// model cannot undo: that is the state the prompt note warns about.
func (c Config) lossyReadCompaction() bool {
	comp := c.Compaction

	return c.Enabled && comp.Enabled && comp.ReadCompaction &&
		comp.SourceFilteringOn && comp.SourceFiltering != FilterNone &&
		(comp.SmartTruncateEnabled || comp.TruncateEnabled)
}

func clamp(value, low, high int) int {
	if value < low {
		return low
	}
	if value > high {
		return high
	}

	return value
}
