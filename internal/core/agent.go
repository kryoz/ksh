// Package core runs the agent loop: compile the request, call the model,
// execute requested tools, repeat, and stream events to clients.
package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// eventBuffer bounds the event channel; the transport drains it continuously.
const eventBuffer = 256

// speedPollInterval is how often the endpoint is asked for its rates while a
// turn runs: the engines average their numbers over a window of seconds, so a
// faster read buys nothing and costs one request per turn per second.
const speedPollInterval = time.Second

// abortedResult answers a tool call the user's abort kept from running.
const abortedResult = "[aborted: the run was cancelled before this call ran.]"

// continueNote is the one line a mutation result closes with. A model that reads
// a tool result as a user turn answers it with meta-commentary and ends the run
// there, paying a full round trip for nothing; the line names the two moves that
// keep the run going, in the message the model is about to answer.
const continueNote = "[If the work is not finished, make the next tool call now; do not narrate this result.]"

// emptyAnswerNote is the tail note for a turn that stopped with no answer text.
// A model that writes its closing words in the thinking channel and sends no
// content leaves the client a thinking block where the answer belongs, so the
// note names the channel the answer has to travel in.
const emptyAnswerNote = "[Your last turn carried no answer text and no tool call: what you write in the thinking block never reaches the user. Write the answer again now, as answer text, with the result of the work you just did.]"

// emptyAnswerRetries bounds how many times one prompt asks a model that keeps
// stopping with no answer text: an endpoint that answers in the thinking
// channel every time must not be asked in a loop.
const emptyAnswerRetries = 2

// finish reasons an endpoint gives when it stopped the answer itself.
const (
	finishLength        = "length"
	finishContentFilter = "content_filter"
)

// Notifier is the post-edit hook: the agent calls it with the project-relative
// path a tool just changed and appends what comes back to the tool result, so
// the model sees the consequences of its edit in the same turn. An empty
// string means the hook has nothing to say.
type Notifier interface {
	FileChanged(ctx context.Context, path string) string
}

// Analyzer is the pre-flight hook. It turns a compiled plan into a report
// payload and a verdict ("ok"|"warn"|"block"). Keeping it a function leaves
// core independent of the analytics package.
type Analyzer func(plan prompt.Plan) (json.RawMessage, string)

// Optimizer compacts a tool result on its way into the conversation. It runs
// on results the tool marked as failed too: a failing test log is the output
// that costs the most context.
type Optimizer interface {
	Compact(tool string, args json.RawMessage, content string) string
}

// SpeedProbe reads the prefill and decode rates of an endpoint. It is a field
// so a test can script the answer; the app wires the provider probe.
type SpeedProbe func(context.Context, provider.Model) (provider.Speed, error)

// Reminders is the voice of the request tail: the volatile notes a run sends
// with a request. The app wires it over the session todo list; nil keeps the
// run silent. The notes are never persisted, so the model sees each one in a
// single request.
type Reminders interface {
	// ResetCycle starts a prompt's reminder budget from zero.
	ResetCycle()
	// Observe records one finished tool result: name is the tool that ran,
	// mutated says the result changed a file, path is the file it names, "" when
	// the tool names none.
	Observe(name string, mutated bool, path string)
	// Completion returns the note that continues a run which stopped with open
	// work, "" when the run should end. final is the answer the model just gave.
	Completion(final string) string
}

// Memory is the project memory of a run. BeforeTurn is called once per prompt,
// before its first request, and returns the block the tail of the turn carries.
// An empty block keeps the request without it; an error is reported and the run
// goes on, because a memory that failed to load is not a reason to stop working.
type Memory interface {
	BeforeTurn(ctx context.Context, turnID, userMsg string) (string, error)
}

// ContextReporter is a Memory that measures how much of a request its block
// took. The agent hands it the size of the first request a turn compiled; a
// memory without it is measured by nothing.
type ContextReporter interface {
	ContextShare(turnID string, promptTokens int)
}

// Config wires one agent.
type Config struct {
	Model    provider.Model
	Provider provider.Provider
	Session  *session.Session
	Tools    *tools.Registry
	Compiler *prompt.Compiler
	Analyze  Analyzer
	Notify   Notifier
	// Optimize compacts tool results before they enter the history. Nil
	// leaves every result as the tool wrote it.
	Optimize Optimizer
	Tail     func() string
	// Reminders speaks the tail: it watches the tool results and asks for the
	// note that continues a run which stopped with open work. Nil keeps the run
	// silent and the tail to whatever Tail returns.
	Reminders Reminders
	// Memory is the project memory of the run: the block a turn carries of what
	// the project taught the agent. It rides every request of the turn, ahead of
	// whatever note the loop left, because it is reference data and not an answer
	// to the last tool result. Nil keeps the run without it.
	Memory Memory
	// Budget bounds the model calls of this run. It travels in the context the
	// run was started with; the field is here so the loop can read the counter
	// it shares with whoever built the run. Nil means no bound.
	Budget *Budget
	// PrefixMessages pins the shared prefix boundary at the provider: the
	// number of leading messages this run shares with its parent. 0 means the
	// request asks for nothing.
	PrefixMessages int
	// Prefix is the pinning state the analytics read from the plan. The runner
	// that knows it fills it; the provider never does.
	Prefix prompt.PrefixPin
	// Speed reads the endpoint's throughput rates after a turn ends, so a client
	// can show them. Nil, or a provider type with no speed endpoint, means the
	// agent sends no speed report.
	Speed SpeedProbe
	// OnTurnEnd is called after a turn completes: the assistant message and
	// the tool results are already appended to the session. willContinue is
	// true when the loop is about to make another model call, and false on
	// the final answer. Nil keeps the run silent. The hook must not block the
	// run: it hands the turn boundary to whoever watches, and that side
	// queues the work.
	OnTurnEnd func(willContinue bool)
}

