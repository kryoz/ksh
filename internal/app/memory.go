package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/memory/obs"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/tools"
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
type MemoryClient struct {
	Service *memory.Service

	memory *memoryService
}

// LoadMemoryClient builds the memory of one project for a CLI command. It
// reads the config the same way a project switch does, so a command and the
// agent never disagree about what the memory is. A project that never turned
// the memory on gets nil.
func LoadMemoryClient(root string) (*MemoryClient, error) {
	globalDir, projectDir := config.DefaultPaths(root)

	catalog, err := config.LoadCatalog(
		filepath.Join(globalDir, "models.json"),
		filepath.Join(projectDir, "models.json"),
	)
	if err != nil {
		return nil, err
	}

	cfg, err := config.LoadMemory(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	built, err := newMemoryService(root, cfg, catalog)
	if err != nil {
		return nil, err
	}
	if built == nil {
		return nil, nil
	}

	return &MemoryClient{Service: built.svc, memory: built}, nil
}

// Consolidate runs the consolidator over the inbox once.
func (c *MemoryClient) Consolidate(ctx context.Context) (memory.ConsolidationReport, error) {
	if c == nil || c.memory == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}

	return c.memory.Consolidate(ctx)
}

// Import drafts records from the pages of an LLM wiki once.
func (c *MemoryClient) Import(ctx context.Context, dir string) (memory.ImportReport, error) {
	if c == nil || c.memory == nil {
		return memory.ImportReport{}, errors.New("memory: в этом проекте память не включена")
	}

	return c.memory.Import(ctx, dir)
}

// Close releases the index of the memory.
func (c *MemoryClient) Close() error {
	if c == nil {
		return nil
	}

	return c.memory.close()
}

// LoadMemory builds the memory of one project for a client that only reads and
// writes records. Commands that run the consolidator open a MemoryClient.
func LoadMemory(root string) (*memory.Service, error) {
	client, err := LoadMemoryClient(root)
	if err != nil || client == nil {
		return nil, err
	}

	return client.Service, nil
}

// newMemoryService builds the memory of one project. A project that never
// turned it on gets nil: no tools, no injection, no directory created.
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
		if llmErr != nil {
			log.Printf("memory: %v", llmErr)
		}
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

	built := &memoryService{svc: service, exporter: export.exporter, llm: llm, llmErr: llmErr, catalog: catalog}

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
func (m *memoryService) tools() []tools.Tool {
	if m == nil {
		return nil
	}

	return []tools.Tool{
		tools.NewMemorySearch(memorySource{svc: m.svc}),
		tools.NewMemoryGet(memorySource{svc: m.svc}),
		tools.NewMemoryPropose(memorySource{svc: m.svc}),
	}
}

// BeforeTurn is the core.Memory of the project: the block a turn carries. A
// nil receiver is a project without a memory, and the run goes on without it.
func (m *memoryService) BeforeTurn(ctx context.Context, turnID, userMsg string) (string, error) {
	if m == nil {
		return "", nil
	}

	return m.svc.BeforeTurn(ctx, turnID, userMsg)
}

// Snapshot is the system prompt block of the session: the core, or the whole
// memory in the static_full mode. A nil receiver is a project without a
// memory, and the prompt carries nothing.
func (m *memoryService) Snapshot(ctx context.Context) string {
	if m == nil {
		return ""
	}
	note, err := m.svc.Snapshot(ctx)
	if err != nil {
		log.Printf("memory: building the session snapshot: %v", err)

		return ""
	}

	return note
}

// ContextShare hands the memory the size of the first request a turn built,
// so it can report the share its block took.
func (m *memoryService) ContextShare(turnID string, promptTokens int) {
	if m == nil {
		return
	}
}

