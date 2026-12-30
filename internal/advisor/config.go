// Package advisor runs a second, read-only agent beside the main one: it
// reviews the transcript delta after each turn and reports notes through the
// advise tool. The main agent never waits for it: the watcher runs on its own
// goroutine and delivers notes through Steer, FollowUp or the request tail.
package advisor

import "github.com/kryoz/ksh/internal/provider"

// Review modes.
const (
	// ReviewModeTurn reviews every completed turn.
	ReviewModeTurn = "turn"
	// ReviewModeAgentEnd reviews only when a turn ends without continuation,
	// accumulating the intermediate turns into one delta.
	ReviewModeAgentEnd = "agent-end"
)

// Severities of an advise note, in increasing rank.
const (
	SeverityNit     = "nit"
	SeverityConcern = "concern"
	SeverityBlocker = "blocker"
)

// Runtime states reported by Status.
const (
	StateRunning  = "running"
	StateDisabled = "disabled"
	StateNoModel  = "no_model"
	StateHalted   = "halted"
)

// Bounds of the tunables. A configured value outside its range is clamped, not
// rejected: a typo in config.json must not disable the watcher.
const (
	minReviewInterval     = 1
	maxReviewInterval     = 16
	defaultReviewInterval = 5
	minMaxNotes           = 1
	maxMaxNotes           = 32
	minBudgetRequests     = 1
	maxBudgetRequests     = 64
)

// Config is the runtime configuration of the advisor.
type Config struct {
	// Enabled is the master switch: off, no advisor agent is built.
	Enabled bool
	// Model is the id of the advisor model from the catalog. Empty disables
	// the advisor even when Enabled is set.
	Model string
	// ReviewMode is ReviewModeTurn or ReviewModeAgentEnd.
	ReviewMode string
	// ReviewInterval reviews only on every Nth eligible turn event.
	// The default is 5: the advisor reviews every fifth turn.
	ReviewInterval int
	// ContinueSeverity is the minimum severity that wakes an idle agent with
	// a follow-up run the user did not ask for. The default is blocker, so a
	// concern never starts a run on its own: only an explicit configuration
	// opts concerns into auto-resume.
	ContinueSeverity string
	// ImmuneTurns is the number of completed turns after a delivered
	// concern/blocker during which later concerns are downgraded to nit.
	// 0 means no immunity.
	ImmuneTurns int
	// MaxNotesPerUpdate bounds the non-blocker notes one review may deliver.
	MaxNotesPerUpdate int
	// BudgetRequests bounds the model calls of one review.
	BudgetRequests int
	// ReasoningEffort is the thinking level for the advisor model only: it
	// overrides the catalog entry for the advisor agent and leaves the main
	// agent on its own effort. Empty leaves the catalog entry as is.
	ReasoningEffort string
}

// DefaultConfig returns the built-in configuration: the advisor is off.
func DefaultConfig() Config {
	return Config{
		Enabled:           false,
		ReviewMode:        ReviewModeTurn,
		ReviewInterval:    defaultReviewInterval,
		ContinueSeverity:  SeverityBlocker,
		ImmuneTurns:       3,
		MaxNotesPerUpdate: 4,
		BudgetRequests:    12,
	}
}

// Normalized returns a copy with the mode and severity checked against their
// allow-lists and the numbers clamped to their ranges.
func (c Config) Normalized() Config {
	out := c
	if out.ReviewMode != ReviewModeTurn && out.ReviewMode != ReviewModeAgentEnd {
		out.ReviewMode = ReviewModeTurn
	}
	out.ReviewInterval = clamp(out.ReviewInterval, minReviewInterval, maxReviewInterval)
	if !ValidSeverity(out.ContinueSeverity) {
		out.ContinueSeverity = SeverityBlocker
	}
	if out.ImmuneTurns < 0 {
		out.ImmuneTurns = 0
	}
	out.MaxNotesPerUpdate = clamp(out.MaxNotesPerUpdate, minMaxNotes, maxMaxNotes)
	out.BudgetRequests = clamp(out.BudgetRequests, minBudgetRequests, maxBudgetRequests)
	if out.ReasoningEffort != "" && !provider.ValidEffort(out.ReasoningEffort) {
		out.ReasoningEffort = ""
	}
	return out
}

// ValidSeverity reports whether name is one of the three severities.
func ValidSeverity(name string) bool {
	switch name {
	case SeverityNit, SeverityConcern, SeverityBlocker:
		return true
	}
	return false
}

// SeverityRank orders severities: nit < concern < blocker.
func SeverityRank(name string) int {
	switch name {
	case SeverityConcern:
		return 1
	case SeverityBlocker:
		return 2
	}
	return 0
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