// ProjectParts is the set of agent parts a project directory owns: its session
// family, its tools, its prompt and its post-edit checks. A project switch
// replaces them as one set, because none of them can keep serving a root that is
// no longer the open project.
type ProjectParts struct {
	Session  *session.Session
	Tools    *tools.Registry
	Compiler *prompt.Compiler
	Notify   Notifier
	Optimize Optimizer
}

// State is the snapshot clients poll with get_state.
type State struct {
	Model string `json:"model"`
	// Effort is the reasoning effort the running model asks the endpoint for.
	// Empty means the endpoint decides.
	Effort string `json:"effort"`
	// Project is the name of the project directory the agent runs on: the last
	// element of its root, which is what a client shows in a status line.
	// ProjectRoot is the full root a client addresses commands with.
	Project     string         `json:"project"`
	ProjectRoot string         `json:"project_root"`
	SessionPath string         `json:"session_path"`
	Running     bool           `json:"running"`
	Steer       int            `json:"steer"`
	FollowUp    int            `json:"follow_up"`
	Usage       provider.Usage `json:"usage"`
	Speed       provider.Speed `json:"speed"`
}

// queued is one pending user message: its text and the images attached to it.
type queued struct {
	Text   string
	Images []provider.Image
}

// toolCallProgress is what the model has written of one tool call so far: the
// arguments as they have arrived, plus the counts of that payload.
type toolCallProgress struct {
	args  bytes.Buffer
	lines int
}

// Agent owns one session and its run loop.
type Agent struct {
	cfg    Config
	events chan protocol.Event

	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	steers    []queued
	followUps []queued
	usage     provider.Usage
	speed     provider.Speed
	// aborted marks a run the user stopped with Abort. It persists until the
	// next run starts, so a watcher that delivers a note after the run has
	// settled knows the run was cut short and must not auto-resume it.
	aborted bool
	// pendingTailNotes are one-shot tail notes queued from another goroutine
	// (the advisor). buildPlan drains them into the next request. Guarded by
	// mu, unlike pendingTail which only the run goroutine touches.
	pendingTailNotes []string
	// pending is a project swap queued while a turn runs: the request in
	// flight keeps the parts it compiled with, and the swap lands when the run
	// ends. Guarded by mu.
	pending *ProjectParts

	// pendingTail is the one-shot tail note of the run in flight: the loop
	// writes it, the next buildPlan consumes it. The run goroutine owns it, so
	// it needs no lock.
	pendingTail string
	// turnMemory is the project memory block of the prompt in flight, read once
	// when the prompt arrived. The run goroutine owns it, so it needs no lock.
	turnMemory string
	// announcedSession is the handle last reported to clients, so a rotated
	// session tells the open window to replace its transcript once.
	announcedSession string
	// turnSeq names the prompts of this agent, so a client can tell one turn of
	// the memory from another.
	turnSeq int
}

// New returns an agent bound to the given session.
func New(cfg Config) *Agent {
	announced := ""
	if cfg.Session != nil {
		announced = cfg.Session.Handle()
	}
	return &Agent{
		cfg:              cfg,
		announcedSession: announced,
		events:           make(chan protocol.Event, eventBuffer),
	}
}

// Events returns the stream of protocol events for this agent.
func (a *Agent) Events() <-chan protocol.Event {
	return a.events
}

// State returns the current snapshot.
func (a *Agent) State() State {
	a.mu.Lock()
	defer a.mu.Unlock()
	return State{
		Model:       a.cfg.Model.ID,
		Project:     projectName(a.cfg.Compiler),
		ProjectRoot: projectRoot(a.cfg.Compiler),
		Effort:      a.cfg.Model.ReasoningEffort,
		SessionPath: a.cfg.Session.Handle(),
		Running:     a.running,
		Steer:       len(a.steers),
		FollowUp:    len(a.followUps),
		Usage:       a.usage,
		Speed:       a.speed,
	}
}

// AnnounceProject emits project_change: the agent moved to another project
// directory, and every client must show the new name and the new session file.
func (a *Agent) AnnounceProject(root, sessionPath string) {
	a.emit(protocol.EventProjectChange, protocol.ProjectChangeData{
		Project:     filepath.Base(root),
		Root:        root,
		SessionPath: sessionPath,
	})
}

// AnnounceMemoryInbox emits memory_inbox: a proposal landed in the memory
// inbox, and every client refreshes its inbox count without a reload. The
// forwarding goroutine owns the call, so a cancelled context drops the
// announcement instead of parking it on a full event channel.
func (a *Agent) AnnounceMemoryInbox(ctx context.Context, records []string) {
	a.emitCtx(ctx, protocol.EventMemoryInbox, protocol.MemoryInboxData{Records: records})
}

// Announce publishes one event to the clients of this agent. It is how a part
// that is not the run itself - the permission gate of a transport - reaches the
// wire. A cancelled context drops the announcement instead of parking it on a
// full event channel.
func (a *Agent) Announce(ctx context.Context, typ string, data any) {
	a.emitCtx(ctx, typ, data)
}

// Prompt starts a run, or steers the running one.
func (a *Agent) Prompt(ctx context.Context, text string) error {
	return a.PromptImages(ctx, text, nil)
}

// PromptImages starts a run with image attachments on the first user message.
// The images ride the run's queue as part of the message, so a steer that
// carries pixels is queued with them.
func (a *Agent) PromptImages(ctx context.Context, text string, images []provider.Image) error {
	a.mu.Lock()
	if a.running {
		a.steers = append(a.steers, queued{Text: text, Images: images})
		a.mu.Unlock()
		a.emitQueue()
		return nil
	}
	a.running = true
	a.aborted = false
	runCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.mu.Unlock()

	a.emitQueue()
	go a.run(runCtx, cancel, queued{Text: text, Images: images})
	return nil
}

// Steer queues a mid-run instruction for the next turn boundary.
func (a *Agent) Steer(text string) {
	a.SteerImages(text, nil)
}

