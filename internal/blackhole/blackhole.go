// Package blackhole compacts a session without a model call and keeps the raw
// history searchable. It is the compaction half of the pi-blackhole extension
// ported to ksh: a deterministic structural summary replaces the old
// conversation, and the recall tool reads back the stored entries the summary
// left out. Observational memory is not part of it.
package blackhole

import (
	"context"
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/session"
)

// Bounds of the tunables. A configured value outside its range is clamped, not
// rejected: a typo in config.json must not disable the harness.
const (
	// DefaultRecallMaxChars bounds one recall response, about 12k tokens: one
	// huge stored message must not flood the context.
	DefaultRecallMaxChars = 48000

	minRecallMaxChars = 2000
	maxRecallMaxChars = 200000
)

// Config is the runtime configuration of the feature.
type Config struct {
	// Enabled is the master switch: off, the tool, the command and the prompt
	// note are all absent, and the prefix stays the one of a plain run.
	Enabled bool
	// RecallMaxChars bounds one recall response.
	RecallMaxChars int
	// IndexEnabled switches the derived SQLite FTS5 recall tables on. Off,
	// recall keeps the in-memory BM25 path and writes no index rows.
	IndexEnabled bool
	// SessionsDir is where the project session databases live. A cross-session
	// handle "session:<database>.db#<session id>#<entry id>" resolves against
	// it; empty falls back to the directory of the current session.
	SessionsDir string
}

// Feature is the compaction and recall engine of one project. The session is
// read through a source function because /new and /resume swap it under a
// running client, and a stored pointer would go stale on the first rotation.
type Feature struct {
	cfg    Config
	source func() *session.Session
}

// Report is the outcome of one compaction, rendered for a client.
type Report struct {
	Messages int    `json:"messages"` // entries folded into the summary
	Kept     int    `json:"kept"`     // entries that stay raw after the boundary
	Chars    int    `json:"chars"`    // size of the summary
	Text     string `json:"text"`     // pre-rendered lines for a client

	// Summary is the text the compaction appended, and Folded is the transcript
	// it folded. They are not for the client: the memory capture reads them.
	Summary string `json:"-"`
	Folded  string `json:"-"`
}

// DefaultConfig returns the built-in configuration: the feature is on, so a
// compaction is one command away in every project that does not opt out.
func DefaultConfig() Config {
	return Config{Enabled: true, RecallMaxChars: DefaultRecallMaxChars, IndexEnabled: true}
}

// New builds the feature for one project.
func New(cfg Config, source func() *session.Session) *Feature {
	return &Feature{cfg: cfg.Normalized(), source: source}
}

// Normalized returns a copy with the numbers clamped to their ranges.
func (c Config) Normalized() Config {
	out := c
	out.RecallMaxChars = clamp(out.RecallMaxChars, minRecallMaxChars, maxRecallMaxChars)

	return out
}

// Config returns the configuration the feature runs on.
func (f *Feature) Config() Config {
	return f.cfg
}

// Note is the tooling-layer guidance of the feature. It rides with the tool
// protocol and says nothing when the feature is off, so a plain run keeps the
// prefix unchanged. It is a method of Config because the prompt is built before
// the engine exists.
func (c Config) Note() string {
	if !c.Enabled {
		return ""
	}

	return "blackhole: /compact replaces the old conversation with a deterministic structural summary; " +
		"no model is called for it. What the summary drops stays stored: recall searches the raw session " +
		"history, expands one entry by #N, and pages a stored body with #N:text or stored file content with " +
		"#N:path, and mode:sessions searches every session of the project family. After a compaction, search the history before redoing work."
}

// Compact folds the live window of the session into a deterministic summary and
// appends it as a compaction entry. The session file is append-only: the folded
// entries stay in it, and recall keeps reading them.
func (f *Feature) Compact(ctx context.Context) (Report, error) {
	if err := ctx.Err(); err != nil {
		return Report{}, err
	}

	sess := f.session()
	if sess == nil {
		return Report{}, fmt.Errorf("compacting the session: no session is open")
	}
	history, err := Load(sess)
	if err != nil {
		return Report{}, fmt.Errorf("compacting the session: %w", err)
	}
	live := history.Live()
	cut, ok := history.cutPoint(live)
	if !ok {
		return Report{}, fmt.Errorf("compacting the session: the live window holds %d entries, too few to compact", len(live))
	}

	folded, kept := live[:cut], live[cut:]
	summary := buildSummary(folded, history.Summary)
	if _, err := sess.Append(session.EntryCompaction, session.Compaction{
		Summary:  summary,
		Boundary: kept[0].ID,
	}); err != nil {
		return Report{}, err
	}

	return Report{
		Messages: len(folded),
		Kept:     len(kept),
		Chars:    len(summary),
		Text: fmt.Sprintf("compacted %d entries into a %d-character summary; %d newest entries stay raw.\n"+
			"The folded entries stay in the session file: recall reads them.", len(folded), len(summary), len(kept)),
		Summary: summary,
		Folded:  renderTranscript(folded),
	}, nil
}

// renderTranscript is the folded part of the session as the memory capture
// reads it: one line per entry, the role and the text. Tool calls and results
// are dropped: the capture asks for knowledge, and the commands a turn ran are
// events, not knowledge.
func renderTranscript(entries []Entry) string {
	var out strings.Builder

	for _, entry := range entries {
		text := strings.TrimSpace(entry.Text)
		if text == "" {
			continue
		}
		fmt.Fprintf(&out, "%s: %s\n", entry.Role, oneLineOf(text))
	}

	return strings.TrimRight(out.String(), "\n")
}

// oneLineOf collapses one entry to a single line, so the transcript a capture
// reads is a transcript and not a wall of code.
func oneLineOf(text string) string {
	const entryClip = 600

	line := strings.Join(strings.Fields(text), " ")
	if len(line) > entryClip {
		// The cut lands on a byte: the broken rune at its edge is dropped.
		line = strings.ToValidUTF8(line[:entryClip], "")
	}

	return line
}

// session returns the session the feature reads, nil when none is open.
func (f *Feature) session() *session.Session {
	if f.source == nil {
		return nil
	}

	return f.source()
}

// cutPoint returns the index in live where the raw tail begins: the last user
// turn, so the turn the model is working on survives the compaction whole. The
// reference extension calls this behavior the minimal tail.
func (h History) cutPoint(live []Entry) (int, bool) {
	if len(live) < minLiveEntries {
		return 0, false
	}
	for i := len(live) - 1; i >= 0; i-- {
		if live[i].Role == "user" && i > 0 {
			return i, true
		}
	}
	return len(live) - 1, true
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

// clip cuts text to n runes and marks the cut.
func clip(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}

	return strings.TrimRight(string(runes[:n]), " ") + "..."
}

// clipLine flattens text to one line of at most n runes.
func clipLine(text string, n int) string {
	flattened := strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " ")

	return clip(flattened, n)
}

func firstLine(text string) string {
	if i := strings.IndexByte(text, '\n'); i >= 0 {
		return strings.TrimSpace(text[:i])
	}

	return strings.TrimSpace(text)
}

func lastLine(text string) string {
	text = strings.TrimRight(text, "\n")
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return strings.TrimSpace(text[i+1:])
	}

	return strings.TrimSpace(text)
}
