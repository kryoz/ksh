package obs

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPromExpositionCarriesTheCatalog pins the shape of what a scrape sees: the
// families of the catalog, their types and the one label every sample carries.
func TestPromExpositionCarriesTheCatalog(t *testing.T) {
	recorder := NewPromRecorder("demo")

	recorder.Proposal("tool", "accepted")
	recorder.Proposal("tool", "accepted")
	recorder.Proposal("hook", "gate_rejected")
	recorder.GateViolation("secret")
	recorder.Recall(12*time.Millisecond, "hit", 3, 1, 420)
	recorder.Review("promote", 2*time.Hour)
	recorder.Used("get")
	recorder.Feedback("useful")
	recorder.SetGauge(Gauge{
		Records: map[RecordKey]int{
			{Tier: "notes", Type: "decision", Status: "active"}: 2,
			{Tier: "inbox", Type: "gotcha", Status: "active"}:   1,
		},
		StaleByReason: map[string]int{"source missing": 1},
		CoreBytes:     512,
		InboxOldest:   3 * time.Hour,
	})

	var out bytes.Buffer
	if err := recorder.Write(&out); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	text := out.String()

	for _, want := range []string{
		"# TYPE agentmem_proposals_total counter",
		`agentmem_proposals_total{project="demo",channel="tool",result="accepted"} 2`,
		`agentmem_proposals_total{project="demo",channel="hook",result="gate_rejected"} 1`,
		"# TYPE agentmem_gate_violations_total counter",
		`agentmem_gate_violations_total{project="demo",rule="secret"} 1`,
		"# TYPE agentmem_recall_total counter",
		`agentmem_recall_total{project="demo",result="hit"} 1`,
		"# TYPE agentmem_recall_duration_seconds histogram",
		`agentmem_recall_duration_seconds_bucket{project="demo",le="0.05"} 1`,
		`agentmem_recall_duration_seconds_count{project="demo"} 1`,
		"# TYPE agentmem_inbox_review_delay_seconds histogram",
		`agentmem_review_decisions_total{project="demo",action="promote"} 1`,
		`agentmem_records_used_total{project="demo",via="get"} 1`,
		`agentmem_feedback_total{project="demo",verdict="useful"} 1`,
		"# TYPE agentmem_records gauge",
		`agentmem_records{project="demo",tier="inbox",type="gotcha",status="active"} 1`,
		`agentmem_records{project="demo",tier="notes",type="decision",status="active"} 2`,
		"# TYPE agentmem_records_stale gauge",
		`agentmem_records_stale{project="demo",reason="source missing"} 1`,
		`agentmem_core_size_bytes{project="demo"} 512`,
		`agentmem_inbox_oldest_age_seconds{project="demo"} 10800`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the exposition carries no %q:\n%s", want, text)
		}
	}
}

// TestPromExpositionIsStable pins the determinism a cache and a diff depend on:
// two scrapes of an unchanged memory are byte for byte the same.
func TestPromExpositionIsStable(t *testing.T) {
	recorder := NewPromRecorder("demo")
	recorder.Proposal("tool", "accepted")
	recorder.Recall(time.Millisecond, "empty", 0, 0, 0)
	recorder.SetGauge(Gauge{Records: map[RecordKey]int{
		{Tier: "notes", Type: "decision", Status: "active"}: 1,
		{Tier: "notes", Type: "gotcha", Status: "active"}:   1,
	}})

	var first, second bytes.Buffer
	if err := recorder.Write(&first); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if err := recorder.Write(&second); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	if first.String() != second.String() {
		t.Fatalf("two scrapes differ:\n%s\n---\n%s", first.String(), second.String())
	}
}

// TestHistogramCountsObservationsAboveEveryBucket pins the +Inf rule: a value
// above the last bound still lands in +Inf and _count, or a Prometheus rate
// over the family quietly loses those observations.
func TestHistogramCountsObservationsAboveEveryBucket(t *testing.T) {
	recorder := NewPromRecorder("demo")

	recorder.Recall(time.Second, "hit", 1, 0, 10)
	recorder.Review("promote", 3*time.Hour)

	var out bytes.Buffer
	if err := recorder.Write(&out); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	text := out.String()

	for _, want := range []string{
		`agentmem_recall_duration_seconds_bucket{project="demo",le="0.5"} 0`,
		`agentmem_recall_duration_seconds_bucket{project="demo",le="+Inf"} 1`,
		`agentmem_recall_duration_seconds_count{project="demo"} 1`,
		`agentmem_inbox_review_delay_seconds_bucket{project="demo",le="86400"} 1`,
		`agentmem_inbox_review_delay_seconds_count{project="demo"} 1`,
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("the exposition carries no %q:\n%s", want, text)
		}
	}
}