// SteerImages queues a mid-run instruction with image attachments.
func (a *Agent) SteerImages(text string, images []provider.Image) {
	a.mu.Lock()
	a.steers = append(a.steers, queued{Text: text, Images: images})
	a.mu.Unlock()
	a.emitQueue()
}

// FollowUp queues a message to run after the current run settles. It reports
// whether a run was there to join: with none the queue has no drainer, so the
// caller starts a run instead of leaving the message to wait for one.
func (a *Agent) FollowUp(text string) bool {
	return a.FollowUpImages(text, nil)
}

// FollowUpImages queues a message with image attachments to run after the
// current run settles.
func (a *Agent) FollowUpImages(text string, images []provider.Image) bool {
	a.mu.Lock()
	if !a.running {
		a.mu.Unlock()
		return false
	}
	a.followUps = append(a.followUps, queued{Text: text, Images: images})
	a.mu.Unlock()
	a.emitQueue()

	return true
}

// Abort cancels the running turn.
func (a *Agent) Abort() {
	a.mu.Lock()
	cancel := a.cancel
	if cancel != nil {
		a.aborted = true
	}
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// InjectTail queues a one-shot tail note for the next request. The note rides
// the volatile tail only: it is not persisted to the session, and a note
// queued while the agent is idle waits for the next prompt. The advisor uses
// it for notes that must not interrupt the run.
func (a *Agent) InjectTail(note string) {
	if note == "" {
		return
	}
	a.mu.Lock()
	a.pendingTailNotes = append(a.pendingTailNotes, note)
	a.mu.Unlock()
}

// drainTailNotes takes the queued one-shot tail notes, oldest first.
func (a *Agent) drainTailNotes() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	notes := a.pendingTailNotes
	a.pendingTailNotes = nil
	return notes
}

// Running reports whether a run is in progress.
func (a *Agent) Running() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.running
}

// Aborted reports whether the last run was stopped by Abort and no new run
// has started since. A watcher delivering a note after an abort must not
// auto-resume the stopped run.
func (a *Agent) Aborted() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.aborted
}

// turnEndHook reads the OnTurnEnd hook under the lock, so a hook swapped by
// /advisor on|off mid-run cannot race the read in runOnce.
func (a *Agent) turnEndHook() func(willContinue bool) {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.OnTurnEnd
}

// SetTurnEndHook installs the OnTurnEnd callback of a watcher built after the
// agent. It is called while the agent is idle: a hook set under a running
// turn would miss the turn boundary it is meant to catch.
func (a *Agent) SetTurnEndHook(hook func(willContinue bool)) {
	a.mu.Lock()
	a.cfg.OnTurnEnd = hook
	a.mu.Unlock()
}

// SetModel switches the model, records the change and emits model_change.
func (a *Agent) SetModel(model provider.Model) {
	a.mu.Lock()
	a.cfg.Model = model
	a.mu.Unlock()

	if a.cfg.Compiler != nil {
		a.cfg.Compiler.SetModel(model)
	}
	if _, err := a.session().Append(session.EntryModelChange, session.ModelChange{Model: model.ID}); err != nil {
		a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: err.Error()})
	}
	// Rates describe the engine that produced them, so a switched model starts
	// without a reading: the next turn fills it from the new endpoint.
	a.mu.Lock()
	a.speed = provider.Speed{}
	a.mu.Unlock()
	a.emit(protocol.EventSpeedReport, protocol.SpeedReportData{
		Model:  model.ID,
		Reason: "the model was switched; the next turn reads the new endpoint",
	})
	a.emit(protocol.EventModelChange, protocol.ModelChangeData{Model: model.ID})
}

// SetEffort sets the reasoning effort of the running model and announces it as a
// model change. The effort rides on the model, so a raw SetModel returns to
// the effort that model carries; the settings switch re-applies the project
// effort over it, and the session keeps no record of the change: it is
// a dial of the run, not a fact of the conversation.
func (a *Agent) SetEffort(effort string) {
	a.mu.Lock()
	a.cfg.Model.ReasoningEffort = effort
	model := a.cfg.Model
	a.mu.Unlock()

	a.emit(protocol.EventModelChange, protocol.ModelChangeData{Model: model.ID, Effort: effort})
}

// Tools returns the active tool registry.
func (a *Agent) Tools() *tools.Registry {
	return a.cfg.Tools
}

// Model returns the model the agent runs on.
func (a *Agent) Model() provider.Model {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.Model
}

// SetProvider swaps the backend of the running model. A model switch that
// crosses a provider class (openai-compatible to openai-codex, fake) has to
// rebuild it, or the requests keep going through the old wire protocol.
func (a *Agent) SetProvider(p provider.Provider) {
	a.mu.Lock()
	a.cfg.Provider = p
	a.mu.Unlock()
}

// Provider returns the backend the agent calls.
func (a *Agent) Provider() provider.Provider {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cfg.Provider
}

// Compiler returns the prompt compiler of the session. A child run reads the
// session stamp from it, so the shared prefix stays byte-identical.
func (a *Agent) Compiler() *prompt.Compiler {
	return a.cfg.Compiler
}

// Root returns the canonical project root the agent was built for.
func (a *Agent) Root() string {
	return a.cfg.Compiler.Root()
}

// Session returns the session the agent writes to.
func (a *Agent) Session() *session.Session {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.Session
}

// TrySetSession swaps the session the agent writes to and resets the usage
// counters, which describe the conversation that is being replaced. The swap is
// atomic with the running check: a session file replaced under a running turn
// splits that turn's messages over two files, so the swap is refused while a
// turn runs and the caller keeps both files. The caller owns closing the
// previous session, which a client may still be reading.
func (a *Agent) TrySetSession(sess *session.Session) (*session.Session, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running {
		return nil, false
	}

	previous := a.cfg.Session
	a.cfg.Session = sess
	a.usage = provider.Usage{}
	a.speed = provider.Speed{}

	return previous, true
}

