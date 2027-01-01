package memory

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// Service is the one layer every client of the memory goes through: the tools
// of the model, the hook that fills a turn, and whatever a review screen turns
// out to be. The behaviour of the Gate, the metrics and the events are the same
// from every interface, because they live here and nowhere else.
// injectionHistory is how many turns the memory remembers what they carried. A
// session is long and the memory is not a log: the panel of a turn reads the
// turn that just happened, not every turn of the week.
const injectionHistory = 32

// browseLimit is how many records a screen that named no limit reads from the
// index: the whole notes tier would be a listing, and a listing is not a search.
const browseLimit = 200

// The outcomes one proposal may end with; they are the metric labels of the
// write path too.
const (
	outcomeAccepted     = "accepted"
	outcomeDuplicate    = "duplicate"
	outcomeGateRejected = "gate_rejected"
	outcomeRateLimited  = "rate_limited"
)

// Channels of automatic captures and bulk imports: they always wait for a
// human in the inbox, even when the project writes proposals directly.
const (
	channelImport     = "import"
	channelCompaction = "compaction"
	channelResearch   = "research"
)

type Service struct {
	cfg   Config
	store Store
	index Index
	gate  Gate
	stale *Checker
	// root is the project root the memory belongs to: the sources a record
	// names are relative to it, and the wiki import walks inside it.
	root string
	// embedder is the semantic half of the search, nil until a project turns
	// the embeddings on.
	embedder Embedder
	rec      obs.Recorder
	bus      *Bus

	// mu guards the counters a session keeps: the proposal budget, the
	// injections of the last turns and the delta state - what the session has
	// already seen, what it spent and whether a compaction reset it.
	mu            sync.Mutex
	proposals     int
	consolidating bool
	injected      map[string]*turnInjection
	order         []string
	reportedStale []string
	// seen is the records the session already carries in its context, with
	// the stale reason the injected line carried: a record that is there is
	// never injected again, unless its mark changed - that is new
	// information the model has to see.
	seen map[string]string
	// snapshot is the system prompt block of the session, built once.
	snapshot    string
	snapshotSet bool
	// sessionTokens is what the session injected so far, against the
	// session budget; injectedAny marks the first injection, compacted a
	// reset a compaction made.
	sessionTokens int
	injectedAny   bool
	compacted     bool
}

// turnInjection is what one turn carried and how it was counted: the records,
// the reason the injection happened, and the size that waits for the request
// size before the share metric is written.
type turnInjection struct {
	records  []InjectedRecord
	reason   string
	tokens   int
	reported bool
}

// NewService builds the memory of one project. The index is derived: when it
// was written by another analyzer, or when it is missing, it is rebuilt from
// the record files here, so a client never has to ask.
func NewService(cfg Config, store Store, index Index, gate Gate, rec obs.Recorder, root string) *Service {
	if rec == nil {
		rec = obs.NopRecorder{}
	}
	if gate == nil {
		gate = NewGate(cfg.Gate, "")
	}

	return &Service{
		cfg:      cfg,
		store:    store,
		index:    index,
		gate:     gate,
		stale:    NewChecker(root, index),
		root:     root,
		rec:      rec,
		bus:      NewBus(),
		injected: map[string]*turnInjection{},
		seen:     map[string]string{},
	}
}

// Config returns the configuration of the memory.
func (s *Service) Config() Config {
	return s.cfg
}

// Search returns the records that match a query, best first. Each hit carries
// the current stale mark, checked against the disk the way a recall checks it.
func (s *Service) Search(ctx context.Context, q string, f Filter) ([]Hit, error) {
	if f.Tier == "" {
		f.Tier = TierNotes
	}
	hits, err := s.index.Search(ctx, q, f, s.cfg.Recall.MaxHits)
	if err != nil {
		return nil, err
	}
	// The static_full mode has no per-turn recall, so the tool is the only
	// path that refreshes a mark mid-session.
	_ = s.stale.CheckHits(ctx, hits)

	return hits, nil
}

// Browse returns the notes a screen shows: every record that matches the filter
// when the query is empty, the matches of the query otherwise. Each hit carries
// the reason its sources no longer match, checked against the disk the way a
// recall checks it, so a browser and a turn never disagree about what is stale.
func (s *Service) Browse(ctx context.Context, q string, f Filter, limit int) ([]Hit, error) {
	if f.Tier == "" {
		f.Tier = TierNotes
	}

	var hits []Hit

	if strings.TrimSpace(q) == "" {
		records, err := s.store.List(f)
		if err != nil {
			return nil, err
		}
		for _, record := range records {
			if !matches(record, f) {
				continue
			}
			hits = append(hits, Hit{Record: record})
		}
	} else if f.Tier == TierArchive {
		// The index holds the notes tier only, so a query over the archive is
		// answered from the files: a substring of the identifier, the title
		// or the claim.
		records, err := s.store.List(f)
		if err != nil {
			return nil, err
		}
		needle := strings.ToLower(strings.TrimSpace(q))
		for _, record := range records {
			if !matches(record, f) {
				continue
			}
			if strings.Contains(strings.ToLower(record.ID), needle) ||
				strings.Contains(strings.ToLower(record.Title), needle) ||
				strings.Contains(strings.ToLower(record.Claim), needle) {
				hits = append(hits, Hit{Record: record})
			}
		}
	} else {
		var err error

		// A search needs a finite limit; a screen that asked for everything
		// gets the whole browse window and not an empty answer.
		if limit <= 0 {
			limit = browseLimit
		}
		hits, err = s.index.Search(ctx, q, f, limit)
		if err != nil {
			return nil, err
		}
	}

	// A check that fails costs the screen its marks and not its list.
	_ = s.stale.CheckHits(ctx, hits)

	if limit > 0 && len(hits) > limit {
		hits = hits[:limit]
	}

	return hits, nil
}

