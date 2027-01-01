// Package child runs a child agent on the parent's prompt prefix, on an empty
// history, with a bounded report. The child shares the parent's system prompt
// byte for byte, so the provider reads the shared prefix once. A role decides
// what the run may do: research investigates read-only, todoist executes one
// task of the parent's todo list.
package child

import (
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// Modes of a child run.
const (
	// ModeFresh starts the child on an empty history: the goal and the project
	// instructions are already in the shared prefix.
	ModeFresh = "fresh"
	// ModeClone would hand the child the parent's history. It is declared, not
	// implemented: no request needs the parent's reasoning yet.
	ModeClone = "clone"
)

// Bounds of the tunables. A configured value outside its range is clamped, not
// rejected: a typo in config.json must not disable the harness.
const (
	minReportChars = 500
	maxReportChars = 100000
	maxTimeoutMs   = 3600000
)

// Config is the runtime configuration of one child-run role.
type Config struct {
	// Enabled is the master switch: off, the role is not reachable.
	Enabled bool
	// Mode is ModeFresh or ModeClone.
	Mode string
	// Model is the catalog id of the role's model. Empty uses the parent's model.
	Model string
	// ReasoningEffort overrides the effort of the catalog entry or of the
	// parent's model for this role alone.
	ReasoningEffort string
	// ReportMaxChars bounds the report the parent session keeps.
	ReportMaxChars int
	// PrefixSupportMs bounds the capability check of the shared-prefix pin.
	PrefixSupportMs int
	// TimeoutMs bounds the wall time of one run; 0 leaves the run bounded only
	// by the parent's cancellation.
	TimeoutMs int
	// Warning carries a config-loader notice about a repaired or retired key.
	Warning string
}

// DefaultConfig returns the built-in configuration of the research role: the
// feature is off, so a plain run never spawns a child agent.
func DefaultConfig() Config {
	return defaults(600000)
}

// DefaultTodoistConfig returns the built-in configuration of the todoist role:
// the role ships on, so a session that keeps a todo list can delegate a task
// without editing configuration. The deadline is longer than research because a
// task edits and runs checks instead of only reading. The switches back off are
// the todoist section of config.json and KSH_TODOIST_ENABLED=0.
func DefaultTodoistConfig() Config {
	out := defaults(1200000)
	out.Enabled = true

	return out
}

func defaults(timeoutMs int) Config {
	return Config{
		Enabled:         false,
		Mode:            ModeFresh,
		ReportMaxChars:  12000,
		PrefixSupportMs: 1500,
		TimeoutMs:       timeoutMs,
	}
}

// Normalized returns a copy with the mode and effort checked against their
// allow-lists and the numbers clamped to their ranges.
func (c Config) Normalized() Config {
	out := c
	if out.Mode != ModeFresh && out.Mode != ModeClone {
		out.Mode = ModeFresh
	}
	out.ReportMaxChars = clamp(out.ReportMaxChars, minReportChars, maxReportChars)
	if out.PrefixSupportMs <= 0 {
		out.PrefixSupportMs = DefaultConfig().PrefixSupportMs
	}
	if out.TimeoutMs < 0 {
		out.TimeoutMs = DefaultConfig().TimeoutMs
	}
	out.TimeoutMs = clamp(out.TimeoutMs, 0, maxTimeoutMs)
	out.Model = strings.TrimSpace(out.Model)
	out.ReasoningEffort = strings.TrimSpace(out.ReasoningEffort)
	if out.ReasoningEffort != "" && !provider.ValidEffort(out.ReasoningEffort) {
		out.ReasoningEffort = ""
	}

	return out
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
