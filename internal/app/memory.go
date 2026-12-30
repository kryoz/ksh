package app

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"sync"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/memory/obs"
)

type memoryService struct {
	svc       *memory.Service
	exporter  *obs.Exporter
	collector *obs.StateCollector
	// llm is the small model the consolidator and the compaction capture run
	// on, nil when no model is configured or none resolves. The difference is
	// a state the caller reads: llmErr is set when a model was configured and
	// did not resolve.
	llm    memory.LLM
	llmErr error
	// catalog resolves the fallback of the explicit runs: with no small
	// model configured, consolidate and import go to the default model.
	catalog *config.Catalog
	// sessionsDir is where the project's session databases live: a session_ref
	// is resolved against it when a proposal is written.
	sessionsDir string
	// mu guards the lifecycle of a background consolidation: close waits for
	// none, so a run in flight closes the memory itself when it is done.
	mu         sync.Mutex
	background int
	closeAfter bool
	// forwardCancel stops the goroutine that forwards inbox arrivals to the
	// agent, nil until wire starts it.
	forwardCancel context.CancelFunc
}

// MemoryClient is the memory a client that is not the agent works through:
// the service and the consolidator above it. The CLI review commands use it.

func newMemoryService(root string, cfg memory.Config, catalog *config.Catalog) (*memoryService, error) {
	if !cfg.Enabled {
		return nil, nil
	}

	dir := cfg.Root
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}

	store := memory.NewFileStore(dir)
	index, err := memory.NewIndex(dir)
	if err != nil {
		return nil, err
	}

	gate := memory.NewGate(cfg.Gate, root)
	export := newMemoryExport(cfg, root)

	// A model that does not resolve is an error of the run that needs it and
	// not of the memory itself: the tools, the injection and the review keep
	// working, and the run reports the reason when it is asked for.
	var llm memory.LLM
	var llmErr error
	if cfg.Consolidate.Model != "" {
		if catalog == nil {
			llmErr = fmt.Errorf("memory: модель консолидатора задана, но каталог моделей не загружен")
		} else {
			llm, llmErr = newSmallLLM(catalog, cfg.Consolidate.Model)
		}
	} else if catalog != nil {
		// No small model configured: the main model of the catalog runs
		// every consolidation, automatic ones included.
		if model, ok := catalog.Default(); ok {
			llm, llmErr = llmForModel(model)
		}
	}
	if llmErr != nil {
		log.Printf("memory: %v", llmErr)
	}

	service := memory.NewService(cfg, store, index, gate, export.recorder, root)

	// The hybrid search turns on with the project's config: the endpoint is a
	// local service, and a project that never named one searches by the terms
	// alone.
	if cfg.Embeddings.Enabled {
		embedder, err := memory.NewHTTPEmbedder(cfg.Embeddings)
		if err != nil {
			_ = service.Close()

			return nil, err
		}
		if err := service.SetEmbedder(embedder); err != nil {
			_ = service.Close()

			return nil, err
		}
	}
	globalDir, _ := config.DefaultPaths(root)
	built := &memoryService{svc: service, exporter: export.exporter, llm: llm, llmErr: llmErr, catalog: catalog, sessionsDir: sessionsDir(globalDir)}
	// The collector reads the state of the memory, so it is wired once the
	// memory exists: a scrape reads the cached snapshot and never the disk.
	if export.prom != nil {
		collector := obs.NewStateCollector(service, export.prom, cfg.Metrics.GaugeRefresh)
		collector.Start()
		export.exporter.WithInterval(cfg.Metrics.GaugeRefresh)

		if err := export.exporter.Start(); err != nil {
			collector.Close()
			_ = service.Close()

			return nil, err
		}
		built.collector = collector
	}

	// The index is derived: a file that was deleted or written by another
	// analyzer is rebuilt here, so no client has to ask for it.
	if index.NeedsRebuild() {
		if err := service.Reindex(context.Background()); err != nil {
			_ = service.Close()

			return nil, err
		}
	}

	return built, nil
}

// close releases the index of the memory.
func (m *memoryService) close() error {
	if m == nil {
		return nil
	}
	// The forwarding goroutine belongs to this project build: it stops here
	// even when a background consolidation defers the index close below.
	m.mu.Lock()
	if m.forwardCancel != nil {
		m.forwardCancel()
		m.forwardCancel = nil
	}
	m.mu.Unlock()

	// A consolidation in flight reads the index; the run closes the memory
	// itself, and this call only leaves the request with it.
	m.mu.Lock()
	if m.background > 0 {
		m.closeAfter = true
		m.mu.Unlock()

		return nil
	}
	m.mu.Unlock()

	if m.collector != nil {
		m.collector.Close()
	}

	if m.exporter != nil {
		if err := m.exporter.Close(); err != nil {
			return err
		}
	}

	return m.svc.Close()
}

// forwardMemoryInbox starts the goroutine that forwards inbox arrivals to the
// agent, so a client learns of a new proposal from the event stream instead
// of a reload. The bus publishes without blocking, so the tool that wrote the
// proposal never waits on a client; only this goroutine waits on the agent.
// A second call keeps the first goroutine: wire runs once per project build.
func (m *memoryService) forwardMemoryInbox(agent *core.Agent) {
	if m == nil || m.svc == nil || agent == nil {
		return
	}
	m.mu.Lock()
	if m.forwardCancel != nil {
		m.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.forwardCancel = cancel
	m.mu.Unlock()
	go func() {
		stream := m.svc.Subscribe(ctx)
		for {
			select {
			case <-ctx.Done():
				return
			case event, ok := <-stream:
				if !ok {
					return
				}
				if event.Kind != memory.EventProposalAdded {
					continue
				}
				agent.AnnounceMemoryInbox(ctx, event.Records)
			}
		}
	}()
}

// memoryExport is what a project's monitoring asks for: the recorder the memory
// reports through, and the exporter that publishes it when the project turned
// it on.
type memoryExport struct {
	recorder obs.Recorder
	prom     *obs.PromRecorder
	exporter *obs.Exporter
}

// newMemoryExport builds the recorder of the memory and, when the project asked
// for monitoring, the exporter that publishes it. A project that never mentioned
// metrics carries no endpoint and writes no file: the memory works and reports
// nothing.
func newMemoryExport(cfg memory.Config, root string) memoryExport {
	if !cfg.Metrics.Enabled {
		return memoryExport{recorder: obs.NewCounters()}
	}

	label := cfg.Metrics.ProjectLabel
	if label == "" || label == "auto" {
		label = filepath.Base(root)
	}

	prom := obs.NewPromRecorder(label)

	return memoryExport{
		recorder: prom,
		prom:     prom,
		exporter: obs.NewExporter(prom, cfg.Metrics.Listen, cfg.Metrics.TextfilePath),
	}
}

// tools returns the model-facing tools of the memory.