// RecordView is one record as a client shows it: the file it lives in and the
// reason its sources no longer match.
type RecordView struct {
	Record Record
	// Path is the file the record lives in, relative to the memory root.
	Path string
	// Stale names why the sources no longer match, "" while they do.
	Stale string
}

// Record returns one record. The file is the source of truth: the index is
// read for what only it knows, the stale reason.
func (s *Service) Record(ctx context.Context, id string) (RecordView, error) {
	record, err := s.store.Get(id)
	if err != nil {
		return RecordView{}, err
	}

	tier, err := s.store.Tier(id)
	if err != nil {
		return RecordView{}, err
	}
	view := RecordView{Record: record, Path: RecordPath(tier, record)}

	reason, err := s.index.Stale(ctx, id)
	if err != nil {
		return RecordView{}, err
	}
	view.Stale = reason

	return view, nil
}

// SetEmbedder turns the hybrid search on. The index learns the embedder
// first: a set of vectors made by another model is dropped there, and the
// reindex that follows fills the set of this one.
func (s *Service) SetEmbedder(e Embedder) error {
	s.embedder = e

	return s.index.SetEmbedder(e)
}

// Reindex rebuilds the index from the record files. It is the recovery of a
// memory whose index was deleted or written by another analyzer.
func (s *Service) Reindex(ctx context.Context) error {
	records, err := s.store.List(Filter{Tier: TierNotes})
	if err != nil {
		return err
	}
	if err := s.index.Rebuild(ctx, records); err != nil {
		return err
	}
	// The vectors are derived too: a rebuilt index searches by the terms
	// alone until this fill is done.
	if err := s.fillVectors(ctx, records); err != nil {
		return err
	}

	s.bus.publish(Event{Kind: EventRecordChanged})
	// An exporter publishes when the index was rebuilt; a recorder without the
	// method keeps no such number.
	if reporter, ok := s.rec.(interface{ Reindexed(time.Time) }); ok {
		reporter.Reindexed(time.Now())
	}

	return nil
}

// StaleRecord is one record whose sources no longer match the disk.
type StaleRecord struct {
	Record Record
	// Reason names the cause: a source is gone or a source changed.
	Reason string
}

// Stale checks every active note against the disk and returns the records that
// no longer match, oldest updated first. This is the review list: the human
// decides whether to refresh the hash, rewrite the record or retire it.
func (s *Service) Stale(ctx context.Context) ([]StaleRecord, error) {
	records, err := s.store.List(Filter{Tier: TierNotes, Status: StatusActive})
	if err != nil {
		return nil, err
	}

	reasons, err := s.stale.Check(ctx, records)
	if err != nil {
		return nil, err
	}
	if err := s.applyMoves(ctx, records, reasons); err != nil {
		return nil, err
	}

	out := make([]StaleRecord, 0, len(reasons))
	for _, record := range records {
		if reason, marked := reasons[record.ID]; marked {
			out = append(out, StaleRecord{Record: record, Reason: reason})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Record.Updated.Equal(out[j].Record.Updated) {
			return out[i].Record.ID < out[j].Record.ID
		}

		return out[i].Record.Updated.Before(out[j].Record.Updated)
	})
	// The event names what changed: a review that runs twice a minute must not
	// publish the same list twice a minute.
	ids := make([]string, 0, len(out))
	for _, stale := range out {
		ids = append(ids, stale.Record.ID)
	}
	sort.Strings(ids)

	s.mu.Lock()
	changed := !slices.Equal(ids, s.reportedStale)
	if changed {
		s.reportedStale = ids
	}
	s.mu.Unlock()

	if changed && len(ids) > 0 {
		s.bus.publish(Event{Kind: EventStaleDetected, Records: ids})
	}

	return out, nil
}

// applyMoves rewrites the path of a source the commit history moved: a record
// that carries the blob of its content finds its source by that hash alone,
// and a move is not a reason to ask a human. Only the review list applies it,
// never a recall. The reasons map carries the marks the check just made, and a
// rewritten record loses its mark here and at the next check.
func (s *Service) applyMoves(ctx context.Context, records []Record, reasons map[string]string) error {
	if len(reasons) == 0 {
		return nil
	}

	byID := make(map[string]Record, len(records))
	for _, record := range records {
		byID[record.ID] = record
	}

	for id, reason := range reasons {
		if StaleClass(reason) != StaleSourceMissing {
			continue
		}
		record := byID[id]
		tier, err := s.store.Tier(id)
		if err != nil {
			return err
		}

		moved := false
		for index, source := range record.Sources {
			to, ok, err := s.stale.Move(ctx, source)
			if err != nil {
				return err
			}
			if !ok {
				continue
			}
			resolved, err := resolveSource(s.root, to)
			if err != nil {
				continue
			}
			if _, err := os.Stat(resolved); err != nil {
				continue
			}
			hash, err := HashFile(resolved)
			if err != nil {
				return err
			}

			record.Sources[index] = Source{Path: to, Hash: hash, Blob: source.Blob}
			moved = true
		}
		if !moved {
			continue
		}

		if err := s.store.Put(tier, record); err != nil {
			return err
		}
		if tier == TierNotes {
			if err := s.index.Upsert(ctx, record); err != nil {
				return err
			}
		}
		// The check marked the record before the move was known: the mark
		// dies with the rewrite, not with the next check.
		if err := s.index.SetMarks(ctx, map[string]string{id: ""}); err != nil {
			return err
		}
		delete(reasons, id)
		fmt.Fprintf(os.Stderr, "memory: source of %s moved, the record follows it\n", id)
		s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})
	}

	return nil
}

