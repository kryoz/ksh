package obs

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// metricsPath is the only path the exporter serves.
const metricsPath = "/metrics"

// textfileName is the file the textfile collector of node_exporter reads.
const textfileName = "agentmem.prom"

// Exporter publishes the numbers of a recorder: over HTTP on a loopback address
// and, when a directory is named, into a textfile for the collector of
// node_exporter. A GUI process does not live long enough to be scraped, so the
// textfile is the export that survives it.
type Exporter struct {
	rec      *PromRecorder
	listen   string
	textfile string
	// interval is how often the textfile is rewritten. The endpoint always
	// serves the current numbers; the file is the export of a process that is
	// not always alive.
	interval time.Duration

	server  *http.Server
	stopped chan struct{}
	once    sync.Once

	mu     sync.Mutex
	closed bool
}

// NewExporter returns an exporter of one recorder. An empty listen address
// turns the HTTP endpoint off; an empty textfile path turns the file off.
func NewExporter(rec *PromRecorder, listen, textfile string) *Exporter {
	return &Exporter{rec: rec, listen: listen, textfile: textfile, stopped: make(chan struct{})}
}

// WithInterval sets how often the textfile is rewritten. Zero or less means the
// file is written at start and at close only.
func (e *Exporter) WithInterval(interval time.Duration) *Exporter {
	e.interval = interval

	return e
}

// Start serves the endpoint, writes the first textfile and, when an interval is
// set, rewrites the textfile on a timer. It returns at once.
func (e *Exporter) Start() error {
	if e.textfile != "" {
		if err := e.writeTextfile(); err != nil {
			return err
		}
		if e.interval > 0 {
			go e.loop()
		}
	}

	if e.listen == "" {
		return nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc(metricsPath, e.handle)

	e.server = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
	}

	listener, err := net.Listen("tcp", e.listen)
	if err != nil {
		return fmt.Errorf("obs: listening on %s: %w", e.listen, err)
	}

	go func() {
		_ = e.server.Serve(listener)
	}()

	return nil
}

// Close stops the endpoint and writes the last textfile: a process that is
// leaving has to leave its numbers behind, or the rate of the next run starts
// from a hole.
func (e *Exporter) Close() error {
	e.mu.Lock()
	if e.closed {
		e.mu.Unlock()

		return nil
	}
	e.closed = true
	e.mu.Unlock()

	e.once.Do(func() {})
	select {
	case <-e.stopped:
	default:
		close(e.stopped)
	}

	if e.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = e.server.Shutdown(ctx)
	}
	if e.textfile != "" {
		return e.writeTextfile()
	}

	return nil
}

// handle serves the exposition. It reads the recorder only: the gauges are the
// cached snapshot a collector refreshes, so a scrape never makes the memory
// touch the store or the index.
func (e *Exporter) handle(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")

	if err := e.rec.Write(w); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	}
}

// loop rewrites the textfile on a timer, the export of a process nobody
// scrapes between its runs.
func (e *Exporter) loop() {
	ticker := time.NewTicker(e.interval)
	defer ticker.Stop()

	for {
		select {
		case <-e.stopped:
			return
		case <-ticker.C:
			_ = e.writeTextfile()
		}
	}
}

// writeTextfile writes the exposition atomically: a collector that reads a half
// written file reports a memory that does not exist.
func (e *Exporter) writeTextfile() error {
	// The path may name the directory or the file itself; both mean the same.
	dir := e.textfile
	if filepath.Base(dir) == textfileName {
		dir = filepath.Dir(dir)
	}

	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("obs: creating %s: %w", dir, err)
	}

	temp, err := os.CreateTemp(dir, textfileName+".*")
	if err != nil {
		return fmt.Errorf("obs: creating the textfile: %w", err)
	}
	name := temp.Name()

	if err := e.rec.Write(temp); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)

		return fmt.Errorf("obs: writing the textfile: %w", err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("obs: closing the textfile: %w", err)
	}

	target := filepath.Join(dir, textfileName)
	if err := os.Rename(name, target); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("obs: moving the textfile into place: %w", err)
	}

	return nil
}
