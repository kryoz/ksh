// Package obs is the observability of the memory: the numbers every decision
// leaves behind. The core depends on the Recorder interface and never on an
// exporter, so a build without monitoring carries no monitoring dependency.
package obs

import (
	"sync"
	"time"
)

// Recorder is what the memory reports about itself. Every method takes plain
// values: a recorder never sees a record, a path or a text, because a label
// that carries data is a cardinality bug.
type Recorder interface {
	// Proposal reports one write attempt and its fate: accepted,
	// gate_rejected, duplicate or rate_limited.
	Proposal(channel, result string)
	// GateViolation reports one rule that refused a proposal.
	GateViolation(rule string)
	// Recall reports one read: how long it took, whether it produced anything
	// and how much of it went into the request.
	Recall(d time.Duration, result string, hits, stale, tokens int)
	// Injection reports one turn that carried records into a request, and
	// every record a read dropped instead: first_turn, delta or
	// post_compaction for what went in; skipped_dedup, skipped_threshold or
	// skipped_session_cap for what did not. The share is the part the block
	// took of the request it rode.
	Injection(reason string, tokens int, contextShare float64)
	// SessionEnd reports what one session injected in total.
	SessionEnd(tokens int)
	// Review reports one decision of a human over the inbox.
	Review(action string, inboxAge time.Duration)
	// Consolidation reports one run of the consolidator.
	Consolidation(result string, d time.Duration, tokensIn, tokensOut int, byAction map[string]int)
	// Used reports that a record reached the model: through memory_get or by
	// being cited.
	Used(via string)
	// Feedback reports one verdict of a user over what a turn injected.
	Feedback(verdict string)
}

// StatsSource is a Recorder that also keeps the numbers a client reads. The
// memory reports through it, so a build with an exporter and a build without
// one answer the same question.
type StatsSource interface {
	Recorder
	Stats() Stats
}

// NopRecorder is the default recorder: the memory works, and nothing is
// exported. Tests and builds without monitoring use it.
type NopRecorder struct{}

// Proposal implements Recorder.
func (NopRecorder) Proposal(string, string) {}

// GateViolation implements Recorder.
func (NopRecorder) GateViolation(string) {}

// Recall implements Recorder.
func (NopRecorder) Recall(time.Duration, string, int, int, int) {}

// Injection implements Recorder.
func (NopRecorder) Injection(string, int, float64) {}

// SessionEnd implements Recorder.
func (NopRecorder) SessionEnd(int) {}

// Review implements Recorder.
func (NopRecorder) Review(string, time.Duration) {}

// Consolidation implements Recorder.
func (NopRecorder) Consolidation(string, time.Duration, int, int, map[string]int) {
}

// Used implements Recorder.
func (NopRecorder) Used(string) {}

// Feedback implements Recorder.
func (NopRecorder) Feedback(string) {}

// Stats is the in-process view of the same numbers an exporter would publish.
// The GUI and the CLI read it, so they do not depend on monitoring being up.
type Stats struct {
	// Proposals counts the write attempts by their fate.
	ProposalsAccepted    int
	ProposalsRejected    int
	ProposalsDuplicate   int
	ProposalsRateLimited int

	// Violations counts the Gate rules by identifier.
	Violations map[string]int

	// Recalls counts the reads by their result: hit, empty, timeout, error.
	RecallsHit     int
	RecallsEmpty   int
	RecallsTimeout int
	RecallsError   int

	// RecallDuration is the total time the reads took, for an average.
	RecallDuration time.Duration
	// InjectedTokens is the total size of what the reads put into requests.
	InjectedTokens int
	// RecallHits is the total number of records the reads returned.
	RecallHits int
	// StaleHits counts the returned records whose sources no longer match.
	StaleHits int
	// Consolidation counts the runs of the consolidator by their result and the
	// suggestions they left, by action.
	Consolidations         map[string]int
	Suggestions            map[string]int
	ConsolidationTime      time.Duration
	ConsolidationTokensIn  int
	ConsolidationTokensOut int

	// Used counts how a record reached the model: get or cited.
	Used map[string]int
	// Feedback counts the verdicts of a user: useful or miss.
	Feedback map[string]int
	// Reviews counts the decisions of a human by action.
	Reviews map[string]int
	// Injections counts what the turns carried into requests and dropped,
	// by reason.
	Injections map[string]int
	// ContextShareSum and ContextShareCount are the total and the number of
	// the shares an injection took of the request it rode, for an average.
	ContextShareSum   float64
	ContextShareCount int
	// SessionInjectedTokens is what the last finished session injected.
	SessionInjectedTokens int
}