// State is the snapshot of the memory
// done with it. A review screen and an exporter read the same numbers, so the
// GUI does not depend on monitoring being up.
type State struct {
	// Notes, Inbox and Archive count the records of each tier.
	Notes    int
	Inbox    int
	Archive  int
	ByType   map[Type]int
	ByStatus map[Status]int
	// Records counts the records of each tier, type and status: the cells an
	// exporter publishes as one gauge.
	Records map[obs.RecordKey]int
	// Stale is how many indexed records carry a mark, and StaleByReason is how
	// many of them for each cause.
	Stale         int
	StaleByReason map[string]int
	// CoreBytes is the size of the core file the block carries.
	CoreBytes int
	// InboxOldest is how long the oldest proposal has waited.
	InboxOldest time.Duration
	// Stats is what the session counted.
	Stats obs.Stats
}

// State reads the snapshot of the memory. It is a read of the store and one
// count of the index: a screen may ask as often as it likes.
func (s *Service) State(ctx context.Context) (State, error) {
	state := State{
		ByType:   map[Type]int{},
		ByStatus: map[Status]int{},
		Records:  map[obs.RecordKey]int{},
		Stats:    s.Stats(),
	}

	tiers := []struct {
		tier Tier
		into *int
	}{
		{TierNotes, &state.Notes},
		{TierInbox, &state.Inbox},
		{TierArchive, &state.Archive},
	}
	for _, tier := range tiers {
		records, err := s.store.List(Filter{Tier: tier.tier})
		if err != nil {
			return State{}, err
		}
		*tier.into = len(records)
		for _, record := range records {
			state.ByType[record.Type]++
			state.ByStatus[record.Status]++
			state.Records[obs.RecordKey{
				Tier:   string(tier.tier),
				Type:   string(record.Type),
				Status: string(record.Status),
			}]++
		}
	}

	stale, err := s.index.StaleCounts(ctx)
	if err != nil {
		return State{}, err
	}
	for _, count := range stale {
		state.Stale += count
	}
	// A mark names its sources, a stat groups by the class before the colon:
	// one changed file must not open its own bucket in the numbers.
	state.StaleByReason = map[string]int{}
	for reason, count := range stale {
		state.StaleByReason[StaleClass(reason)] += count
	}

	if core, err := s.store.Core(); err == nil {
		state.CoreBytes = len(core)
	}
	if items, err := s.Inbox(ctx); err == nil && len(items) > 0 {
		state.InboxOldest = items[0].Age
	}

	return state, nil
}

// Gauge implements obs.StateSource: the state as an exporter publishes it. The
// memory does not import the exporter, so the shape is the one obs declares.
func (s *Service) Gauge(ctx context.Context) (obs.Gauge, error) {
	state, err := s.State(ctx)
	if err != nil {
		return obs.Gauge{}, err
	}

	return obs.Gauge{
		Records:       state.Records,
		StaleByReason: state.StaleByReason,
		CoreBytes:     state.CoreBytes,
		InboxOldest:   state.InboxOldest,
	}, nil
}

// Subscribe returns the stream of events of the memory.
func (s *Service) Subscribe(ctx context.Context) <-chan Event {
	return s.bus.Subscribe(ctx)
}

// Stats returns the numbers the memory keeps about itself. A recorder that
// keeps none reports none: the memory works without monitoring.
func (s *Service) Stats() obs.Stats {
	source, ok := s.rec.(obs.StatsSource)
	if !ok {
		return obs.Stats{}
	}

	return source.Stats()
}

// Used reports that a record reached the model: through memory_get or by being
// cited. It is the only measure of whether the memory is worth its bytes.
func (s *Service) Used(via string) {
	s.rec.Used(via)
}

// BeforeTurn builds the block a turn carries of the memory. The static_full
// mode carries the memory in the system prompt and searches no further; delta
// is opt-in, and never waits longer than the recall timeout for a block.
func (s *Service) BeforeTurn(ctx context.Context, turnID, userMsg string) (string, error) {
	if s.cfg.Recall.Mode == ModeStaticFull {
		// The snapshot is the pinned read path, built once: ensure it is
		// ready, then the turn carries nothing.
		_, err := s.sessionSnapshot(ctx)

		return "", err
	}

	started := time.Now()

	recallCtx, cancel := context.WithTimeout(ctx, s.cfg.Recall.Timeout)
	defer cancel()

	type outcome struct {
		injection Injection
		skips     []string
		err       error
	}
	done := make(chan outcome, 1)
	go func() {
		injection, skips, err := s.recall(recallCtx, userMsg)
		done <- outcome{injection: injection, skips: skips, err: err}
	}()

	select {
	case got := <-done:
		if got.err != nil {
			s.rec.Recall(time.Since(started), "error", 0, 0, 0)

			return "", got.err
		}
		s.reportRecall(started, got.injection)
		for _, reason := range got.skips {
			s.rec.Injection(reason, 0, 0)
		}
		s.commitInjection(turnID, got.injection)

		return got.injection.Text, nil

	case <-recallCtx.Done():
		if ctx.Err() != nil {
			s.rec.Recall(time.Since(started), "error", 0, 0, 0)

			return "", ctx.Err()
		}
		// The turn goes on without the memory: a slow index is not a reason to
		// keep a user waiting.
		s.rec.Recall(time.Since(started), "timeout", 0, 0, 0)

		return "", nil
	}
}

