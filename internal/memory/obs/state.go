package obs

import (
	"context"
	"sort"
	"sync"
	"time"
)

// RecordKey is one cell of the records gauge: where a record lives, what it is
// and what state it is in. A record identifier is never a label: the gauge
// counts, it does not name.
type RecordKey struct {
	Tier   string
	Type   string
	Status string
}

// Gauge is the state of the memory: what is stored, not what happened.
type Gauge struct {
	// Records counts the records of each tier, type and status.
	Records map[RecordKey]int
	// StaleByReason counts the records whose sources no longer match, by cause.
	StaleByReason map[string]int
	// CoreBytes is the size of the core the block carries.
	CoreBytes int
	// InboxOldest is how long the oldest proposal has waited.
	InboxOldest time.Duration
}

// StateSource is what a collector reads the gauges from. The memory implements
// it; this package does not import the memory, so the interface is declared
// here and the dependency stays one way.
type StateSource interface {
	Gauge(ctx context.Context) (Gauge, error)
}

// StateCollector keeps the gauge numbers current. It reads the source on a
// timer and on demand, and a scrape reads the cached snapshot: Prometheus never
// makes the memory touch the disk or the index.
type StateCollector struct {
	source StateSource
	rec    *PromRecorder
	every  time.Duration

	stop chan struct{}
	once sync.Once
}

// NewStateCollector returns a collector that refreshes the gauges of one
// recorder every interval. An interval of zero or less means no timer: the
// caller refreshes by hand.
func NewStateCollector(source StateSource, rec *PromRecorder, every time.Duration) *StateCollector {
	return &StateCollector{source: source, rec: rec, every: every, stop: make(chan struct{})}
}

// Start begins the refresh timer. It is safe to call twice; the second call
// does nothing.
// Start refreshes once and begins the timer. It is safe to call twice; the
// second call does nothing. Without the first refresh a scrape would wait for
// the first tick with empty gauges.
func (c *StateCollector) Start() {
	if c.every <= 0 {
		return
	}

	c.once.Do(func() {
		c.Refresh(context.Background())

		go c.loop()
	})
}

// Close stops the timer.
func (c *StateCollector) Close() {
	c.once.Do(func() {})
	select {
	case <-c.stop:
	default:
		close(c.stop)
	}
}

// Refresh reads the source now and hands the snapshot to the recorder. A source
// that fails leaves the previous snapshot in place: a scrape of a memory whose
// store is busy reports the last state it saw, not an error.
func (c *StateCollector) Refresh(ctx context.Context) {
	gauge, err := c.source.Gauge(ctx)
	if err != nil {
		return
	}

	c.rec.SetGauge(gauge)
}

func (c *StateCollector) loop() {
	ticker := time.NewTicker(c.every)
	defer ticker.Stop()

	for {
		select {
		case <-c.stop:
			return
		case <-ticker.C:
			c.Refresh(context.Background())
		}
	}
}

// sortedRecordKeys orders the cells of the records gauge, so two scrapes of an
// unchanged memory are byte for byte the same.
func sortedRecordKeys(in map[RecordKey]int) []RecordKey {
	out := make([]RecordKey, 0, len(in))
	for key := range in {
		out = append(out, key)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tier != out[j].Tier {
			return out[i].Tier < out[j].Tier
		}
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}

		return out[i].Status < out[j].Status
	})

	return out
}