// OnCompaction captures the knowledge a compaction folded away into the
// inbox, through the Gate and on the model the session runs on, and resets the
// injection state: the blocks the compaction folded are out of the context, so
// every record may come back under the topic the session turned to. The caller
// hands that model in llm; a model that did not resolve falls back to the small
// model of the project. A project without the memory, or without a capture
// model at all, only resets.
func (m *memoryService) OnCompaction(ctx context.Context, transcript, summary string, llm memory.LLM) error {
	if m == nil {
		return nil
	}
	m.svc.ResetSession()
	if m.llm == nil {
		return nil
	}
	if llm == nil {
		llm = m.llm
	}

	return m.svc.OnCompaction(ctx, llm, transcript, summary)
}

// OnSessionEnd reports what the session injected and starts the consolidator
// when the inbox holds enough records without an advice yet. The run goes to
// a goroutine of its own: the session being opened must not wait for a small
// model, and the memory of the project being left stays open until the run is
// done. Every outcome is a log line.
func (m *memoryService) OnSessionEnd(ctx context.Context) {
	if m == nil {
		return
	}
	// The session ends here even without a model: a project that never set
	// one still finishes a session, and the total it injected is still owed
	// to the metrics.
	m.svc.SessionEnd()

	if m.llm == nil {
		return
	}

	cfg := m.svc.Config()
	items, err := m.svc.Inbox(ctx)
	if err != nil {
		log.Printf("memory: consolidation at session end: %v", err)

		return
	}
	// A record that already carries an advice is waiting for the human, not
	// for the model: counting it would rerun the model on every session end.
	pending := 0
	for _, item := range items {
		if item.Suggestion == nil {
			pending++
		}
	}
	if pending < cfg.Consolidate.TriggerInboxSize {
		return
	}

	m.mu.Lock()
	m.background++
	m.mu.Unlock()

	go func() {
		defer func() {
			m.mu.Lock()
			m.background--
			closing := m.background == 0 && m.closeAfter
			m.closeAfter = false
			m.mu.Unlock()
			if closing {
				if err := m.close(); err != nil {
					log.Printf("memory: closing after a background consolidation: %v", err)
				}
			}
		}()

		runCtx, cancel := context.WithTimeout(ctx, cfg.Consolidate.Timeout)
		defer cancel()

		report, err := m.Consolidate(runCtx)
		if err != nil {
			log.Printf("memory: consolidation at session end: %v", err)

			return
		}
		log.Printf("memory: consolidation at session end: %d of %d records carry a suggestion",
			report.Suggested, report.Scanned)
	}()
}

// Consolidate runs the consolidator once, for a client that asked for it: the
// CLI command and the review action. It is a human's explicit run, so like the
// import it goes to the default model of the project when no small model is
// configured.
func (m *memoryService) Consolidate(ctx context.Context) (memory.ConsolidationReport, error) {
	if m == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}

	llm, err := m.runLLM()
	if err != nil {
		return memory.ConsolidationReport{}, err
	}

	return m.svc.Consolidate(ctx, llm)
}

// Import drafts records from the pages of an LLM wiki once, for a client that
// asked for it: the CLI command. It is a human's explicit run, so like the
// consolidator it goes to the default model of the project when no small
// model is configured.
func (m *memoryService) Import(ctx context.Context, dir string) (memory.ImportReport, error) {
	if m == nil {
		return memory.ImportReport{}, errors.New("memory: в этом проекте память не включена")
	}

	llm, err := m.runLLM()
	if err != nil {
		return memory.ImportReport{}, err
	}

	return m.svc.Import(ctx, llm, dir)
}

// runLLM resolves the small model of one explicit run: the model the project
// configured, and the default model of the catalog when none was. The
// automatic runs keep the key as their switch.
func (m *memoryService) runLLM() (memory.LLM, error) {
	if m.llm != nil {
		return m.llm, nil
	}
	if m.llmErr != nil {
		return nil, m.llmErr
	}
	if m.catalog != nil {
		if model, ok := m.catalog.Default(); ok {
			return llmForModel(model)
		}
	}

	return nil, errors.New("memory: модель не настроена: задайте memory.consolidate.model или default в models.json")
}