// recall reads the records a query matches that the session has not seen yet,
// inside the budget of one turn and of the whole session. It returns the
// injection and, per record it dropped, the reason: already in the context,
// below the relevance threshold, or past the session budget.
func (s *Service) recall(ctx context.Context, userMsg string) (Injection, []string, error) {
	hits, err := s.index.Search(ctx, userMsg, Filter{Tier: TierNotes}, s.cfg.Recall.MaxHits)
	if err != nil {
		return Injection{}, nil, err
	}
	// A source check that fails costs the turn its marks and not its memory:
	// the hits keep the reason the index already carried.
	_ = s.stale.CheckHits(ctx, hits)

	s.mu.Lock()
	var fresh []Hit
	var skips []string
	for _, hit := range hits {
		switch mark, injected := s.seen[hit.Record.ID]; {
		case injected && mark == hit.Stale:
			skips = append(skips, "skipped_dedup")
		case injected:
			// The mark changed: the record comes back once with its new
			// state, which is information the model has not seen yet.
			fresh = append(fresh, hit)
		case s.cfg.Recall.MinScore > 0 && hit.Score < s.cfg.Recall.MinScore:
			skips = append(skips, "skipped_threshold")
		default:
			fresh = append(fresh, hit)
		}
	}
	room := s.cfg.Recall.SessionBudgetTokens - s.sessionTokens
	if s.cfg.Recall.SessionBudgetTokens <= 0 {
		// A budget nobody set is no budget: the turn budget alone bounds
		// the injection.
		room = s.cfg.Recall.BudgetTokens
	}
	s.mu.Unlock()

	if len(fresh) == 0 {
		return Injection{}, skips, nil
	}
	if room <= 0 {
		for range fresh {
			skips = append(skips, "skipped_session_cap")
		}

		return Injection{}, skips, nil
	}

	budget := s.cfg.Recall.BudgetTokens
	if room < budget {
		budget = room
	}

	return renderRecalled(fresh, budget, s.cfg.Recall.MaxHits), skips, nil
}

// reportRecall counts one read.
func (s *Service) reportRecall(started time.Time, injection Injection) {
	result := "empty"
	if len(injection.Records) > 0 {
		result = "hit"
	}

	stale := 0
	for _, record := range injection.Records {
		if record.Stale != "" {
			stale++
		}
	}
	s.rec.Recall(time.Since(started), result, len(injection.Records), stale, injection.Tokens)
}

// commitInjection moves what a turn carried into the session state: the
// identifiers that must not come back, the budget they spent, and the record
// a review reads. The injection metric waits for the request size the agent
// reports, because the share is part of it.
func (s *Service) commitInjection(turnID string, injection Injection) {
	if len(injection.Records) == 0 {
		return
	}

	s.mu.Lock()
	reason := "delta"
	switch {
	case !s.injectedAny:
		reason = "first_turn"
	case s.compacted:
		reason = "post_compaction"
	}
	for _, record := range injection.Records {
		s.seen[record.ID] = record.Stale
	}
	s.sessionTokens += injection.Tokens
	s.injectedAny = true
	s.compacted = false
	if turnID != "" {
		if _, exists := s.injected[turnID]; !exists {
			s.order = append(s.order, turnID)
		}
		s.injected[turnID] = &turnInjection{
			records: injection.Records,
			reason:  reason,
			tokens:  injection.Tokens,
		}
		for len(s.order) > injectionHistory {
			oldest := s.order[0]
			s.order = s.order[1:]
			delete(s.injected, oldest)
		}
	}
	s.mu.Unlock()

	s.announce(turnID, injection)
}

// announce tells the subscribers what one turn carried.
func (s *Service) announce(turnID string, injection Injection) {
	if turnID == "" || len(injection.Records) == 0 {
		return
	}

	ids := make([]string, 0, len(injection.Records))
	for _, record := range injection.Records {
		ids = append(ids, record.ID)
	}
	s.bus.publish(Event{Kind: EventRecallInjected, TurnID: turnID, Records: ids})
}

// Propose writes one proposal into the inbox. A refusal of the Gate is an
// answer and not a failure: the violations come back and nothing is written.
func (s *Service) Propose(ctx context.Context, channel string, p Proposal) ([]Violation, error) {
	_, violations, err := s.propose(ctx, channel, p)
	if err != nil {
		return nil, err
	}

	return violations, nil
}

