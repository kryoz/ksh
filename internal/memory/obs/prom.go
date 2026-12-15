package obs

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// prefix is the name every metric of the memory carries.
const prefix = "agentmem_"

// recallBuckets are the buckets of the recall latency. The spec asks for 5 ms
// to 500 ms: a recall that takes longer is a timeout, and a timeout is counted
// by recall_total, not by a bucket nobody reads.
var recallBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.2, 0.3, 0.5}

// sizeBuckets are the buckets of the size of an injection and of the number of
// records a read returned.
var sizeBuckets = []float64{1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024, 2048}

// shareBuckets are the buckets of the share an injection took of the request
// it rode: the bloat of the context is visible as the mass moving right.
var shareBuckets = []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.2, 0.5, 1}

// delayBuckets are the buckets of the time a proposal waits for a review. The
// spec's alert is 14 days, so the scale is hours to weeks, not milliseconds.
var delayBuckets = []float64{60, 600, 3600, 21600, 86400, 604800}

// PromRecorder is the Recorder of a build that exports. It keeps the numbers
// Counters keeps and renders them in the Prometheus text exposition. The
// exposition is written here and not taken from a client library: the format is
// a few dozen lines, and the harness carries no monitoring dependency because
// of it. The registry is the recorder's own, never the global one.
type PromRecorder struct {
	Counters

	mu        sync.Mutex
	series    *registry
	project   string
	gauge     Gauge
	rebuiltAt time.Time
}

// NewPromRecorder returns a recorder that exports under one project label. The
// label is the name of the repository: a metric that carries a record identifier,
// a path or a text would be a cardinality bug, and the Recorder interface never
// lets one through.
func NewPromRecorder(project string) *PromRecorder {
	recorder := &PromRecorder{Counters: *NewCounters(), project: project}
	recorder.series = newRegistry()

	recorder.series.counter("proposals_total", "counter", "Write attempts and their fate.",
		[]string{"channel", "result"})
	recorder.series.counter("gate_violations_total", "counter", "Gate rules that refused a proposal.",
		[]string{"rule"})
	recorder.series.counter("review_decisions_total", "counter", "Decisions of a human over the inbox.",
		[]string{"action"})
	recorder.series.counter("recall_total", "counter", "Reads of the memory by their result.",
		[]string{"result"})
	recorder.series.counter("recall_stale_hits_total", "counter", "Returned records whose sources no longer match.",
		nil)
	recorder.series.counter("records_used_total", "counter", "How a record reached the model.",
		[]string{"via"})
	recorder.series.counter("feedback_total", "counter", "Verdicts of a user over what a turn injected.",
		[]string{"verdict"})
	recorder.series.counter("consolidation_runs_total", "counter", "Runs of the consolidator.",
		[]string{"result"})
	recorder.series.counter("consolidation_suggestions_total", "counter", "Suggestions the consolidator left.",
		[]string{"action"})
	recorder.series.counter("consolidation_tokens_total", "counter", "Tokens of the small model.",
		[]string{"direction"})
	recorder.series.counter("injections_total", "counter", "Injections into requests and the records a read dropped.",
		[]string{"reason"})

	recorder.series.histogram("inbox_review_delay_seconds", "Time from a proposal to a decision.",
		nil, delayBuckets)
	recorder.series.histogram("consolidation_duration_seconds", "Duration of a consolidator run.",
		nil, recallBuckets)
	recorder.series.histogram("recall_duration_seconds", "Latency of a read of the memory.",
		nil, recallBuckets)
	recorder.series.histogram("recall_injected_tokens", "Size of what a read put into a request.",
		nil, sizeBuckets)
	recorder.series.histogram("recall_hits", "How many records a read returned.",
		nil, sizeBuckets)
	recorder.series.histogram("injected_context_share", "Share an injection took of the request it rode.",
		nil, shareBuckets)
	recorder.series.histogram("session_injected_tokens", "Tokens one session injected in total.",
		nil, sizeBuckets)

	return recorder
}

// SetGauge replaces the state a scrape publishes. A collector calls it; a
// recorder without one publishes the counters and nothing else.
func (p *PromRecorder) SetGauge(gauge Gauge) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.gauge = gauge
}

// Proposal implements Recorder.
func (p *PromRecorder) Proposal(channel, result string) {
	p.Counters.Proposal(channel, result)
	p.series.add("proposals_total", []string{channel, result}, 1)
}

// GateViolation implements Recorder.
func (p *PromRecorder) GateViolation(rule string) {
	p.Counters.GateViolation(rule)
	p.series.add("gate_violations_total", []string{rule}, 1)
}

// Recall implements Recorder.
func (p *PromRecorder) Recall(d time.Duration, result string, hits, stale, tokens int) {
	p.Counters.Recall(d, result, hits, stale, tokens)

	p.series.add("recall_total", []string{result}, 1)
	p.series.observe("recall_duration_seconds", nil, d.Seconds())
	p.series.observe("recall_injected_tokens", nil, float64(tokens))
	p.series.observe("recall_hits", nil, float64(hits))
	if stale > 0 {
		p.series.add("recall_stale_hits_total", nil, float64(stale))
	}
}