// TrySetProject swaps every project-bound part of the agent at once. A switch
// that let one of them stay behind would answer a prompt of one project with the
// tools, the prompt, the checks or the session file of another. The swap is
// atomic with the running check, like a session swap: a turn must not have its
// compiler pulled out from under it. The caller owns what is replaced and closes
// the session file and the language servers of the project being left.
func (a *Agent) TrySetProject(parts ProjectParts) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.running {
		return false
	}

	a.setProjectLocked(parts)
	return true
}

// SetProject swaps the project-bound parts, deferring a swap asked for while a
// turn runs to the end of that turn: the request in flight keeps the parts it
// compiled with, and the next request carries the new ones. It reports whether
// the swap is in force now.
func (a *Agent) SetProject(parts ProjectParts) bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.running {
		pending := parts
		a.pending = &pending
		return false
	}
	a.setProjectLocked(parts)
	return true
}

func (a *Agent) setProjectLocked(parts ProjectParts) {
	a.cfg.Session = parts.Session
	a.cfg.Tools = parts.Tools
	a.cfg.Compiler = parts.Compiler
	a.cfg.Notify = parts.Notify
	a.cfg.Optimize = parts.Optimize
	// Usage and speed describe the conversation that is being replaced.
	a.usage = provider.Usage{}
	a.speed = provider.Speed{}
}

// session returns the active session for internal use. Every read of the
// field goes through it, so a session swap cannot race a running turn.
func (a *Agent) session() *session.Session {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.Session
}

// PublishReport compiles the request for the current session and broadcasts
// its pre-flight report: a command that reshapes the history, such as a
// compaction, refreshes the context metrics clients show without waiting for
// the next turn.
func (a *Agent) PublishReport() {
	report, _, err := a.Preview()
	if err != nil {
		return
	}
	a.emit(protocol.EventRequestReport, protocol.RequestReportData{Report: report})
}

// Preview compiles the request for the current session and runs the
// pre-flight analyzer without calling the model. It backs analyze_request.
func (a *Agent) Preview() (json.RawMessage, string, error) {
	plan, err := a.buildPlanNoDrain()
	if err != nil {
		return nil, "", fmt.Errorf("compiling request: %w", err)
	}
	report, verdict := a.analyze(plan)
	return report, verdict, nil
}

// Messages returns the model-visible conversation of the active branch.
func (a *Agent) Messages() []provider.Message {
	return a.session().Messages()
}

func (a *Agent) run(ctx context.Context, cancel context.CancelFunc, initial queued) {
	defer cancel()

	next := initial
	for {
		if ctx.Err() != nil {
			a.emit(protocol.EventAgentEnd, nil)
			a.emit(protocol.EventAgentSettled, nil)
			a.finishRun()
			return
		}
		if !a.runOnce(ctx, next) {
			a.finishRun()
			return
		}

		a.mu.Lock()
		followUps := a.followUps
		a.followUps = nil
		a.mu.Unlock()
		if len(followUps) == 0 {
			a.finishRun()
			return
		}
		a.emitQueue()
		next = joinQueued(followUps)
	}
}