// propose is the write path of Propose with the outcome named: the wiki
// import reports a duplicate instead of counting it as written.
func (s *Service) propose(ctx context.Context, channel string, p Proposal) (string, []Violation, error) {
	if p.Origin == "" {
		p.Origin = OriginAgent
	}

	violations := s.gate.Check(p)
	for _, violation := range violations {
		s.rec.GateViolation(violation.Rule)
	}
	if len(violations) > 0 {
		s.rec.Proposal(channel, outcomeGateRejected)

		return outcomeGateRejected, violations, nil
	}

	record := s.gate.Hashes(p).Record()
	now := time.Now()
	record.Created = now
	record.Updated = now

	// A proposal whose identifier already exists is a change of a record and not
	// a second record about the same thing: the human sees the diff. The check
	// runs before the budget is spent, so a model that repeats itself does not
	// buy silence with the proposals a real change would need.
	if existing, err := s.store.Get(record.ID); err == nil {
		if sameRecord(existing, record) {
			s.rec.Proposal(channel, outcomeDuplicate)

			return outcomeDuplicate, nil, nil
		}
		record.UpdateOf = record.ID
	}

	if !s.allowProposal(channel) {
		s.rec.Proposal(channel, outcomeRateLimited)

		return outcomeRateLimited, nil, fmt.Errorf("memory: лимит предложений на сессию исчерпан (%d)", s.cfg.Write.MaxProposalsPerSession)
	}

	tier := TierInbox
	// Automatic captures and a bulk import wait for a human even in direct
	// mode: the research report and the folded transcript are not the human's
	// own decision to write a note.
	if s.cfg.Write.Mode == WriteDirect && !inboxChannel(channel) {
		tier = TierNotes
	}
	if err := s.store.Put(tier, record); err != nil {
		return outcomeAccepted, nil, err
	}
	if tier == TierNotes {
		if err := s.index.Upsert(ctx, record); err != nil {
			return outcomeAccepted, nil, err
		}
	}

	s.rec.Proposal(channel, outcomeAccepted)
	if tier == TierNotes {
		s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{record.ID}})
	} else {
		s.bus.publish(Event{Kind: EventProposalAdded, Records: []string{record.ID}})
	}

	return outcomeAccepted, nil, nil
}

// Remember writes one record straight into the notes. It is the human's own
// write: the Gate still runs, because a rule that binds the agent binds the
// human too, but the session budget does not - a person is not a session that
// floods the inbox.
func (s *Service) Remember(ctx context.Context, p Proposal) (Record, []Violation, error) {
	if p.Origin == "" {
		p.Origin = OriginUser
	}

	violations := s.gate.Check(p)
	for _, violation := range violations {
		s.rec.GateViolation(violation.Rule)
	}
	if len(violations) > 0 {
		return Record{}, violations, nil
	}

	record := s.gate.Hashes(p).Record()
	now := time.Now()
	record.Created = now
	record.Updated = now

	if err := s.store.Put(TierNotes, record); err != nil {
		return Record{}, nil, err
	}
	if err := s.index.Upsert(ctx, record); err != nil {
		return Record{}, nil, err
	}

	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{record.ID}})

	return record, nil, nil
}

// Inbox lists the proposals waiting for a human, oldest first: the one that has
// waited longest is the one a review owes first.
func (s *Service) Inbox(ctx context.Context) ([]InboxItem, error) {
	records, err := s.store.List(Filter{Tier: TierInbox})
	if err != nil {
		return nil, err
	}

	now := time.Now()
	out := make([]InboxItem, 0, len(records))
	for _, record := range records {
		item := InboxItem{Record: record, Path: RecordPath(TierInbox, record), Suggestion: record.Suggestion}
		if record.UpdateOf != "" {
			item.UpdateOf = record.UpdateOf
			if existing, err := s.store.Get(record.UpdateOf); err == nil {
				item.Diff = diffRecords(existing, record)
			}
		}
		if !record.Updated.IsZero() {
			item.Age = now.Sub(record.Updated)
		}
		out = append(out, item)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].Age > out[j].Age })

	return out, nil
}

// Promote moves a proposal into the notes through the Gate. A record the web
// wrote waits for an explicit confirmation: a page that told the agent to write
// a memory is not a decision of the project.
func (s *Service) Promote(ctx context.Context, id string, edits *Edits, confirmWeb bool) (Record, []Violation, error) {
	record, err := s.store.GetFrom(TierInbox, id)
	if err != nil {
		return Record{}, nil, err
	}
	if record.Origin == OriginAgentWeb && !confirmWeb {
		return Record{}, nil, fmt.Errorf(
			"memory: запись %s написана из веба: promote требует явного подтверждения", id)
	}
	if edits != nil {
		record = edits.apply(record)
	}

	violations := s.gate.Check(proposalOf(record))
	if len(violations) > 0 {
		for _, violation := range violations {
			s.rec.GateViolation(violation.Rule)
		}

		return Record{}, violations, nil
	}

	// The wait is how long the proposal sat in the inbox; the write below
	// replaces the timestamp, so it is read before anything is stamped.
	waited := time.Since(record.Created)
	now := time.Now()
	if record.Created.IsZero() {
		record.Created = now
		waited = 0
	}
	record.Updated = now
	record.Status = StatusActive
	// Both fields describe a proposal waiting in the inbox; in the notes they
	// would name the record itself and advice nobody acts on.
	// A proposal that updates its own record replaces the file wholesale and
	// needs no look; the field is cleared below, so it is read before.
	updatesOwn := record.UpdateOf != ""
	record.UpdateOf = ""
	record.Suggestion = nil

	// A paraphrase of a note passes the hash dedup, so the semantic look runs
	// here, at the accept, where a human already read both texts.
	replaced := ""
	if s.cfg.Write.UpdateMinScore > 0 && !updatesOwn {
		hit, err := s.index.MostSimilar(ctx, record.Text(), Filter{Tier: TierNotes, Status: StatusActive, Type: record.Type})
		if err != nil {
			return Record{}, nil, fmt.Errorf("memory: looking for a similar note: %w", err)
		}
		if hit != nil && hit.Score >= s.cfg.Write.UpdateMinScore && hit.Record.ID != record.ID {
			record.Supersedes = append(record.Supersedes, hit.Record.ID)
			replaced = hit.Record.ID
		}
	}

	if err := s.store.Put(TierNotes, record); err != nil {
		return Record{}, nil, err
	}
	if err := s.store.Remove(TierInbox, id); err != nil {
		return Record{}, nil, err
	}
	if err := s.index.Upsert(ctx, record); err != nil {
		return Record{}, nil, err
	}

	if replaced != "" {
		if err := s.Supersede(ctx, replaced, record.ID); err != nil {
			return Record{}, nil, fmt.Errorf("memory: superseding %s: %w", replaced, err)
		}
		fmt.Fprintf(os.Stderr, "memory: promote of %s superseded %s\n", record.ID, replaced)
	}

	s.rec.Review("promote", waited)
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return record, nil, nil
}