// Injection implements Recorder.
func (p *PromRecorder) Injection(reason string, tokens int, contextShare float64) {
	p.Counters.Injection(reason, tokens, contextShare)
	p.series.add("injections_total", []string{reason}, 1)
	if contextShare > 0 {
		p.series.observe("injected_context_share", nil, contextShare)
	}
}

// SessionEnd implements Recorder.
func (p *PromRecorder) SessionEnd(tokens int) {
	p.Counters.SessionEnd(tokens)
	p.series.observe("session_injected_tokens", nil, float64(tokens))
}

// Review implements Recorder.
func (p *PromRecorder) Review(action string, inboxAge time.Duration) {
	p.Counters.Review(action, inboxAge)

	p.series.add("review_decisions_total", []string{action}, 1)
	p.series.observe("inbox_review_delay_seconds", nil, inboxAge.Seconds())
}

// Consolidation implements Recorder.
func (p *PromRecorder) Consolidation(result string, d time.Duration, tokensIn, tokensOut int, byAction map[string]int) {
	p.Counters.Consolidation(result, d, tokensIn, tokensOut, byAction)

	p.series.add("consolidation_runs_total", []string{result}, 1)
	p.series.observe("consolidation_duration_seconds", nil, d.Seconds())
	p.series.add("consolidation_tokens_total", []string{"in"}, float64(tokensIn))
	p.series.add("consolidation_tokens_total", []string{"out"}, float64(tokensOut))
	for action, count := range byAction {
		p.series.add("consolidation_suggestions_total", []string{action}, float64(count))
	}
}

// Used implements Recorder.
func (p *PromRecorder) Used(via string) {
	p.Counters.Used(via)
	p.series.add("records_used_total", []string{via}, 1)
}

// Feedback implements Recorder.
func (p *PromRecorder) Feedback(verdict string) {
	p.Counters.Feedback(verdict)
	p.series.add("feedback_total", []string{verdict}, 1)
}

// Reindexed records when the index was last rebuilt, for the gauge a scrape
// reads.
func (p *PromRecorder) Reindexed(at time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.rebuiltAt = at
}

// Write renders the whole exposition: the counters and the histograms of the
// session and the gauges of the state. The label sets of one family are sorted,
// so two scrapes of an unchanged memory are byte for byte the same.
func (p *PromRecorder) Write(w io.Writer) error {
	out := bufio.NewWriter(w)

	p.mu.Lock()
	defer p.mu.Unlock()

	body := &exposition{out: out}
	if err := p.series.write(body, p.project); err != nil {
		return err
	}

	return p.writeGauges(out)
}

// writeGauges renders the state: what is stored, not what happened.
func (p *PromRecorder) writeGauges(out *bufio.Writer) error {
	w := &exposition{out: out}
	gauge := p.gauge

	if gauge.Records != nil {
		w.line("# HELP " + prefix + "records Number of records.")
		w.line("# TYPE " + prefix + "records gauge")
		for _, key := range sortedRecordKeys(gauge.Records) {
			w.printf("%srecords{project=%q,tier=%q,type=%q,status=%q} %d\n",
				prefix, p.project, key.Tier, key.Type, key.Status, gauge.Records[key])
		}
	}

	if gauge.StaleByReason != nil {
		w.line("# HELP " + prefix + "records_stale Records whose sources no longer match.")
		w.line("# TYPE " + prefix + "records_stale gauge")
		for _, reason := range sortedStrings(gauge.StaleByReason) {
			w.printf("%srecords_stale{project=%q,reason=%q} %d\n",
				prefix, p.project, reason, gauge.StaleByReason[reason])
		}
	}

	w.line("# HELP " + prefix + "core_size_bytes Size of the core the block carries.")
	w.line("# TYPE " + prefix + "core_size_bytes gauge")
	w.printf("%score_size_bytes{project=%q} %d\n", prefix, p.project, gauge.CoreBytes)

	w.line("# HELP " + prefix + "inbox_oldest_age_seconds Age of the oldest proposal.")
	w.line("# TYPE " + prefix + "inbox_oldest_age_seconds gauge")
	w.printf("%sinbox_oldest_age_seconds{project=%q} %.0f\n",
		prefix, p.project, gauge.InboxOldest.Seconds())

	if !p.rebuiltAt.IsZero() {
		w.line("# HELP " + prefix + "index_last_rebuild_timestamp_seconds When the index was rebuilt.")
		w.line("# TYPE " + prefix + "index_last_rebuild_timestamp_seconds gauge")
		w.printf("%sindex_last_rebuild_timestamp_seconds{project=%q} %d\n",
			prefix, p.project, p.rebuiltAt.Unix())
	}

	return w.done()
}

// exposition writes the lines of one scrape and keeps the first failure: a
// half-written exposition is worse than none, and a caller has to be told.
type exposition struct {
	out *bufio.Writer
	err error
}

func (e *exposition) line(text string) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintln(e.out, text)
}

