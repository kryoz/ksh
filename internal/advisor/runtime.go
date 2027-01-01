package advisor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// Options are the parts a runtime needs that the parent does not hand over by
// itself: the project location and the hooks the review runs with.
type Options struct {
	// Root is the project directory.
	Root string
	// GlobalDir and ProjectDir are the prompt slot directories, used to
	// resolve the ADVISOR.md role file and WATCHDOG.md.
	GlobalDir  string
	ProjectDir string
	// Provider is the backend of the advisor model. Nil uses provider.For
	// on the advisor model.
	Provider provider.Provider
	// Analyze is the pre-flight analyzer of the advisor agent. Nil leaves
	// the advisor requests unanalyzed.
	Analyze core.Analyzer
	// Optimize compacts the tool results of the advisor run the way the
	// parent's results are compacted. Nil leaves every result as the tool
	// wrote it.
	Optimize core.Optimizer
	// Env is the project environment of the grep and find search binaries.
	Env []string
}

// Status is the advisor state a client reads through the advisor status
// action.
type Status struct {
	Enabled           bool   `json:"enabled"`
	Model             string `json:"model"`
	ReasoningEffort   string `json:"reasoningEffort,omitempty"`
	ReviewInterval    int    `json:"reviewInterval"`
	ReviewMode        string `json:"reviewMode"`
	MaxNotesPerUpdate int    `json:"maxNotesPerUpdate"`
	ImmuneTurns       int    `json:"immuneTurns"`
	ContinueSeverity  string `json:"continueSeverity"`
	State             string `json:"state"`
	// Context is the prompt tokens of the last review against the model window.
	Context          string `json:"context,omitempty"`
	PromptTokens     int    `json:"promptTokens"`
	CompletionTokens int    `json:"completionTokens"`
	PendingCards     int    `json:"pendingCards"`
}

// Runtime is one advisor on one parent agent: a long-lived watcher that
// reviews the transcript delta and delivers notes back to the main agent.
// It is built once per session and lives in its own goroutine.
type Runtime struct {
	cfg    Config
	parent *core.Agent
	opts   Options
	model  provider.Model

	mu          sync.Mutex
	agent       *core.Agent
	sess        *session.Session
	guard       *Guard
	cursor      int
	pending     []provider.Message
	eligible    int
	turnCount   int
	immuneUntil int
	cards       []string
	state       string
	reviewing   bool
	lastPrompt  int
	stop        context.CancelFunc
	dropped     int
	prevLen     int
	done        chan struct{}
	wake        chan struct{}
	stopped     bool
}

// New builds the advisor agent and starts the watcher goroutine. The caller
// resolves the model from the catalog; a model that is not in the catalog
// never reaches here. The cursor starts at the current history length, so
// the advisor does not re-read the old conversation on first enable.
func New(parent *core.Agent, cfg Config, opts Options, model provider.Model) (*Runtime, error) {
	cfg = cfg.Normalized()
	if cfg.ReasoningEffort != "" {
		model.ReasoningEffort = cfg.ReasoningEffort
	}
	role, err := prompt.AdvisorRole(opts.GlobalDir, opts.ProjectDir)
	if err != nil {
		return nil, fmt.Errorf("reading the advisor role: %w", err)
	}
	if watchdog, err := prompt.WatchdogText(opts.GlobalDir, opts.ProjectDir, opts.Root); err != nil {
		return nil, fmt.Errorf("reading WATCHDOG.md: %w", err)
	} else if watchdog != "" {
		role += "\n\nReview priorities (WATCHDOG.md):\n" + watchdog
	}
	backend := opts.Provider
	if backend == nil {
		backend, err = provider.For(model)
		if err != nil {
			return nil, err
		}
	}
	// The advisor session is append-only like any other, so it grows without
	// bound over a long-lived project. The ceiling is a fresh /advisor off/on
	// cycle, which starts a new session; a real fix folds the old history the
	// way the blackhole compactor does for the parent.
	parentSession := parent.Session()
	if parentSession == nil {
		return nil, fmt.Errorf("the advisor has no parent session")
	}
	handle := session.Handle(parentSession.DBPath(), parentSession.ID()+"-advisor")
	sess, err := session.OpenOrNew(handle, session.KindAdvisor)
	if err != nil {
		return nil, err
	}
	r := &Runtime{
		cfg:    cfg,
		parent: parent,
		opts:   opts,
		model:  model,
		guard:  NewGuard(cfg.MaxNotesPerUpdate),
		state:  StateRunning,
		wake:   make(chan struct{}, 1),
	}
	r.cursor = len(parent.Messages())
	childOpts := parent.Compiler().ChildOptions()
	childOpts.RoleSystem = role
	childOpts.Model = model
	compiler := prompt.New(childOpts)
	anchors := anchor.NewRegistry()
	registry := r.registry(anchors)
	r.agent = core.New(core.Config{
		Model:    model,
		Provider: backend,
		Session:  sess,
		Tools:    registry,
		Compiler: compiler,
		Analyze:  opts.Analyze,
		Optimize: opts.Optimize,
	})
	r.sess = sess
	ctx, stop := context.WithCancel(context.Background())
	r.stop = stop
	r.done = make(chan struct{})
	go r.watch(ctx)
	return r, nil
}