// Remember is the /remember command: one record written straight into the
// notes, through the same Gate a proposal goes through. A nil receiver is a
// project without a memory, and the command says so.
func (m *memoryService) Remember(ctx context.Context, text string) (json.RawMessage, error) {
	if m == nil {
		return nil, errors.New("memory: в этом проекте память не включена")
	}

	proposal, err := memory.ParseRememberLine(text)
	if err != nil {
		return nil, err
	}

	record, violations, err := m.svc.Remember(ctx, proposal)
	if err != nil {
		return nil, err
	}
	if len(violations) > 0 {
		return nil, fmt.Errorf("memory: запись отклонена:\n%s", renderViolations(violations))
	}

	return json.Marshal(map[string]any{
		"id":   record.ID,
		"path": memory.RecordPath(memory.TierNotes, record),
		"text": fmt.Sprintf("Записано: %s", record.ID),
	})
}

// Review is the review of the memory from a client: the inbox, the actions over
// one proposal, what a turn carried and the verdict of a user. The action is
// validated here, so a client cannot ask for an action the memory does not have.
func (m *memoryService) Review(ctx context.Context, params protocol.MemoryReviewParams) (json.RawMessage, error) {
	if m == nil {
		return nil, errors.New("memory: в этом проекте память не включена")
	}

	report, err := m.review(ctx, params)
	if err != nil {
		return nil, err
	}

	return json.Marshal(report)
}

// review runs one action of the review and renders its answer.
func (m *memoryService) review(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	switch params.Action {
	case "inbox":
		return m.reviewInbox(ctx)
	case "detail":
		return m.reviewDetail(ctx, params)
	case "promote":
		return m.reviewPromote(ctx, params)
	case "reject":
		return m.reviewReject(ctx, params)
	case "delete":
		return m.reviewDelete(ctx, params)
	case "confirm":
		return m.reviewConfirm(ctx, params)
	case "update":
		return m.reviewUpdate(ctx, params)
	case "supersede":
		return m.reviewSupersede(ctx, params)
	case "archive":
		return m.reviewArchive(ctx, params)
	case "unarchive":
		return m.reviewUnarchive(ctx, params)
	case "reindex":
		return m.reviewReindex(ctx)
	case "injection":
		return m.reviewInjection(params)
	case "feedback":
		return m.reviewFeedback(params)
	case "consolidate":
		return m.reviewConsolidate(ctx)
	case "stale":
		return m.reviewStale(ctx)
	case "search":
		return m.reviewSearch(ctx, params)
	case "stats":
		return m.reviewStats(ctx)
	}

	return protocol.MemoryReviewReport{}, fmt.Errorf("memory: неизвестное действие ревью %q", params.Action)
}