// runOnce runs one prompt to completion. It returns false when the context
// was cancelled and the agent should stop.
func (a *Agent) runOnce(ctx context.Context, initial queued) bool {
	a.emit(protocol.EventAgentStart, nil)

	if initial.Text != "" || len(initial.Images) > 0 {
		if err := a.appendMessage(provider.Message{
			Role:    provider.RoleUser,
			Content: initial.Text,
			Images:  initial.Images,
		}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
			a.emit(protocol.EventAgentEnd, nil)
			a.emit(protocol.EventAgentSettled, nil)
			return false
		}
	}
	// A prompt starts the reminder budget from zero: the notes are rationed
	// per request cycle, not per session.
	if a.cfg.Reminders != nil {
		a.cfg.Reminders.ResetCycle()
	}
	// A session rotated outside the client (a task or code review) leaves an
	// open window drawing chips into the old conversation until it reloads.
	if sess := a.session(); sess != nil {
		if handle := sess.Handle(); handle != a.announcedSession {
			a.announcedSession = handle
			a.emit(protocol.EventSessionChange, protocol.SessionChangeData{SessionPath: handle})
		}
	}
	// The project memory is read once per prompt, before its first request: the
	// block is reference data for the whole turn, and reading it again after
	// every tool result would cost a search per call and could answer a later
	// question with an earlier one.
	turnID := ""
	if a.cfg.Memory != nil && initial.Text != "" {
		a.turnSeq++
		turnID = strconv.Itoa(a.turnSeq)
		note, err := a.cfg.Memory.BeforeTurn(ctx, turnID, initial.Text)
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: err.Error()})
		}
		a.turnMemory = note
	}
	shared := false
	// Turns that stopped with no answer text, counted for this prompt: the ask
	// is bounded, so an endpoint that answers in the thinking channel every
	// time ends the run with a word to the user instead of a silent block.
	emptyAnswers := 0
	for ctx.Err() == nil {
		a.drainSteers()
		// A run carrying a spent budget stops here: the loop keeps what the
		// turns already collected instead of asking the model again.
		if a.budget(ctx).Exhausted() {
			break
		}
		plan, err := a.buildPlan()
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: fmt.Sprintf("compiling request: %v", err)})
			break
		}
		// The share of the block rides on the first request of the turn: the
		// request where the memory was read, and the one the metric prices.
		if !shared && a.turnMemory != "" {
			shared = true
			if reporter, ok := a.cfg.Memory.(ContextReporter); ok {
				reporter.ContextShare(turnID, plan.PromptTokens)
			}
		}
		report, verdict := a.analyze(plan)
		a.emit(protocol.EventRequestReport, protocol.RequestReportData{Report: report})
		if verdict == "block" {
			a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: "request blocked by pre-flight analytics"})
			break
		}

		a.emit(protocol.EventTurnStart, nil)
		assistant, calls, usage, done, err := a.streamTurn(ctx, plan)
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: fmt.Sprintf("model call: %v", err)})
			break
		}
		if done.Error != "" {
			// The endpoint failed inside a stream it opened: the answer is
			// partial, and the reason is the user's to see, not only the
			// model's. A stream that broke with no call asked for leaves the
			// run with nothing on screen but this line.
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: done.Error})
		}
		assistantEntry, err := a.appendMessageEntry(assistant)
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
			break
		}
		after := ""
		if assistantEntry != nil {
			after = assistantEntry.ID
		}
		stop := stopReason(calls)
		reason, cut := cutTurn(done)
		if cut {
			// A stream that broke off or hit its token ceiling leaves tool
			// calls half-written: none runs, each one gets its result, and
			// the turn ends here rather than asking a cut answer for more.
			// The endpoint's own words reach the client as an error above; an
			// answer the endpoint stopped itself has none. answerUnrun speaks
			// for the calls it answers, so the note covers a turn cut with none.
			if len(calls) == 0 {
				if note := cutNote(done); note != "" {
					a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: note})
				}
			}
			a.answerUnrun(calls, reason)
			stop = done.FinishReason
			if stop == "" {
				stop = "error"
			}
		} else if len(calls) > 0 {
			a.executeTools(ctx, calls, after)
		}

		a.addUsage(usage)
		a.calibrate(plan, usage)
		a.recordUsage(plan, usage)
		a.emit(protocol.EventTurnEnd, protocol.TurnEndData{StopReason: stop, Usage: usagePayload(usage)})
		a.emit(protocol.EventCacheReport, protocol.CacheReportData{Usage: usagePayload(usage)})
		// The hook is swapped from another goroutine (/advisor on|off), so the
		// read takes the lock like the write does.
		if hook := a.turnEndHook(); hook != nil {
			willContinue := len(calls) > 0 && !cut
			if !willContinue && !cut && len(calls) == 0 {
				// A pending steer, a completion note or a retry for an empty
				// answer all start another model call, so the turn is not
				// final even with no tool calls.
				willContinue = a.pendingSteers() || a.completionNote(assistant.Content) != "" ||
					(strings.TrimSpace(assistant.Content) == "" && emptyAnswers < emptyAnswerRetries)
			}
			hook(willContinue)
		}
		if cut {
			break
		}
		if len(calls) == 0 {
			// A steer that landed while the model wrote its final answer is
			// still the user's instruction: it starts the next turn instead
			// of waiting for a prompt that may never come.
			if a.pendingSteers() {
				continue
			}
			// Work the model left open on the list calls the run back with the
			// list in the tail. The budget of notes belongs to the reminders:
			// when they run out, the run ends.
			if note := a.completionNote(assistant.Content); note != "" {
				a.pendingTail = note

				continue
			}
			// The answer text is the only part of a turn a client shows as the
			// reply: a stream that carried thinking and no content ends the run
			// on a block the user never asked for. The model is asked again, in
			// bounded steps, for the text it left out.
			if strings.TrimSpace(assistant.Content) == "" {
				if emptyAnswers < emptyAnswerRetries {
					emptyAnswers++
					a.pendingTail = emptyAnswerNote

					continue
				}

				a.emit(protocol.EventLog, protocol.LogData{
					Level:   "warn",
					Message: fmt.Sprintf("the model stopped with no answer text after %d attempts, so the run ended", emptyAnswers),
				})
			}

			break
		}
	}

	// The memory block belongs to the prompt that asked for it: a run that ends
	// leaves it behind, so the next prompt reads its own.
	a.turnMemory = ""

	a.emit(protocol.EventAgentEnd, nil)
	a.emit(protocol.EventAgentSettled, nil)
	return ctx.Err() == nil
}

func (a *Agent) finishRun() {
	a.mu.Lock()
	a.running = false
	a.cancel = nil
	// A swap asked for while the turn ran lands here, so the next request
	// carries the new prompt without the client having to abort.
	if a.pending != nil {
		a.setProjectLocked(*a.pending)
		a.pending = nil
	}
	a.mu.Unlock()
	a.emitQueue()
}