func (e *exposition) printf(format string, args ...any) {
	if e.err != nil {
		return
	}
	_, e.err = fmt.Fprintf(e.out, format, args...)
}

func (e *exposition) done() error {
	if e.err != nil {
		return e.err
	}

	return e.out.Flush()
}

// registry is the set of series one recorder publishes.
type registry struct {
	order   []string
	metrics map[string]*series
}

// series is one family: a counter, a gauge or a histogram.
type series struct {
	kind    string
	help    string
	labels  []string
	buckets []float64
	// values holds the value of each label set of a counter or a gauge, keyed
	// by the joined label values.
	values map[string]float64
	// counts holds the bucket counts of a histogram, in bucket order.
	counts map[string][]uint64
	sums   map[string]float64
	// totals holds the number of observations of a histogram: the +Inf bucket
	// and _count, which a value above the last bound still belongs to.
	totals map[string]uint64
}

func newRegistry() *registry {
	return &registry{metrics: map[string]*series{}}
}

func (r *registry) counter(name, kind, help string, labels []string) {
	if _, seen := r.metrics[name]; seen {
		return
	}
	r.order = append(r.order, name)
	r.metrics[name] = &series{kind: kind, help: help, labels: labels, values: map[string]float64{}}
}

func (r *registry) histogram(name, help string, labels []string, buckets []float64) {
	if _, seen := r.metrics[name]; seen {
		return
	}
	r.order = append(r.order, name)
	r.metrics[name] = &series{
		kind: "histogram", help: help, labels: labels, buckets: buckets,
		values: map[string]float64{}, counts: map[string][]uint64{}, sums: map[string]float64{},
		totals: map[string]uint64{},
	}
}

// add counts one observation of a counter or sets a gauge.
func (r *registry) add(name string, labels []string, value float64) {
	found, seen := r.metrics[name]
	if !seen {
		return
	}

	found.values[key(labels)] += value
}

// observe records one observation of a histogram.
func (r *registry) observe(name string, labels []string, value float64) {
	found, seen := r.metrics[name]
	if !seen {
		return
	}

	id := key(labels)
	counts, ok := found.counts[id]
	if !ok {
		counts = make([]uint64, len(found.buckets))
		found.counts[id] = counts
	}
	for index, bound := range found.buckets {
		if value <= bound {
			counts[index]++
		}
	}
	found.sums[id] += value
	found.totals[id]++
}

// write renders every family in the order it was declared.
func (r *registry) write(w *exposition, project string) error {
	for _, name := range r.order {
		found := r.metrics[name]

		w.line("# HELP " + prefix + name + " " + found.help)
		w.line("# TYPE " + prefix + name + " " + found.kind)

		if found.kind == "histogram" {
			found.writeHistogram(w, prefix+name, project)

			continue
		}
		found.writeValues(w, prefix+name, project)
	}

	return w.done()
}

func (s *series) writeValues(w *exposition, name, project string) {
	for _, id := range sortedStrings(s.values) {
		w.printf("%s%s %s\n", name, labelString(s.labels, project, id),
			strconv.FormatFloat(s.values[id], 'g', -1, 64))
	}
}

func (s *series) writeHistogram(w *exposition, name, project string) {
	for _, id := range sortedStrings(s.counts) {
		counts := s.counts[id]
		for index, bound := range s.buckets {
			w.printf("%s_bucket{project=%q%s,le=%q} %d\n",
				name, project, labelTail(s.labels, id), strconv.FormatFloat(bound, 'g', -1, 64), counts[index])
		}
		w.printf("%s_bucket{project=%q%s,le=\"+Inf\"} %d\n",
			name, project, labelTail(s.labels, id), s.totals[id])
		w.printf("%s_sum{project=%q%s} %s\n", name, project, labelTail(s.labels, id),
			strconv.FormatFloat(s.sums[id], 'g', -1, 64))
		w.printf("%s_count{project=%q%s} %d\n", name, project, labelTail(s.labels, id), s.totals[id])
	}
}

// labelString is the label list of a sample, the project first.
func labelString(labels []string, project, id string) string {
	values := strings.Split(id, "\x00")
	parts := make([]string, 0, len(labels)+1)
	parts = append(parts, fmt.Sprintf("project=%q", project))
	for index, label := range labels {
		parts = append(parts, fmt.Sprintf("%s=%q", label, values[index]))
	}

	return "{" + strings.Join(parts, ",") + "}"
}

// labelTail is the label list of a histogram sample without the project, which
// the bucket line already carries.
func labelTail(labels []string, id string) string {
	if len(labels) == 0 {
		return ""
	}

	values := strings.Split(id, "\x00")
	parts := make([]string, 0, len(labels))
	for index, label := range labels {
		parts = append(parts, fmt.Sprintf("%s=%q", label, values[index]))
	}

	return "," + strings.Join(parts, ",")
}

// key joins the label values of one sample.
func key(labels []string) string {
	return strings.Join(labels, "\x00")
}

func sortedStrings[T any](in map[string]T) []string {
	out := make([]string, 0, len(in))
	for id := range in {
		out = append(out, id)
	}
	sort.Strings(out)

	return out
}