// Counters is the Recorder of one process: it keeps the numbers Stats reports.
// It is the default a build without an exporter runs on.
type Counters struct {
	mu    sync.Mutex
	stats Stats
}

// NewCounters returns a recorder that keeps its numbers in the process.
func NewCounters() *Counters {
	return &Counters{stats: Stats{
		Violations:     map[string]int{},
		Consolidations: map[string]int{},
		Suggestions:    map[string]int{},
		Used:           map[string]int{},
		Feedback:       map[string]int{},
		Reviews:        map[string]int{},
		Injections:     map[string]int{},
	}}
}

// Proposal implements Recorder.
func (c *Counters) Proposal(channel, result string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch result {
	case "accepted":
		c.stats.ProposalsAccepted++
	case "gate_rejected":
		c.stats.ProposalsRejected++
	case "duplicate":
		c.stats.ProposalsDuplicate++
	case "rate_limited":
		c.stats.ProposalsRateLimited++
	}
}

// GateViolation implements Recorder.
func (c *Counters) GateViolation(rule string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Violations[rule]++
}

// Recall implements Recorder.
func (c *Counters) Recall(d time.Duration, result string, hits, stale, tokens int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	switch result {
	case "hit":
		c.stats.RecallsHit++
	case "empty":
		c.stats.RecallsEmpty++
	case "timeout":
		c.stats.RecallsTimeout++
	case "error":
		c.stats.RecallsError++
	}
	c.stats.RecallDuration += d
	c.stats.InjectedTokens += tokens
	c.stats.RecallHits += hits
	c.stats.StaleHits += stale
}

// Review implements Recorder.
func (c *Counters) Review(action string, _ time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Reviews[action]++
}

// Consolidation implements Recorder.
func (c *Counters) Consolidation(result string, d time.Duration, tokensIn, tokensOut int, byAction map[string]int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Consolidations[result]++
	c.stats.ConsolidationTime += d
	c.stats.ConsolidationTokensIn += tokensIn
	c.stats.ConsolidationTokensOut += tokensOut
	for action, count := range byAction {
		c.stats.Suggestions[action] += count
	}
}

// Used implements Recorder.
func (c *Counters) Used(via string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Used[via]++
}

// Feedback implements Recorder.
func (c *Counters) Feedback(verdict string) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Feedback[verdict]++
}

// Injection implements Recorder.
func (c *Counters) Injection(reason string, tokens int, contextShare float64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.Injections[reason]++
	if contextShare > 0 {
		c.stats.ContextShareSum += contextShare
		c.stats.ContextShareCount++
	}
}

// SessionEnd implements Recorder.
func (c *Counters) SessionEnd(tokens int) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.stats.SessionInjectedTokens = tokens
}

// Stats returns a copy of the numbers kept so far.
func (c *Counters) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.snapshot()
}

// snapshot copies the counters. The maps are copied so a caller cannot reach
// into the recorder through a returned Stats.
func (c *Counters) snapshot() Stats {
	out := c.stats
	out.Violations = copyCounters(c.stats.Violations)
	out.Consolidations = copyCounters(c.stats.Consolidations)
	out.Suggestions = copyCounters(c.stats.Suggestions)
	out.Used = copyCounters(c.stats.Used)
	out.Feedback = copyCounters(c.stats.Feedback)
	out.Reviews = copyCounters(c.stats.Reviews)
	out.Injections = copyCounters(c.stats.Injections)

	return out
}

// copyCounters copies one counter map.
func copyCounters(in map[string]int) map[string]int {
	out := make(map[string]int, len(in))
	for key, value := range in {
		out[key] = value
	}

	return out
}
