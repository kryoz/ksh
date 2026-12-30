package memory

import "time"

// Config is the configuration of the memory of one project.
type Config struct {
	// Enabled turns the memory on. A project without it carries no memory tools
	// and no injection, so the feature changes nothing until it is asked for.
	Enabled bool
	// Root is the directory the records live in, relative to the project root.
	Root string
	// Recall bounds one read of the memory.
	Recall RecallConfig
	// Gate is what refuses a proposal.
	Gate GateConfig
	// Write bounds what one session may write.
	Write WriteConfig
	// Consolidate is the background pass that reads the inbox on a small model
	// and leaves an advice on every record. It runs only when Model is set.
	Consolidate ConsolidateConfig
	// Embeddings is the semantic half of the search. It runs only when Enabled.
	Embeddings EmbeddingsConfig
	// Metrics is what the memory publishes about itself.
	Metrics MetricsConfig
}

// WriteMode is where a proposal lands.
type WriteMode string

// The write modes.
const (
	// WriteInbox sends every proposal to the inbox, where a human decides.
	WriteInbox WriteMode = "inbox"
	// WriteDirect writes an accepted proposal straight into the notes. It is for
	// a trusted environment, and it is off by default for a reason.
	WriteDirect WriteMode = "direct"
)

// WriteConfig is what bounds the write path.
type WriteConfig struct {
	// Mode is where a proposal lands.
	Mode WriteMode
	// MaxProposalsPerSession is how many proposals one session may write. A
	// session that floods the inbox is a session that was not reading.
	MaxProposalsPerSession int
	// MaxCaptureOnCompaction is how many records one compaction may capture
	// into the inbox. Zero means the model answer alone bounds it.
	MaxCaptureOnCompaction int
	// MaxImportPerRun is how many proposals one wiki import may write into
	// the inbox. Zero removes the ceiling.
	MaxImportPerRun int
	// UpdateMinScore is the cosine a note needs against a promoted proposal
	// for the promote to supersede the note instead of adding a twin. Zero
	// turns the semantic look off; a project without an embeddings endpoint
	// keeps the hash dedup alone.
	UpdateMinScore float64
}

// ConsolidateConfig is the background pass over the inbox. The model is an
// identifier of the model catalog: a run needs judgement and not reasoning,
// so it is a separate, cheaper model than the session runs on.
type ConsolidateConfig struct {
	// Model is the model the consolidator and the compaction capture run on.
	// Empty turns both off.
	Model string
	// TriggerInboxSize is the inbox size at which a session end runs the
	// consolidator on its own.
	TriggerInboxSize int
	// Timeout bounds one call of the model, and with it one run.
	Timeout time.Duration
}

// EmbeddingsConfig is the semantic half of the search. The endpoint is an
// OpenAI-compatible /v1/embeddings server, typically a local one.
type EmbeddingsConfig struct {
	// Enabled turns the hybrid search on.
	Enabled bool
	// Endpoint is the base URL of the embeddings server.
	Endpoint string
	// Model is the model name the endpoint serves.
	Model string
	// Timeout bounds one call of the endpoint. A call that fails costs the
	// query its semantic half, not its answer.
	Timeout time.Duration
	// Batch is how many texts one request embeds.
	Batch int
}

// MetricsConfig is the export of the numbers the memory keeps. It is off by
// default: a project that never asked for monitoring carries no endpoint and
// writes no file.
type MetricsConfig struct {
	// Enabled turns the export on.
	Enabled bool
	// ProjectLabel is the value of the one label every metric carries. "auto"
	// means the name of the repository.
	ProjectLabel string
	// Listen is the address the endpoint binds. Empty turns the endpoint off
	// and leaves the textfile.
	Listen string
	// TextfilePath is the directory or the file the textfile collector reads.
	// Empty turns the file off.
	TextfilePath string
	// GaugeRefresh is how often the state gauges are read. The scrape reads the
	// cached snapshot, so Prometheus never makes the memory touch the disk.
	GaugeRefresh time.Duration
}

// RecallMode is how a session carries the memory.
type RecallMode string

// The recall modes.
const (
	// ModeDelta is the opt-in per-turn injection: every turn searches and
	// carries only the records the session has not seen yet.
	ModeDelta RecallMode = "delta"
	// ModeStaticFull puts the whole memory into the system prompt once per
	// session and skips the per-turn search. A memory above its limit falls
	// back to the core-only snapshot, with memory_search as the read path.
	ModeStaticFull RecallMode = "static_full"
)

// RecallConfig is the budget of one injection and of a session of them.
type RecallConfig struct {
	// Mode is static_full by default, with a tool-only fallback, or delta for
	// per-turn injection on explicit request.
	Mode RecallMode
	// BudgetTokens is the size the block of one turn may reach.
	BudgetTokens int
	// MaxHits is the number of records the block may name.
	MaxHits int
	// MinScore is the relevance a record needs to enter the block. Zero
	// disables the threshold; the scale is the search's own, so the value is
	// one to calibrate on real data.
	MinScore float64
	// SessionBudgetTokens is what one session may inject in total. Past it
	// only the tool search answers.
	SessionBudgetTokens int
	// StaticFullMaxTokens bounds the static_full snapshot. A memory above it
	// runs as delta.
	StaticFullMaxTokens int
	// Timeout is how long a read may take. A turn that waits longer goes
	// without the memory rather than without an answer.
	Timeout time.Duration
}

// DefaultConfig returns the configuration of a project that never mentioned
// the memory.
func DefaultConfig() Config {
	return Config{
		Enabled: true,
		Root:    ".ksh/memory",
		Recall: RecallConfig{
			Mode:                ModeStaticFull,
			BudgetTokens:        1000,
			MaxHits:             5,
			SessionBudgetTokens: 6000,
			StaticFullMaxTokens: 6000,
			Timeout:             200 * time.Millisecond,
		},
		Gate: DefaultGateConfig(),
		Write: WriteConfig{
			Mode:                   WriteInbox,
			MaxProposalsPerSession: 20,
			MaxCaptureOnCompaction: 10,
			MaxImportPerRun:        40,
			UpdateMinScore:         0.85,
		},
		Consolidate: ConsolidateConfig{
			TriggerInboxSize: 7,
			Timeout:          30 * time.Second,
		},
		Embeddings: EmbeddingsConfig{
			Enabled:  true,
			Endpoint: "http://127.0.0.1:8001",
			Model:    "bge-m3",
			Timeout:  2 * time.Second,
			Batch:    32,
		},
		Metrics: MetricsConfig{
			ProjectLabel: "auto",
			GaugeRefresh: 30 * time.Second,
		},
	}
}