// streamTurn performs one model call and streams its events. The endpoint is
// asked for its rates while the call runs, so a client shows the speed of the
// request in flight, and once more when it ends: the engine writes the rates of
// a request into its gauges as the request finishes.
func (a *Agent) streamTurn(ctx context.Context, plan prompt.Plan) (provider.Message, []provider.ToolCall, provider.Usage, provider.Event, error) {
	stopPolling := a.pollSpeed(ctx, plan.Model)
	defer stopPolling()

	stream, err := a.cfg.Provider.Stream(ctx, provider.Request{
		Model:          plan.Model,
		System:         plan.System,
		Messages:       requestMessages(plan),
		Tools:          a.cfg.Tools.Specs(),
		MaxTokens:      plan.Model.MaxOutput,
		PrefixMessages: a.cfg.PrefixMessages,
	})
	if err != nil {
		return provider.Message{}, nil, provider.Usage{}, provider.Event{}, err
	}
	a.budget(ctx).add()

	var (
		text           strings.Builder
		thinking       strings.Builder
		calls          []provider.ToolCall
		reasoningItems []json.RawMessage
		usage          provider.Usage
		done           provider.Event
		// measured is the rate the stream itself reported: the reading of an
		// endpoint ksh cannot probe, preferred over the last probe answer.
		measured *provider.Speed
	)
	// progress counts the arguments of each call the model is writing, keyed
	// by call id, so a client can watch a long call grow.
	progress := map[string]*toolCallProgress{}

	for ev := range stream {
		switch ev.Type {
		case provider.EventDelta:
			if ev.Text != "" {
				text.WriteString(ev.Text)
				a.emit(protocol.EventTextDelta, protocol.TextDeltaData{Text: ev.Text})
			}
			if ev.Thinking != "" {
				thinking.WriteString(ev.Thinking)
				a.emit(protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: ev.Thinking})
			}
			if len(ev.Reasoning) > 0 {
				reasoningItems = append(reasoningItems, ev.Reasoning)
			}
			if ev.Error != "" {
				a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: ev.Error})
			}
		case provider.EventToolCallDelta:
			a.reportToolCallProgress(progress, ev.ToolCall)
		case provider.EventToolCall:
			calls = append(calls, ev.ToolCall)
		case provider.EventUsage:
			usage = ev.Usage
			if ev.Speed.PrefillTokS > 0 || ev.Speed.DecodeTokS > 0 {
				measured = &ev.Speed
			}
		case provider.EventDone:
			done = ev
		}
	}

	assistant := provider.Message{
		Role:           provider.RoleAssistant,
		Content:        text.String(),
		Thinking:       thinking.String(),
		ToolCalls:      calls,
		ReasoningItems: reasoningItems,
	}
	if len(reasoningItems) > 0 {
		assistant.ReasoningModel = plan.Model.ID
	}
	a.emit(protocol.EventMessageEnd, nil)
	if measured != nil {
		a.mu.Lock()
		a.speed = *measured
		a.mu.Unlock()
		a.emit(protocol.EventSpeedReport, protocol.SpeedReportData{
			Model:       plan.Model.ID,
			PrefillTokS: measured.PrefillTokS,
			DecodeTokS:  measured.DecodeTokS,
			Source:      measured.Source,
		})
	} else {
		a.reportSpeed(ctx, plan.Model)
	}
	return assistant, calls, usage, done, nil
}

// pollSpeed reads the endpoint rates on a ticker for as long as a turn runs,
// and returns the function that stops the reader. A provider type with no
// speed endpoint starts nothing: the status line keeps what it already has.
func (a *Agent) pollSpeed(ctx context.Context, model provider.Model) func() {
	if a.speedProbe(model) == nil {
		return func() {}
	}

	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(speedPollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.reportSpeed(ctx, model)
			}
		}
	}()

	return func() {
		cancel()
		<-done
	}
}

// reportSpeed reads the rates once and emits them when the endpoint answered
// with numbers. A reading that produced none leaves the last one on screen: a
// metrics endpoint that is briefly unreachable must not blank the status line.
func (a *Agent) reportSpeed(ctx context.Context, model provider.Model) {
	probe := a.speedProbe(model)
	if probe == nil {
		return
	}
	speed, err := probe(ctx, model)
	if err != nil {
		a.emitCtx(ctx, protocol.EventLog, protocol.LogData{
			Level:   "warn",
			Message: fmt.Sprintf("reading endpoint speeds: %v", err),
		})
		return
	}
	if speed.PrefillTokS == 0 && speed.DecodeTokS == 0 {
		return
	}

	a.mu.Lock()
	a.speed = speed
	a.mu.Unlock()
	a.emitCtx(ctx, protocol.EventSpeedReport, protocol.SpeedReportData{
		Model:       model.ID,
		PrefillTokS: speed.PrefillTokS,
		DecodeTokS:  speed.DecodeTokS,
		Source:      speed.Source,
	})
}

// speedProbe returns the reader for a model, or nil when the agent cannot read
// rates: the probe has to be wired and the provider type has to have an
// endpoint ksh knows.
func (a *Agent) speedProbe(model provider.Model) SpeedProbe {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.cfg.Speed == nil || !provider.SupportsSpeed(model) {
		return nil
	}

	return a.cfg.Speed
}

// reportToolCallProgress forwards one argument fragment as the call growing:
// payload newline is the escape \n, so the line count reads the escape; a
// payload of N breaks is N+1 lines.
func (a *Agent) reportToolCallProgress(progress map[string]*toolCallProgress, call provider.ToolCall) {
	key := call.ID
	if key == "" {
		key = call.Name
	}
	seen, ok := progress[key]
	if !ok {
		seen = &toolCallProgress{}
		progress[key] = seen
	}

	raw := string(call.Args)
	seen.args.WriteString(raw)
	seen.lines += strings.Count(raw, `\n`)

	a.emit(protocol.EventToolCallDelta, protocol.ToolCallDeltaData{
		ID:    call.ID,
		Name:  call.Name,
		Bytes: seen.args.Len(),
		Lines: seen.lines + 1,
		Args:  seen.args.String(),
	})
}

func (a *Agent) executeTools(ctx context.Context, calls []provider.ToolCall, after string) {
	for i, call := range calls {
		if ctx.Err() != nil {
			// Every call the model asked for gets a result, aborted ones too:
			// an assistant message with unanswered calls makes the endpoint
			// reject every later request of the session.
			a.answerUnrun(calls[i:], abortedResult)
			return
		}
		a.emit(protocol.EventToolStart, protocol.ToolStartData{ID: call.ID, Name: call.Name, Args: call.Args})

		result := a.runTool(ctx, call, after)
		a.observe(call.Name, result)
		if err := a.appendMessage(provider.Message{
			Role:       provider.RoleTool,
			ToolCallID: call.ID,
			Name:       call.Name,
			Content:    result.Content,
			Images:     result.Images,
		}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		}
		a.emit(protocol.EventToolEnd, protocol.ToolEndData{
			ID:      call.ID,
			Name:    call.Name,
			Content: result.Content,
			IsError: result.IsError,
			Images:  imageRefs(result.Images),
		})
	}
}

// observe hands one finished result to the reminders.
func (a *Agent) observe(name string, result tools.Result) {
	if a.cfg.Reminders == nil {
		return
	}

	a.cfg.Reminders.Observe(name, isMutation(name, result), result.Path)
}