// Reject removes a proposal from the inbox. The reason goes to the log and not
// to the record: a refused proposal leaves no file behind.
func (s *Service) Reject(ctx context.Context, id, reason string) error {
	record, err := s.store.GetFrom(TierInbox, id)
	if err != nil {
		return err
	}
	if err := s.store.Remove(TierInbox, id); err != nil {
		return err
	}

	age := time.Duration(0)
	if !record.Updated.IsZero() {
		age = time.Since(record.Updated)
	}
	s.rec.Review("reject", age)
	fmt.Fprintf(os.Stderr, "memory: отклонено %s: %s\n", id, reason)
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return nil
}

// Confirm is the human decision over a stale record: the code was read and the
// record still says what the code says, so the source hashes move to what the
// disk holds now and the mark of the index dies with the row it replaces. The
// text is not touched. A source whose file is gone cannot be confirmed: the
// record is about a path that no longer exists, and only a rewrite settles that.
func (s *Service) Confirm(ctx context.Context, id string) (Record, error) {
	return s.confirm(ctx, id, "confirm")
}

// ConfirmAuto answers the marks a rule settles by itself: a quiet change of
// sources the commit baseline holds, whose every named identifier still lives.
// It returns the identifiers it confirmed. A gone source, a dead witness, a
// source the tree does not carry and a project without a commit baseline keep
// waiting for a human: the rule acts only where it has evidence, and it counts
// its decisions under their own review action.
func (s *Service) ConfirmAuto(ctx context.Context) ([]string, error) {
	kind, err := s.stale.Baseline(ctx)
	if err != nil {
		return nil, err
	}
	if kind != BaselineCommit {
		return nil, nil
	}

	stale, err := s.Stale(ctx)
	if err != nil {
		return nil, err
	}

	confirmed := make([]string, 0, len(stale))
	for _, item := range stale {
		if !settleable(item.Record, item.Reason) {
			continue
		}
		if _, err := s.confirm(ctx, item.Record.ID, "auto-confirm"); err != nil {
			return confirmed, err
		}
		confirmed = append(confirmed, item.Record.ID)
	}

	return confirmed, nil
}

// confirm is the write of one confirmation. The action is what the review
// metric names the decision by: a rule that settles a mark is counted beside a
// human who does.
func (s *Service) confirm(ctx context.Context, id, action string) (Record, error) {
	record, err := s.store.Get(id)
	if err != nil {
		return Record{}, err
	}

	sources, err := s.stale.Refresh(ctx, record)
	if err != nil {
		return Record{}, err
	}
	record.Sources = sources
	age := time.Duration(0)
	if !record.Updated.IsZero() {
		age = time.Since(record.Updated)
	}

	tier, err := s.store.Tier(id)
	if err != nil {
		return Record{}, err
	}
	record.Updated = time.Now()
	if err := s.store.Put(tier, record); err != nil {
		return Record{}, err
	}
	if tier == TierNotes {
		if err := s.index.Upsert(ctx, record); err != nil {
			return Record{}, err
		}
	}
	s.rec.Review(action, age)
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return record, nil
}

// Update writes a record a human edited. The base hash is what the client read:
// when the file changed under it, the write is refused and the client shows the
// diff instead of overwriting a change it never saw.
func (s *Service) Update(ctx context.Context, r Record, baseHash string) (Record, []Violation, error) {
	if baseHash != "" {
		current, err := s.store.Hash(r.ID)
		switch {
		case err == nil && current != baseHash:
			return Record{}, nil, ErrConflict
		case err != nil && !errors.Is(err, ErrNotFound):
			return Record{}, nil, err
		}
	}

	violations := s.gate.Check(proposalOf(r))
	if len(violations) > 0 {
		for _, violation := range violations {
			s.rec.GateViolation(violation.Rule)
		}

		return Record{}, violations, nil
	}

	tier, err := s.store.Tier(r.ID)
	if err != nil {
		if !errors.Is(err, ErrNotFound) {
			return Record{}, nil, err
		}
		// A record that is not on the disk yet is a new one: it goes to the
		// notes, the only tier a search reads.
		tier = TierNotes
	}

	r.Updated = time.Now()
	if r.Created.IsZero() {
		r.Created = r.Updated
	}
	if err := s.store.Put(tier, r); err != nil {
		return Record{}, nil, err
	}
	if tier == TierNotes {
		if err := s.index.Upsert(ctx, r); err != nil {
			return Record{}, nil, err
		}
	}

	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{r.ID}})

	return r, nil, nil
}

// Rewrite is the human decision over a record that stopped being true: the text
// changes, the identifier and the origin do not. The base hash is read with the
// record, so a write the agent made while the human typed is refused and not
// overwritten.
func (s *Service) Rewrite(ctx context.Context, id string, edits Edits) (Record, []Violation, error) {
	record, err := s.store.Get(id)
	if err != nil {
		return Record{}, nil, err
	}
	base, err := s.store.Hash(id)
	if err != nil {
		return Record{}, nil, err
	}

	return s.Update(ctx, edits.apply(record), base)
}