// registry builds the read-only tool list of the advisor agent from the
// parent registry, rebuilt on a fresh anchor registry so an advisor read
// cannot serve an edit the parent has the right to make.
func (r *Runtime) registry(anchors *anchor.Registry) *tools.Registry {
	parent := r.parent.Tools()
	items := make([]tools.Tool, 0, 7)
	add := func(name string, tool tools.Tool) {
		if tool != nil {
			items = append(items, tool)
		}
	}
	switch {
	case parent != nil:
		add("read", tools.NewRead(r.opts.Root, anchors).WithVision(func() bool {
			return provider.SupportsVision(r.model)
		}))
		add("grep", tools.NewGrep(r.opts.Root, "", anchors).WithEnv(r.opts.Env))
		add("find", tools.NewFind(r.opts.Root, "").WithEnv(r.opts.Env))
		if tool, ok := parent.Get("lsp_diagnostics"); ok {
			add("lsp_diagnostics", tool)
		}
		if tool, ok := parent.Get("web_fetch"); ok {
			add("web_fetch", tool)
		}
		if tool, ok := parent.Get("web_search"); ok {
			add("web_search", tool)
		}
	}
	add("advise", tools.NewAdvise(r.submitNote))
	return tools.NewRegistry(items...)
}

// Notify records one completed turn boundary. It never blocks the main agent:
// the delta is appended to the pending buffer and the watcher picks it up.
func (r *Runtime) Notify(willContinue bool) {
	r.mu.Lock()
	if r.stopped || r.state == StateHalted {
		r.mu.Unlock()
		return
	}
	r.turnCount++
	messages := r.parent.Messages()
	if len(messages) < r.cursor {
		// The history shrank (compaction or a session swap): the cursor is
		// stale, and the delta restarts from the new beginning.
		r.cursor = 0
		// Cards held over the boundary were delivered as tail notes of the
		// request that just finished; the counter restarts with the delta.
		r.cards = nil
	}
	r.prevLen = len(messages)
	if r.cursor < len(messages) {
		r.pending = append(r.pending, messages[r.cursor:]...)
		r.cursor = len(messages)
	}
	r.eligible++
	eligible := r.eligible%r.cfg.ReviewInterval == 0
	if r.cfg.ReviewMode == ReviewModeAgentEnd && willContinue {
		eligible = false
	}
	r.mu.Unlock()
	if eligible {
		select {
		case r.wake <- struct{}{}:
		default:
		}
	}
}

// Stop stops the watcher goroutine and closes the advisor session. A review
// in flight is cancelled through the watcher context.
func (r *Runtime) Stop() {
	r.mu.Lock()
	if r.stopped {
		r.mu.Unlock()
		return
	}
	r.stopped = true
	r.mu.Unlock()
	r.stop()
	<-r.done
	if r.sess != nil {
		_ = r.sess.Close()
	}
}

// Busy reports whether a delta is queued or a review is in flight.
func (r *Runtime) Busy() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return !r.stopped && (len(r.pending) > 0 || r.reviewing)
}