// completionNote asks the reminders for the note that continues a run which
// stopped with open work. "" means the run ends here.
func (a *Agent) completionNote(final string) string {
	if a.cfg.Reminders == nil {
		return ""
	}

	return a.cfg.Reminders.Completion(final)
}

// answerUnrun records a result for tool calls that were not run, so the
// history stays one the endpoint accepts, and says why on the log.
func (a *Agent) answerUnrun(calls []provider.ToolCall, reason string) {
	for _, call := range calls {
		if err := a.appendMessage(provider.Message{
			Role:       provider.RoleTool,
			ToolCallID: call.ID,
			Name:       call.Name,
			Content:    reason,
		}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		}
	}
	if len(calls) > 0 {
		a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: reason})
	}
}

func (a *Agent) runTool(ctx context.Context, call provider.ToolCall, after string) tools.Result {
	tool, ok := a.cfg.Tools.Get(call.Name)
	if !ok {
		return tools.Result{Content: fmt.Sprintf("unknown tool %q", call.Name), IsError: true}
	}

	// A child run's activity is a visual artifact of the turn, not a message for
	// the model. Keep its lines so a reloaded session draws the same child block.
	var activity strings.Builder
	isChild := false
	emit := func(chunk string) {
		if !isChild {
			if ev, ok := protocol.ParseChildActivity(chunk); ok && ev.Kind == protocol.ActivityHead {
				isChild = true
			}
		}
		if isChild {
			activity.WriteString(chunk)
		}
		a.emit(protocol.EventToolUpdate, protocol.ToolUpdateData{ID: call.ID, Text: chunk})
	}
	result, err := tool.Execute(ctx, call.Args, emit)
	if isChild && activity.Len() > 0 {
		a.recordActivity(after, call.ID, activity.String())
	}
	if err != nil {
		return tools.Result{Content: fmt.Sprintf("tool %s failed: %v", call.Name, err), IsError: true}
	}

	// A changed file is checked before the model reads the result: the point
	// of the hook is that errors reach the same turn as the edit.
	if result.Path != "" && a.cfg.Notify != nil && !result.IsError {
		if report := a.cfg.Notify.FileChanged(ctx, result.Path); report != "" {
			result.Content += "\n\n" + report
		}
	}
	// Compaction runs on the finished result, checks included: the model must
	// see one text, not a compacted body with a report bolted on after it.
	if a.cfg.Optimize != nil {
		result.Content = a.cfg.Optimize.Compact(call.Name, call.Args, result.Content)
	}

	// A mutation closes with the note that keeps the run moving. The result is
	// the message the model answers next, and this is where the instruction
	// reaches a model that reads it as a turn of the user.
	if isMutation(call.Name, result) {
		result.Content += "\n\n" + continueNote
	}

	return result
}

func (a *Agent) buildPlan() (prompt.Plan, error) {
	return a.buildPlanDrain(true)
}

func (a *Agent) buildPlanNoDrain() (prompt.Plan, error) {
	return a.buildPlanDrain(false)
}

func (a *Agent) buildPlanDrain(drain bool) (prompt.Plan, error) {
	// A note the loop left for this request outranks the standing tail: it is
	// the answer to what the model just did, the standing tail is not.
	tail := a.pendingTail
	if drain {
		a.pendingTail = ""
		if injected := a.drainTailNotes(); len(injected) > 0 {
			tail = joinTail(tail, strings.Join(injected, "\n\n"))
		}
	}
	if tail == "" && a.cfg.Tail != nil {
		tail = a.cfg.Tail()
	}
	// The project memory rides every request of the turn, ahead of whatever note
	// the loop left: it is reference data for the turn, not an answer to the last
	// tool result, and a request without it would ask the model to work without
	// what the project taught it.
	if a.turnMemory != "" {
		tail = joinTail(a.turnMemory, tail)
	}
	plan, err := a.cfg.Compiler.Compile(a.cfg.Tools.Specs(), a.session().Messages(), tail)
	if err != nil {
		return prompt.Plan{}, err
	}
	plan.Prefix = a.cfg.Prefix

	return plan, nil
}

// joinTail puts two tail notes into one, the standing one first. An empty half
// is left out, so a request that has only one note carries it alone.
func joinTail(first, second string) string {
	switch {
	case first == "":
		return second
	case second == "":
		return first
	default:
		return first + "\n\n" + second
	}
}
func (a *Agent) analyze(plan prompt.Plan) (json.RawMessage, string) {
	if a.cfg.Analyze == nil {
		return nil, "ok"
	}
	return a.cfg.Analyze(plan)
}

// budget returns the model-call budget of a run: the one the context carries
// wins, so a child run shares the counter its parent built.
func (a *Agent) budget(ctx context.Context) *Budget {
	if budget := BudgetFrom(ctx); budget != nil {
		return budget
	}

	return a.cfg.Budget
}

func (a *Agent) appendMessage(msg provider.Message) error {
	_, err := a.appendMessageEntry(msg)
	return err
}

// appendMessageEntry returns the entry so the caller can anchor an artifact to
// the message a tool call belongs to.
func (a *Agent) appendMessageEntry(msg provider.Message) (*session.Entry, error) {
	sess := a.session()
	if sess == nil {
		return nil, fmt.Errorf("appending session message: no active session")
	}
	entry, err := sess.AppendMessage(msg)
	if err != nil {
		return nil, fmt.Errorf("appending session message: %w", err)
	}
	return entry, nil
}

// recordActivity stores one child run's activity beside the history, so a
// reloaded session can draw the block the live run showed.
func (a *Agent) recordActivity(after, callID, stream string) {
	sess := a.session()
	if sess == nil {
		return
	}
	if after == "" {
		after = sess.LastMessageID()
	}
	data, err := json.Marshal(protocol.ActivityArtifactData{CallID: callID, Stream: stream})
	if err != nil {
		return
	}
	if _, err := sess.AppendArtifact(protocol.ArtifactActivity, after, data); err != nil {
		a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
	}
}