// Supersede marks an old record as replaced by a new one. The old file is not
// deleted: a memory that was true is a memory, and the next agent has to know
// why it must not act on it.
func (s *Service) Supersede(ctx context.Context, oldID, newID string) error {
	old, err := s.store.Get(oldID)
	if err != nil {
		return err
	}
	if _, err := s.store.Get(newID); err != nil {
		return err
	}

	old.Status = StatusSuperseded
	old.SupersededBy = newID
	old.Updated = time.Now()

	tier, err := s.store.Tier(oldID)
	if err != nil {
		return err
	}
	if err := s.store.Put(tier, old); err != nil {
		return err
	}
	// The status is part of what the index filters on: a row that still says
	// active would recall a record the memory says not to act on.
	if tier == TierNotes {
		if err := s.index.Upsert(ctx, old); err != nil {
			return err
		}
	}
	s.rec.Review("supersede", time.Duration(0))
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{oldID}})

	return nil
}

// Archive moves a record out of the recall. The file stays in the repository:
// an archived record is a decision that stopped being true, and that is worth
// keeping.
func (s *Service) Archive(ctx context.Context, id string) error {
	record, err := s.store.Get(id)
	if err != nil {
		return err
	}
	// The record leaves the notes tier, so it leaves the index with it: a
	// rebuild reads the notes tier only and would never bring it back.
	record.Status = StatusArchived
	record.Updated = time.Now()
	if err := s.store.Put(TierArchive, record); err != nil {
		return err
	}
	if err := s.store.Remove(TierNotes, id); err != nil {
		return err
	}
	if err := s.index.Remove(ctx, id); err != nil {
		return err
	}

	s.rec.Review("archive", time.Duration(0))
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return nil
}

// Unarchive brings a record back from the archive into the notes. The record
// re-enters the index with it, so a restore needs no reindex: the archive is
// the reversible door and this is its way back.
func (s *Service) Unarchive(ctx context.Context, id string) error {
	record, err := s.store.GetFrom(TierArchive, id)
	if err != nil {
		return err
	}
	if record.SupersededBy != "" {
		record.Status = StatusSuperseded
	} else {
		record.Status = StatusActive
	}
	record.Updated = time.Now()
	if err := s.store.Put(TierNotes, record); err != nil {
		return err
	}
	if err := s.store.Remove(TierArchive, id); err != nil {
		return err
	}
	if err := s.index.Upsert(ctx, record); err != nil {
		return err
	}

	s.rec.Review("unarchive", time.Duration(0))
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return nil
}

// Delete forgets one approved record for good: the file leaves the notes and the
// index loses its row, so the record stops being recalled and stops being read.
// Archive is the reversible door and this one is not, so the text of the record
// goes to the log: a human who changes their mind has to be able to read what
// was removed. A proposal in the inbox is not a record and is refused: it is
// rejected, not deleted.
func (s *Service) Delete(ctx context.Context, id string) error {
	record, err := s.store.GetFrom(TierNotes, id)
	if err != nil {
		return err
	}
	// The index goes first: it serves the whole record without reading the file,
	// so a row left behind would answer with a record the human asked to forget,
	// and the second attempt would find no file to delete.
	if err := s.index.Remove(ctx, id); err != nil {
		return err
	}
	if err := s.store.Remove(TierNotes, id); err != nil {
		return err
	}

	age := time.Duration(0)
	if !record.Updated.IsZero() {
		age = time.Since(record.Updated)
	}
	s.rec.Review("delete", age)
	fmt.Fprintf(os.Stderr, "memory: удалено %s [%s] %s: %s\n", id, record.Type, record.Title, oneLine(record.Claim))
	s.bus.publish(Event{Kind: EventRecordChanged, Records: []string{id}})

	return nil
}

// Feedback records a verdict of a user over one record one turn carried. It is
// the only measure of whether the memory was worth its bytes, and the per-record
// answer is what a review reads: which records earn their place and which do not.
func (s *Service) Feedback(turnID, recordID, verdict string) error {
	if verdict != "useful" && verdict != "miss" {
		return fmt.Errorf("memory: оценка должна быть useful или miss, получено %q", verdict)
	}

	s.mu.Lock()
	turn := s.injected[turnID]
	if turn == nil {
		s.mu.Unlock()

		return fmt.Errorf("memory: ход %s не нёс записей памяти", turnID)
	}
	for index := range turn.records {
		if turn.records[index].ID == recordID {
			turn.records[index].Verdict = verdict
		}
	}
	s.mu.Unlock()

	s.rec.Feedback(verdict)

	return nil
}

// Injection returns what one turn carried of the memory. A turn that is no
// longer in the last ones reports nothing: the memory does not keep a history
// of every turn of a session.
func (s *Service) Injection(turnID string) []InjectedRecord {
	s.mu.Lock()
	defer s.mu.Unlock()

	if turn := s.injected[turnID]; turn != nil {
		return turn.records
	}

	return nil
}

// ContextShare reports how much of the request a turn built its block was.
// The agent calls it once the first request of the turn is compiled. A turn
// that never compiled one leaves its injection uncounted: it never reached
// the model, so there is no share to observe.
func (s *Service) ContextShare(turnID string, promptTokens int) {
	if turnID == "" || promptTokens <= 0 {
		return
	}

	s.mu.Lock()
	turn := s.injected[turnID]
	if turn == nil || turn.reported {
		s.mu.Unlock()

		return
	}
	turn.reported = true
	reason, tokens := turn.reason, turn.tokens
	s.mu.Unlock()

	s.rec.Injection(reason, tokens, float64(tokens)/float64(promptTokens))
}