// reviewConsolidate runs the consolidator over the inbox and answers what it
// advised. The advice is advice: the report names the records, the human
// decides at the review.
func (m *memoryService) reviewConsolidate(ctx context.Context) (protocol.MemoryReviewReport, error) {
	report, err := m.Consolidate(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	out := protocol.MemoryReviewReport{
		Action: "consolidate",
		Count:  report.Suggested,
		Text: fmt.Sprintf("Консолидация: просмотрено %d, подсказок оставлено %d",
			report.Scanned, report.Suggested),
	}
	actions := make([]string, 0, len(report.ByAction))
	for action := range report.ByAction {
		actions = append(actions, action)
	}
	sort.Strings(actions)
	for _, action := range actions {
		out.Items = append(out.Items, protocol.MemoryReviewItem{
			ID:               action,
			SuggestionAction: fmt.Sprintf("%d", report.ByAction[action]),
		})
	}

	return out, nil
}

// reviewInbox lists the proposals that wait, oldest first, and the age of the
// oldest one: the number a status bar shows.
func (m *memoryService) reviewInbox(ctx context.Context) (protocol.MemoryReviewReport, error) {
	items, err := m.svc.Inbox(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	report := protocol.MemoryReviewReport{Action: "inbox", Count: len(items)}
	if len(items) > 0 {
		report.Oldest = memory.HumanAge(items[0].Age)
		report.Text = fmt.Sprintf("Входящих: %d, самая старая ждёт %s", report.Count, report.Oldest)
	} else {
		report.Text = "Входящих нет."
	}

	for _, item := range items {
		entry := protocol.MemoryReviewItem{
			ID:       item.Record.ID,
			Type:     string(item.Record.Type),
			Status:   string(item.Record.Status),
			Origin:   string(item.Record.Origin),
			Title:    item.Record.Title,
			Age:      memory.HumanAge(item.Age),
			UpdateOf: item.UpdateOf,
			Diff:     item.Diff,
		}
		if item.Suggestion != nil {
			entry.SuggestionAction = item.Suggestion.Action
			entry.SuggestionTarget = item.Suggestion.Target
			entry.SuggestionReason = item.Suggestion.Reason
		}
		report.Items = append(report.Items, entry)
	}

	return report, nil
}

// reviewDetail answers one record in full: the fields a list leaves out, so a
// review screen expands a record without reading its file. The record is read
// from any tier, so the notes browser and the inbox share the one action.
func (m *memoryService) reviewDetail(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	view, err := m.svc.Record(ctx, params.RecordID)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	record := view.Record
	item := protocol.MemoryReviewItem{
		ID:       record.ID,
		Type:     string(record.Type),
		Status:   string(record.Status),
		Origin:   string(record.Origin),
		Title:    record.Title,
		Age:      memory.HumanAge(time.Since(record.Updated)),
		UpdateOf: record.UpdateOf,
		Reason:   view.Stale,
		Detail:   memory.DetailFields(view),
		Editable: memory.EditableFields(record),
	}
	if record.Suggestion != nil {
		item.SuggestionAction = record.Suggestion.Action
		item.SuggestionTarget = record.Suggestion.Target
		item.SuggestionReason = record.Suggestion.Reason
	}

	return protocol.MemoryReviewReport{
		Action: "detail",
		Text:   record.Title,
		Count:  1,
		Items:  []protocol.MemoryReviewItem{item},
	}, nil
}

// reviewStale lists the records whose sources no longer match the disk. The
// check runs here, so a review screen sees the same list a `mem stale` prints.
func (m *memoryService) reviewStale(ctx context.Context) (protocol.MemoryReviewReport, error) {
	stale, err := m.svc.Stale(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	report := protocol.MemoryReviewReport{Action: "stale", Count: len(stale)}
	if len(stale) == 0 {
		report.Text = "Устаревших записей нет."

		return report, nil
	}

	report.Text = fmt.Sprintf("Устаревших записей: %d", report.Count)
	for _, item := range stale {
		report.Items = append(report.Items, protocol.MemoryReviewItem{
			ID:     item.Record.ID,
			Type:   string(item.Record.Type),
			Status: string(item.Record.Status),
			Origin: string(item.Record.Origin),
			Title:  item.Record.Title,
			Age:    memory.HumanAge(time.Since(item.Record.Updated)),
			Reason: item.Reason,
		})
	}

	return report, nil
}

// reviewPromote moves one proposal into the notes through the Gate.
func (m *memoryService) reviewPromote(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	record, violations, err := m.svc.Promote(ctx, params.RecordID, nil, params.ConfirmWeb)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	if len(violations) > 0 {
		return protocol.MemoryReviewReport{
			Action: "promote",
			Text:   "Запись отклонена:\n" + renderViolations(violations),
		}, nil
	}

	return protocol.MemoryReviewReport{
		Action: "promote",
		Text:   fmt.Sprintf("Принято: %s", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewSearch is the notes browser: the records a filter keeps, each with the
// reason its sources no longer match.
func (m *memoryService) reviewSearch(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	tier := memory.TierNotes
	if params.Tier == string(memory.TierArchive) {
		tier = memory.TierArchive
	} else if params.Tier != "" && params.Tier != string(memory.TierNotes) {
		return protocol.MemoryReviewReport{}, fmt.Errorf("memory: неизвестный уровень поиска %q", params.Tier)
	}
	filter := memory.Filter{Tier: tier, Type: memory.Type(params.Type), Status: memory.Status(params.Status)}

	hits, err := m.svc.Browse(ctx, params.Query, filter, 0)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	report := protocol.MemoryReviewReport{Action: "search"}
	for _, hit := range hits {
		if params.StaleOnly && hit.Stale == "" {
			continue
		}
		report.Items = append(report.Items, protocol.MemoryReviewItem{
			ID:     hit.Record.ID,
			Type:   string(hit.Record.Type),
			Status: string(hit.Record.Status),
			Origin: string(hit.Record.Origin),
			Title:  hit.Record.Title,
			Age:    memory.HumanAge(time.Since(hit.Record.Updated)),
			Reason: hit.Stale,
		})
	}

	report.Count = len(report.Items)
	if report.Count == 0 {
		report.Text = "Записей нет."
	} else {
		report.Text = fmt.Sprintf("Записей: %d", report.Count)
	}

	return report, nil
}

// reviewStats is the state screen: the same numbers an exporter would publish,
// rendered here so the screen does not depend on monitoring being up.
func (m *memoryService) reviewStats(ctx context.Context) (protocol.MemoryReviewReport, error) {
	state, err := m.svc.State(ctx)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	stats := state.Stats
	proposals := stats.ProposalsAccepted + stats.ProposalsRejected +
		stats.ProposalsDuplicate + stats.ProposalsRateLimited
	recalls := stats.RecallsHit + stats.RecallsEmpty + stats.RecallsTimeout + stats.RecallsError

	byType := map[string]int{}
	for recordType, count := range state.ByType {
		byType[string(recordType)] = count
	}
	byStatus := map[string]int{}
	for status, count := range state.ByStatus {
		byStatus[string(status)] = count
	}

	out := &protocol.MemoryStats{
		Notes:        state.Notes,
		Inbox:        state.Inbox,
		Archive:      state.Archive,
		ByType:       byType,
		ByStatus:     byStatus,
		Stale:        state.Stale,
		StaleShare:   memory.Share(state.Stale, state.Notes),
		CoreBytes:    state.CoreBytes,
		InboxOldest:  memory.HumanAge(state.InboxOldest),
		Proposals:    proposals,
		PromoteShare: memory.Share(stats.Reviews["promote"], stats.ProposalsAccepted),
		Recalls:      recalls,
		RecallAvg:    memory.Milliseconds(avg(stats.RecallDuration, recalls)),
		InjectedAvg:  memory.Tokens(avgFloat(stats.InjectedTokens, recalls)),
		Feedback:     stats.Feedback,
		Reviews:      stats.Reviews,
		Violations:   stats.Violations,
	}

	text := fmt.Sprintf("Записей: %d, в архиве: %d, устаревших: %s",
		state.Notes, state.Archive, out.StaleShare)

	return protocol.MemoryReviewReport{Action: "stats", Text: text, Count: state.Notes, Stats: out}, nil
}

// avg is the mean of a total over a count, zero when there is nothing to average.
func avg(total time.Duration, count int) time.Duration {
	if count == 0 {
		return 0
	}

	return total / time.Duration(count)
}

// avgFloat is the mean of a total over a count, zero when there is nothing to
// average. It exists for the totals that are not durations.
func avgFloat(total int, count int) float64 {
	if count == 0 {
		return 0
	}

	return float64(total) / float64(count)
}

// reviewReject removes one proposal from the inbox.
func (m *memoryService) reviewReject(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	reason := params.Reason
	if reason == "" {
		reason = "без причины"
	}
	if err := m.svc.Reject(ctx, params.RecordID, reason); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "reject",
		Text:   fmt.Sprintf("Отклонено: %s", params.RecordID),
	}, nil
}

// reviewDelete forgets one approved record. The action destroys a record, so it
// travels only with an explicit confirmation from the client: a page that shows a
// button is not yet a decision of the human who clicked it.
func (m *memoryService) reviewDelete(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if !params.ConfirmWeb {
		return protocol.MemoryReviewReport{}, errors.New("memory: удаление записи требует подтверждения")
	}
	if err := m.svc.Delete(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "delete",
		Text:   fmt.Sprintf("Удалено: %s", params.RecordID),
	}, nil
}

// reviewConfirm is the answer a human gives to a stale record: the code was read
// and the record still says what the code says, so the source hashes move to
// what the disk holds and the mark goes away at its cause.
func (m *memoryService) reviewConfirm(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	record, err := m.svc.Confirm(ctx, params.RecordID)
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "confirm",
		Text:   fmt.Sprintf("Подтверждено: %s, хеши источников обновлены", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewUpdate is the rewrite of a record: the fields the form sent go over the
// record as it stands, through the Gate. An empty form is refused: a save that
// changes nothing is a click the human did not mean.
func (m *memoryService) reviewUpdate(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if len(params.Edits) == 0 {
		return protocol.MemoryReviewReport{}, errors.New("memory: переписать нечего: форма пуста")
	}

	record, violations, err := m.svc.Rewrite(ctx, params.RecordID, memory.Edits{
		Title:  params.Edits["title"],
		Claim:  params.Edits["claim"],
		Why:    params.Edits["why"],
		Impact: params.Edits["impact"],
		Body:   params.Edits["body"],
	})
	if err != nil {
		return protocol.MemoryReviewReport{}, err
	}
	if len(violations) > 0 {
		return protocol.MemoryReviewReport{
			Action: "update",
			Text:   "Запись отклонена:\n" + renderViolations(violations),
		}, nil
	}

	return protocol.MemoryReviewReport{
		Action: "update",
		Text:   fmt.Sprintf("Записано: %s", record.ID),
		Items:  []protocol.MemoryReviewItem{{ID: record.ID, Type: string(record.Type)}},
	}, nil
}

// reviewSupersede marks one record as replaced by another: the memory keeps the
// old text and says why the agent must not act on it.
func (m *memoryService) reviewSupersede(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if params.Target == "" {
		return protocol.MemoryReviewReport{}, errors.New("memory: укажите id записи, которая заменяет эту")
	}
	if err := m.svc.Supersede(ctx, params.RecordID, params.Target); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "supersede",
		Text:   fmt.Sprintf("Помечено устаревшим: %s, заменена на %s", params.RecordID, params.Target),
	}, nil
}

// reviewArchive moves one record out of the recall. It is the reversible door,
// so it asks for no confirmation the way a delete does.
func (m *memoryService) reviewArchive(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Archive(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "archive",
		Text:   fmt.Sprintf("В архив: %s", params.RecordID),
	}, nil
}

// reviewUnarchive brings one record back from the archive into the notes. The
// record re-enters the index with it, so no reindex follows.
func (m *memoryService) reviewUnarchive(ctx context.Context, params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Unarchive(ctx, params.RecordID); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "unarchive",
		Text:   fmt.Sprintf("Из архива: %s", params.RecordID),
	}, nil
}

// reviewReindex rebuilds the search index from the record files: the same
// recovery the CLI reindex runs, for a client that works in the GUI.
func (m *memoryService) reviewReindex(ctx context.Context) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Reindex(ctx); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "reindex",
		Text:   "Индекс пересобран.",
	}, nil
}

// reviewInjection answers what one turn carried of the memory.
func (m *memoryService) reviewInjection(params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	injected := m.svc.Injection(params.TurnID)

	report := protocol.MemoryReviewReport{Action: "injection", Count: len(injected)}
	if len(injected) == 0 {
		report.Text = "Этот ход не нёс записей памяти."

		return report, nil
	}

	report.Text = fmt.Sprintf("Ход нёс %d записей памяти.", len(injected))
	for _, record := range injected {
		item := protocol.MemoryReviewItem{
			ID:    record.ID,
			Title: record.Title,
		}
		if record.Stale != "" {
			item.Status = "possibly stale: " + record.Stale
		}
		report.Items = append(report.Items, item)
	}

	return report, nil
}

// reviewFeedback records a verdict of a user over what a turn injected.
func (m *memoryService) reviewFeedback(params protocol.MemoryReviewParams) (protocol.MemoryReviewReport, error) {
	if err := m.svc.Feedback(params.TurnID, params.RecordID, params.Verdict); err != nil {
		return protocol.MemoryReviewReport{}, err
	}

	return protocol.MemoryReviewReport{
		Action: "feedback",
		Text:   fmt.Sprintf("Оценка принята: %s", params.Verdict),
	}, nil
}

// renderViolations writes the refusals of the Gate as one line per field.
func renderViolations(violations []memory.Violation) string {
	var out strings.Builder

	for _, violation := range violations {
		fmt.Fprintf(&out, "- %s: %s\n", violation.Field, violation.Message)
	}

	return strings.TrimRight(out.String(), "\n")
}

// memorySource is the memory service seen by the tools: the shapes they speak,
// built here so the memory package never imports the tool package.
type memorySource struct {
	svc *memory.Service
}

// Search implements tools.MemorySource.
func (s memorySource) Search(ctx context.Context, query string, limit int) ([]tools.MemoryHit, error) {
	hits, err := s.svc.Search(ctx, query, memory.Filter{})
	if err != nil {
		return nil, err
	}
	// A limit the model asked for narrows the budget the memory configured; it
	// never widens it. A limit of zero is the model leaving the choice to the
	// memory, which is what the schema tells it to do.
	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}

	out := make([]tools.MemoryHit, 0, len(hits))
	for _, hit := range hits {
		out = append(out, tools.MemoryHit{
			ID:    hit.Record.ID,
			Title: hit.Record.Title,
			Type:  string(hit.Record.Type),
			Stale: hit.Stale,
			Path:  hit.Record.RelPath(),
		})
	}

	return out, nil
}

// Get implements tools.MemorySource.
func (s memorySource) Get(ctx context.Context, id string) (tools.MemoryRecord, error) {
	view, err := s.svc.Record(ctx, id)
	if err != nil {
		if errors.Is(err, memory.ErrNotFound) {
			return tools.MemoryRecord{}, fmt.Errorf("memory: запись %s не найдена", id)
		}

		return tools.MemoryRecord{}, err
	}

	record := view.Record
	sources := make([]string, 0, len(record.Sources))
	for _, source := range record.Sources {
		sources = append(sources, source.Path)
	}

	return tools.MemoryRecord{
		ID:        record.ID,
		Title:     record.Title,
		Claim:     record.Claim,
		Why:       record.Why,
		Impact:    record.Impact,
		Type:      string(record.Type),
		Status:    string(record.Status),
		Origin:    string(record.Origin),
		Body:      record.Body,
		Path:      view.Path,
		Stale:     view.Stale,
		Sources:   sources,
		Witnesses: record.Witnesses(),
	}, nil
}

// Used implements tools.MemorySource.
func (s memorySource) Used(via string) {
	s.svc.Used(via)
}

// Propose implements tools.MemorySource.
func (s memorySource) Propose(ctx context.Context, p tools.MemoryProposal) ([]tools.MemoryViolation, error) {
	violations, err := s.svc.Propose(ctx, "tool", memory.Proposal{
		Type:    memory.Type(p.Type),
		Key:     p.Key,
		Title:   p.Title,
		Claim:   p.Claim,
		Why:     p.Why,
		Impact:  p.Impact,
		Problem: p.Problem,
		Outcome: p.Outcome,
		Body:    p.Body,
		Origin:  memory.OriginAgent,
		Sources: sourcePaths(p.Sources),
	})
	if err != nil {
		return nil, err
	}

	out := make([]tools.MemoryViolation, 0, len(violations))
	for _, violation := range violations {
		out = append(out, tools.MemoryViolation{
			Field:   violation.Field,
			Rule:    violation.Rule,
			Message: violation.Message,
		})
	}

	return out, nil
}

// sourcePaths turns the paths a model named into the sources of a record. The
// hash is filled in by the memory: a source is a claim about a file as it is
// now, and a model cannot state it.
func sourcePaths(paths []string) []memory.Source {
	if len(paths) == 0 {
		return nil
	}

	out := make([]memory.Source, 0, len(paths))
	for _, path := range paths {
		out = append(out, memory.Source{Path: path})
	}

	return out
}