func (a *Agent) drainSteers() {
	a.mu.Lock()
	steers := a.steers
	a.steers = nil
	a.mu.Unlock()
	if len(steers) == 0 {
		return
	}
	a.emitQueue()

	for _, item := range steers {
		if err := a.appendMessage(provider.Message{
			Role:    provider.RoleUser,
			Content: item.Text,
			Images:  item.Images,
		}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		}
	}
}

// pendingSteers reports whether a steer is waiting for the next turn.
func (a *Agent) pendingSteers() bool {
	a.mu.Lock()
	defer a.mu.Unlock()

	return len(a.steers) > 0
}

// calibrate folds the measured prompt size of a finished request into the
// compiler's token factor. The engine counted the tokens of this exact request,
// so the pair (estimate, measurement) is the only calibration available offline.
func (a *Agent) calibrate(plan prompt.Plan, usage provider.Usage) {
	if a.cfg.Compiler == nil {
		return
	}
	a.cfg.Compiler.Calibrate(plan.RawPromptTokens, usage.PromptTokens)
}

func (a *Agent) addUsage(usage provider.Usage) {
	a.mu.Lock()
	a.usage.PromptTokens += usage.PromptTokens
	a.usage.CompletionTokens += usage.CompletionTokens
	a.usage.CacheReadTokens += usage.CacheReadTokens
	a.usage.CacheWriteTokens += usage.CacheWriteTokens
	a.mu.Unlock()
}

func (a *Agent) emitQueue() {
	a.mu.Lock()
	data := protocol.QueueUpdateData{Steer: len(a.steers), FollowUp: len(a.followUps)}
	a.mu.Unlock()
	a.emit(protocol.EventQueueUpdate, data)
}

func (a *Agent) emit(typ string, data any) {
	event, err := protocol.NewEvent(typ, data)
	if err != nil {
		return
	}
	a.events <- *event
}

// emitCtx emits from a goroutine that can be cancelled: a writer that blocks on
// a full event channel would otherwise keep the goroutine alive past the turn
// that started it.
func (a *Agent) emitCtx(ctx context.Context, typ string, data any) {
	event, err := protocol.NewEvent(typ, data)
	if err != nil {
		return
	}

	select {
	case <-ctx.Done():
	case a.events <- *event:
	}
}

// imageRefs describes attachments for a client: names, types and payload sizes,
// never the bytes, which the session file already carries.
func imageRefs(images []provider.Image) []protocol.ImageRef {
	if len(images) == 0 {
		return nil
	}

	refs := make([]protocol.ImageRef, 0, len(images))
	for _, image := range images {
		refs = append(refs, protocol.ImageRef{
			Filename: image.Filename,
			MIME:     image.MIME,
			Bytes:    len(image.DataB64),
		})
	}

	return refs
}

// joinQueued folds the follow-up messages drained after a run into the one
// message that starts the next: their texts in order, their attachments kept.
func joinQueued(items []queued) queued {
	texts := make([]string, 0, len(items))
	var images []provider.Image
	for _, item := range items {
		texts = append(texts, item.Text)
		images = append(images, item.Images...)
	}

	return queued{Text: strings.Join(texts, "\n"), Images: images}
}

// cutTurn reports whether the model's stream ended before the answer was
// complete, with the result every requested call gets in that case. Tool
// calls from a cut stream carry half-written arguments, and running them
// would hand a tool malformed input the model never sent.
func cutTurn(done provider.Event) (string, bool) {
	switch {
	case done.Error != "":
		return "[error: this call did not run. " + done.Error + " The partial answer above is all the model produced.]", true
	case done.FinishReason == finishLength:
		return "[error: this call did not run: the answer hit max_tokens before the arguments were complete. Write less text before the calls, or send one call at a time.]", true
	case done.FinishReason == finishContentFilter:
		return "[error: this call did not run: the endpoint stopped the answer with finish_reason " + finishContentFilter + ".]", true
	}
	return "", false
}

// cutNote is the one line a client shows for a turn the endpoint stopped
// itself. The tool results carry the longer instruction meant for the model.
func cutNote(done provider.Event) string {
	switch done.FinishReason {
	case finishLength:
		return "the answer hit the output token limit, so the turn stopped"
	case finishContentFilter:
		return "the endpoint stopped the answer with a content filter, so the turn stopped"
	}

	return ""
}

func stopReason(calls []provider.ToolCall) string {
	if len(calls) > 0 {
		return "tool_calls"
	}
	return "stop"
}

func usagePayload(usage provider.Usage) json.RawMessage {
	raw, err := json.Marshal(usage)
	if err != nil {
		return nil
	}
	return raw
}

// requestMessages is the message list of one request: the history, plus the
// tail note as a trailing user message. The tail is the volatile layer of the
// request and it is never persisted, so a note rides exactly one call.
func requestMessages(plan prompt.Plan) []provider.Message {
	if plan.Tail == "" {
		return plan.History
	}

	messages := make([]provider.Message, 0, len(plan.History)+1)
	messages = append(messages, plan.History...)

	return append(messages, provider.Message{Role: provider.RoleUser, Content: plan.Tail})
}

// isMutation is the harness's notion of a change the model made: a result that
// names a file changed it, and a bash run can change files without saying so.
func isMutation(name string, result tools.Result) bool {
	return !result.IsError && (result.Path != "" || name == "bash")
}

// projectName is the name a client shows for the project the agent runs on: the
// last element of the root the prompt compiler was built for. A project switch
// swaps the compiler, so the name follows the switch with no state of its own.
func projectName(compiler *prompt.Compiler) string {
	root := projectRoot(compiler)
	if root == "" {
		return ""
	}
	return filepath.Base(root)
}

// projectRoot is the full directory the prompt compiler was built for.
func projectRoot(compiler *prompt.Compiler) string {
	if compiler == nil {
		return ""
	}
	return compiler.Root()
}