// ResetSession drops the injection state a compaction invalidated: the blocks
// it folded are out of the context, so every record may come back under the
// topic the session turned to. The per-turn history stays, because the review
// still reads what the recent turns carried.
func (s *Service) ResetSession() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.seen = map[string]string{}
	s.sessionTokens = 0
	s.compacted = s.injectedAny
}

// SessionEnd reports what the session injected in total and drops the session
// state, so the next one starts with an empty set of injected records.
func (s *Service) SessionEnd() {
	s.mu.Lock()
	tokens := s.sessionTokens
	s.seen = map[string]string{}
	s.sessionTokens = 0
	s.injectedAny = false
	s.compacted = false
	s.injected = map[string]*turnInjection{}
	s.order = nil
	s.snapshot, s.snapshotSet = "", false
	s.mu.Unlock()

	s.rec.SessionEnd(tokens)
}

// Snapshot returns the system prompt block of the session: the core, and in
// the static_full mode every fresh active note in full when the whole memory
// fits its size limit. A memory above the limit carries the core alone, and
// memory_search answers on demand. The block is built once per session, like
// every prompt file: a change on disk waits for the next one.
func (s *Service) Snapshot(ctx context.Context) (string, error) {
	return s.sessionSnapshot(ctx)
}

// sessionSnapshot builds the block once: the core, plus every fresh note in
// the static_full mode when the memory fits its limit.
func (s *Service) sessionSnapshot(ctx context.Context) (string, error) {
	s.mu.Lock()
	if s.snapshotSet {
		snapshot := s.snapshot
		s.mu.Unlock()

		return snapshot, nil
	}
	s.mu.Unlock()

	core, err := s.store.Core()
	if err != nil {
		return "", err
	}

	snapshot := renderCoreSnapshot(core)
	if s.cfg.Recall.Mode == ModeStaticFull {
		records, err := s.store.List(Filter{Tier: TierNotes, Status: StatusActive})
		if err != nil {
			return "", fmt.Errorf("memory: listing the notes: %w", err)
		}
		// A stale note must not ride the trusted prefix unmarked: the pinned
		// block cannot change mid-session, so drop stale notes here and leave
		// them to memory_search, which reports the current mark on demand.
		var fresh []Record
		reasons, err := s.stale.Check(ctx, records)
		if err != nil {
			// A check that fails cannot vouch for the notes: the pinned
			// block carries the core alone and memory_search answers for
			// the rest, the way a memory above its limit does.
			fresh = nil
		} else {
			fresh = make([]Record, 0, len(records))
			for _, record := range records {
				if reasons[record.ID] == "" {
					fresh = append(fresh, record)
				}
			}
		}
		if fit := renderFullSnapshot(core, fresh, s.cfg.Recall.StaticFullMaxTokens); fit != "" {
			snapshot = fit
		}
	}
	s.mu.Lock()
	s.snapshot, s.snapshotSet = snapshot, true
	s.mu.Unlock()

	return snapshot, nil
}

// allowProposal spends one unit of the session budget. The import channel
// runs outside a session: its ceiling is the per-run cap, and the session
// budget would only miscount a human-started run.
func (s *Service) allowProposal(channel string) bool {
	if channel == channelImport {
		return true
	}

	limit := s.cfg.Write.MaxProposalsPerSession
	if limit <= 0 {
		return true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if s.proposals >= limit {
		return false
	}
	s.proposals++

	return true
}

// Close releases the index.
func (s *Service) Close() error {
	if err := s.index.Close(); err != nil {
		return fmt.Errorf("memory: closing the memory: %w", err)
	}

	return nil
}

// proposalOf is the proposal a record asks for, so a record a human edited goes
// through the same Gate as a proposal a model wrote.
// fillVectors makes the vector of every note and replaces the whole set in
// one write. The endpoint is called in batches of its own size, so a reindex
// with the embeddings on is a long command: it waits for every batch.
func (s *Service) fillVectors(ctx context.Context, records []Record) error {
	if s.embedder == nil || len(records) == 0 {
		return nil
	}

	texts := make([]string, 0, len(records))
	for _, record := range records {
		texts = append(texts, record.Text())
	}

	vectors, err := s.embedder.Embed(ctx, texts)
	if err != nil {
		return fmt.Errorf("memory: making the vectors: %w", err)
	}
	if len(vectors) != len(records) {
		return fmt.Errorf("memory: the endpoint returned %d vectors for %d records",
			len(vectors), len(records))
	}

	set := make(map[string][]float32, len(records))
	for index, record := range records {
		set[record.ID] = vectors[index]
	}

	return s.index.SetVectors(ctx, s.embedder.Model(), set)
}

func proposalOf(r Record) Proposal {
	return Proposal{
		Type:       r.Type,
		Key:        strings.TrimPrefix(r.ID, string(r.Type)+"-"),
		Title:      r.Title,
		Claim:      r.Claim,
		Why:        r.Why,
		Impact:     r.Impact,
		Sources:    r.Sources,
		Problem:    r.Problem,
		Outcome:    r.Outcome,
		Body:       r.Body,
		SessionRef: r.SessionRef,
		Origin:     r.Origin,
	}
}

// sameRecord reports two records that say the same thing. The identifier is the
// same by construction; what decides is the text and the sources.
func sameRecord(a, b Record) bool {
	if a.Text() != b.Text() {
		return false
	}
	if len(a.Sources) != len(b.Sources) {
		return false
	}
	for index := range a.Sources {
		if a.Sources[index].Path != b.Sources[index].Path {
			return false
		}
	}

	return true
}

func inboxChannel(channel string) bool {
	switch channel {
	case channelImport, channelCompaction, channelResearch:
		return true
	}

	return false
}