// WaitIdle waits until no delta is queued and no review is in flight. A queued
// delta that has not reached ReviewInterval is reviewed anyway, so the final
// turn of a task is never left unreviewed. It returns false when ctx ends first.
func (r *Runtime) WaitIdle(ctx context.Context) bool {
	for {
		if !r.Busy() {
			return true
		}
		r.mu.Lock()
		pending := len(r.pending) > 0 && !r.reviewing && !r.stopped
		r.mu.Unlock()
		if pending {
			select {
			case r.wake <- struct{}{}:
			default:
			}
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// Status returns the current snapshot of the advisor.
func (r *Runtime) Status() Status {
	r.mu.Lock()
	defer r.mu.Unlock()
	st := Status{
		Enabled:           true,
		Model:             r.model.ID,
		ReasoningEffort:   r.cfg.ReasoningEffort,
		ReviewMode:        r.cfg.ReviewMode,
		ReviewInterval:    r.cfg.ReviewInterval,
		MaxNotesPerUpdate: r.cfg.MaxNotesPerUpdate,
		ImmuneTurns:       r.cfg.ImmuneTurns,
		ContinueSeverity:  r.cfg.ContinueSeverity,
		State:             r.state,
		PromptTokens:      r.agent.State().Usage.PromptTokens,
		CompletionTokens:  r.agent.State().Usage.CompletionTokens,
		PendingCards:      len(r.cards),
	}
	if r.model.ContextWindow > 0 {
		st.Context = fmt.Sprintf("%d/%d", r.lastPrompt, r.model.ContextWindow)
	}
	return st
}

// UsageRows folds the usage entries of the advisor's own session into
// per-model totals, the same fold the parent session uses. The advisor
// writes to its own session file, so its spend never appears in the
// parent's rows.
func (r *Runtime) UsageRows() []protocol.UsageRow {
	return r.agent.UsageRows()
}

// watch is the watcher goroutine: it waits for a queued delta and reviews it.
func (r *Runtime) watch(ctx context.Context) {
	defer close(r.done)
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
			r.mu.Lock()
			if len(r.pending) == 0 {
				r.mu.Unlock()
				continue
			}
			delta := r.pending
			r.pending = nil
			r.reviewing = true
			r.mu.Unlock()
			r.review(ctx, delta)
			r.mu.Lock()
			r.reviewing = false
			r.mu.Unlock()
		}
	}
}

// review runs one review of the delta, retrying a failed run up to three
// times. Three dropped deltas in a row halt the runtime until it is restarted.
func (r *Runtime) review(ctx context.Context, delta []provider.Message) {
	rendered := RenderDelta(delta)
	if strings.TrimSpace(rendered) == "" {
		return
	}
	for attempt := 0; attempt < 3; attempt++ {
		if ctx.Err() != nil {
			return
		}
		if r.runReview(ctx, rendered) {
			r.mu.Lock()
			r.dropped = 0
			r.state = StateRunning
			r.mu.Unlock()
			return
		}
		if attempt < 2 {
			timer := time.NewTimer(time.Duration(200*(attempt+1)) * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}
	r.mu.Lock()
	r.dropped++
	if r.dropped < 3 {
		r.mu.Unlock()
		return
	}
	r.state = StateHalted
	r.mu.Unlock()
	r.parent.Announce(ctx, protocol.EventLog, protocol.LogData{
		Level:   "warn",
		Message: "advisor: three dropped deltas in a row, watcher halted until restarted with /advisor off then /advisor on",
	})
}

// runReview runs one advisor prompt for the delta. It returns false when the
// run made no model call that counted usage (provider error) and should retry.
func (r *Runtime) runReview(ctx context.Context, rendered string) bool {
	r.guard.ResetReview()
	before := r.agent.State().Usage
	budget := &core.Budget{Limit: r.cfg.BudgetRequests}
	runCtx, stopBudget := core.WithBudget(ctx, budget)
	defer stopBudget()
	reviewPrompt := "Review this transcript delta since your last review. Use read-only tools only to check a specific claim. Report each note with advise, or stay silent if nothing is worth a note.\n\n" + rendered
	settled := drainAdvisorEvents(r.agent)
	if err := r.agent.Prompt(runCtx, reviewPrompt); err != nil {
		return false
	}
	select {
	case <-settled:
	case <-ctx.Done():
		return false
	}
	after := r.agent.State().Usage
	r.mu.Lock()
	r.lastPrompt = after.PromptTokens - before.PromptTokens
	r.mu.Unlock()
	return after.PromptTokens != before.PromptTokens
}

// drainAdvisorEvents consumes the advisor agent's events until it settles, so
// a review never blocks on a full event buffer.
func drainAdvisorEvents(agent *core.Agent) chan struct{} {
	settled := make(chan struct{})
	go func() {
		// The close is unconditional: a run that ends without the settled
		// event must not park the reviewer or its Stop.
		defer close(settled)
		for event := range agent.Events() {
			if event.Type == protocol.EventAgentSettled {
				return
			}
		}
	}()
	return settled
}

// submitNote is the advise tool's sink: the emission guard filters the note,
// then delivery routes it by severity.
func (r *Runtime) submitNote(ctx context.Context, note, severity string) string {
	if !ValidSeverity(severity) {
		severity = SeverityNit
	}
	accepted, ack := r.guard.Check(note, severity)
	if !accepted {
		return ack
	}
	r.deliver(ctx, note, severity)
	return "Noted."
}

// deliver routes one accepted note by severity: nit rides the tail, concern
// and blocker steer a running agent or wake an idle one, and a note below the
// continue threshold or after an abort is held as a card for the next prompt.
func (r *Runtime) deliver(ctx context.Context, note, severity string) {
	if severity == SeverityConcern && r.cfg.ImmuneTurns > 0 {
		r.mu.Lock()
		immune := r.turnCount < r.immuneUntil
		r.mu.Unlock()
		if immune {
			severity = SeverityNit
		}
	}
	rendered := RenderNote(severity, note)
	var delivered string
	switch {
	case severity == SeverityNit:
		r.parent.InjectTail(rendered)
		delivered = "tail"
	case r.parent.Running():
		r.parent.Steer(rendered)
		delivered = "steer"
		r.setImmune()
	case r.parent.Aborted():
		r.holdCard(rendered)
		delivered = "card"
	case SeverityRank(severity) >= SeverityRank(r.cfg.ContinueSeverity):
		if !r.parent.FollowUp(rendered) {
			// The resumed run outlives the review that triggered it, so it
			// must not inherit the review's cancellation: it takes the
			// background context and ends on its own stop reason or abort.
			_ = r.parent.Prompt(context.Background(), rendered)
		}
		delivered = "follow_up"
		r.setImmune()
	default:
		r.holdCard(rendered)
		delivered = "card"
	}
	// Steer and follow_up notes are appended to the parent as user messages and
	// replay from there; the other deliveries live only in the event stream, so
	// store them as artifacts for the web client to redraw on reload.
	if delivered == "tail" || delivered == "card" {
		data, err := json.Marshal(protocol.AdvisorNoteData{Severity: severity, Note: note, Delivered: delivered})
		if err != nil {
			r.parent.Announce(ctx, protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		} else if sess := r.parent.Session(); sess != nil {
			if _, err := sess.AppendArtifact(protocol.ArtifactAdvisor, sess.LastMessageID(), data); err != nil {
				r.parent.Announce(ctx, protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
			}
		}
	}
	r.parent.Announce(ctx, protocol.EventAdvisorNote, protocol.AdvisorNoteData{
		Severity:  severity,
		Note:      note,
		Delivered: delivered,
	})
}

// setImmune starts the immunity window after a delivered concern or blocker.
func (r *Runtime) setImmune() {
	if r.cfg.ImmuneTurns <= 0 {
		return
	}
	r.mu.Lock()
	r.immuneUntil = r.turnCount + r.cfg.ImmuneTurns
	r.mu.Unlock()
}

// holdCard stores a note that was not delivered at once. It also rides the
// tail of the next request through InjectTail, so it reaches the model with
// the next user message.
func (r *Runtime) holdCard(rendered string) {
	r.mu.Lock()
	r.cards = append(r.cards, rendered)
	r.mu.Unlock()
	r.parent.InjectTail(rendered)
}