// TestPromLabelsCarryNoRecordData is the cardinality rule: a label is a name of
// a kind, never an identifier, a path or a text. The recorder cannot be handed
// one, so the test hands it the closest thing and checks the output.
func TestPromLabelsCarryNoRecordData(t *testing.T) {
	recorder := NewPromRecorder("demo")

	recorder.Proposal("tool", "accepted")
	recorder.GateViolation("secret")
	recorder.Review("promote", time.Hour)
	recorder.Used("get")
	recorder.Feedback("miss")

	var out bytes.Buffer
	if err := recorder.Write(&out); err != nil {
		t.Fatalf("Write() error = %v", err)
	}

	for _, line := range strings.Split(out.String(), "\n") {
		if !strings.Contains(line, "{") {
			continue
		}
		for _, forbidden := range []string{".md", "/", "decision-", "convention-"} {
			if strings.Contains(line, forbidden) {
				t.Fatalf("a sample carries record data (%q): %s", forbidden, line)
			}
		}
	}
}

// TestExporterWritesTheTextfileAtomically pins the export a GUI process leaves
// behind: the file appears, it holds the exposition, and a second write replaces
// it instead of appending to it.
func TestExporterWritesTheTextfileAtomically(t *testing.T) {
	dir := t.TempDir()

	recorder := NewPromRecorder("demo")
	recorder.Proposal("tool", "accepted")

	exporter := NewExporter(recorder, "", dir)
	if err := exporter.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}

	recorder.Proposal("tool", "accepted")
	if err := exporter.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	data, err := os.ReadFile(filepath.Join(dir, "agentmem.prom"))
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if !strings.Contains(string(data), `agentmem_proposals_total{project="demo",channel="tool",result="accepted"} 2`) {
		t.Fatalf("the textfile carries no proposal:\n%s", data)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("the directory holds %d files, want the textfile alone", len(entries))
	}
}

// TestExporterServesMetrics pins the endpoint: a scrape gets the exposition and
// nothing else is served.
func TestExporterServesMetrics(t *testing.T) {
	recorder := NewPromRecorder("demo")
	recorder.Recall(time.Millisecond, "hit", 1, 0, 10)

	exporter := NewExporter(recorder, "127.0.0.1:0", "")
	if err := exporter.Start(); err != nil {
		t.Fatalf("Start() error = %v", err)
	}
	defer func() { _ = exporter.Close() }()

	server := httptest.NewServer(http.HandlerFunc(exporter.handle))
	defer server.Close()

	response, err := http.Get(server.URL)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	var out bytes.Buffer
	if _, err := out.ReadFrom(response.Body); err != nil {
		t.Fatalf("ReadFrom() error = %v", err)
	}
	if !strings.Contains(out.String(), `agentmem_recall_total{project="demo",result="hit"} 1`) {
		t.Fatalf("the endpoint carries no recall:\n%s", out.String())
	}
}

// TestStateCollectorKeepsTheLastSnapshot pins the rule that a scrape never
// touches the disk: a source that fails leaves the previous snapshot in place.
func TestStateCollectorKeepsTheLastSnapshot(t *testing.T) {
	recorder := NewPromRecorder("demo")
	source := &fakeSource{gauge: Gauge{CoreBytes: 100}}

	collector := NewStateCollector(source, recorder, 0)
	collector.Refresh(context.Background())
	if source.reads != 1 {
		t.Fatalf("Refresh() read the source %d times, want once", source.reads)
	}

	source.err = errors.New("store is busy")
	collector.Refresh(context.Background())

	var out bytes.Buffer
	if err := recorder.Write(&out); err != nil {
		t.Fatalf("Write() error = %v", err)
	}
	if !strings.Contains(out.String(), "agentmem_core_size_bytes{project=\"demo\"} 100") {
		t.Fatalf("a failed read lost the snapshot:\n%s", out.String())
	}
}

// fakeSource is a StateSource a test breaks on purpose.
type fakeSource struct {
	gauge Gauge
	err   error
	reads int
}

func (f *fakeSource) Gauge(ctx context.Context) (Gauge, error) {
	f.reads++

	return f.gauge, f.err
}
