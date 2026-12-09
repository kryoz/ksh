// Package research runs the research mode: a child agent on the parent's
// prompt prefix, on an empty history, with a read-only tool set and a bounded
// report. The child shares the parent's system prompt byte for byte, so the
// provider reads the shared prefix once.
package research

// Modes of a research run.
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
	minBudgetRequests = 1
	maxBudgetRequests = 64
	minReportChars    = 500
	maxReportChars    = 100000
)

// Config is the runtime configuration of the research mode.
type Config struct {
	// Enabled is the master switch: off, the research tool is not registered.
	Enabled bool
	// Mode is ModeFresh or ModeClone.
	Mode string
	// BudgetRequests bounds the model calls of one run.
	BudgetRequests int
	// ReportMaxChars bounds the report the parent session keeps.
	ReportMaxChars int
	// PrefixSupportMs bounds the capability check of the shared-prefix pin.
	PrefixSupportMs int
}

// DefaultConfig returns the built-in configuration: the feature is off, so a
// plain run never spawns a child agent.
func DefaultConfig() Config {
	return Config{
		Enabled:         false,
		Mode:            ModeFresh,
		BudgetRequests:  12,
		ReportMaxChars:  12000,
		PrefixSupportMs: 1500,
	}
}

// Normalized returns a copy with the mode checked against its allow-list and
// the numbers clamped to their ranges.
func (c Config) Normalized() Config {
	out := c
	if out.Mode != ModeFresh && out.Mode != ModeClone {
		out.Mode = ModeFresh
	}
	out.BudgetRequests = clamp(out.BudgetRequests, minBudgetRequests, maxBudgetRequests)
	out.ReportMaxChars = clamp(out.ReportMaxChars, minReportChars, maxReportChars)
	if out.PrefixSupportMs <= 0 {
		out.PrefixSupportMs = DefaultConfig().PrefixSupportMs
	}

	return out
}

// Note returns the prompt guidance for the mode, empty when it is off. It rides
// in the tooling layer: a tool that joins the schema has to be explained to the
// model, and the schema is the first layer of the cached prefix, so the guidance
// moves with the switch and never inside a running session.
func (c Config) Note() string {
	if !c.Enabled {
		return ""
	}

	return "research: the research tool runs one child agent on this session's prompt prefix, " +
		"on an empty history, with read-only tools. Use it for a question that needs many reads " +
		"and no edits: the child returns one report, and its transcript stays out of this session. " +
		"Depth is one: the child has no research tool."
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
