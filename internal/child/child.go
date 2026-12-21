package child

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// sessionExt is the file extension of a session file, the same one the app uses
// for a project family.
const sessionExt = ".jsonl"

// Options are the parts a child run needs that the parent does not hand over by
// itself: the project location and the hooks the run reports through.
type Options struct {
	// Root is the project directory.
	Root string
	// GlobalDir and ProjectDir are the prompt slot directories, used to resolve
	// the role file of the run.
	GlobalDir  string
	ProjectDir string
	// SessionsDir is where child session files live: the role's directory
	// beside the parent session file, so a child transcript is never mistaken
	// for a conversation.
	SessionsDir string
	// Analyze is the pre-flight analyzer of the child run, so K014 fires on a
	// request whose boundary the engine did not confirm. Nil leaves the child
	// requests unanalyzed.
	Analyze core.Analyzer
	// Notify is the post-edit check hook of the run: a role that edits gets
	// the same check the parent's edit gets. Nil leaves edits unchecked.
	Notify core.Notifier
	// Optimize compacts the tool results of the run the way the parent's
	// results are compacted. Nil leaves every result as the tool wrote it.
	Optimize core.Optimizer
}

// RunOption tunes one run.
type RunOption func(*runSettings)

// runSettings is what a caller tunes about a single run.
type runSettings struct {
	emit func(string)
}

// Result is what one child run reports back to the parent.
type Result struct {
	// Role is the name of the role the run took.
	Role string
	// Mode is the mode the run used, declared to the model in the result.
	Mode string
	// PrefixPinned says the engine confirmed the shared boundary.
	PrefixPinned bool
	// PrefixReason says why the boundary is not held.
	PrefixReason string
	// OwnContext says the run read its own system prompt: there was no shared
	// prefix to pin, and the report says so instead of reporting a missed pin.
	OwnContext bool
	// Requests counts the model calls the run made.
	Requests int
	// Tokens are the prompt and completion tokens the run spent.
	PromptTokens     int
	CompletionTokens int
	// BudgetExhausted marks a run that stopped on its budget, not on an answer.
	BudgetExhausted bool
	// Cancelled marks a run the parent's context ended: the report is partial
	// and the edits a work role made are already in the project.
	Cancelled bool
	// Report is the child's final message, cut to the configured limit.
	Report string
	// SessionPath is the child session file.
	SessionPath string
}

// Runner builds and runs a child agent on the parent's prefix, under one role.
type Runner struct {
	parent  *core.Agent
	role    Role
	cfg     Config
	opts    Options
	probe   func(context.Context, provider.Model) (provider.PrefixSupport, error)
	clock   func() time.Time
	timeout time.Duration
}

// New returns a runner for one parent agent and one role. The probe is the
// shared-prefix capability check; nil uses the provider probe.
func New(parent *core.Agent, role Role, cfg Config, opts Options, probe func(context.Context, provider.Model) (provider.PrefixSupport, error)) *Runner {
	if probe == nil {
		probe = provider.ProbePrefixSupport
	}
	cfg = cfg.Normalized()

	return &Runner{
		parent:  parent,
		role:    role,
		cfg:     cfg,
		opts:    opts,
		probe:   probe,
		clock:   time.Now,
		timeout: time.Duration(cfg.PrefixSupportMs) * time.Millisecond,
	}
}

// WithEmit streams the activity of one run to the caller as lines: the parent's
// tool call shows what the child is doing while it runs. Nil keeps the run
// silent, which is what a client that shows only the report asks for.
func WithEmit(emit func(string)) RunOption {
	return func(s *runSettings) { s.emit = emit }
}

// Config returns the configuration the runner runs under.
func (r *Runner) Config() Config {
	return r.cfg
}

// Run starts one child run and returns its report. Cancelling ctx kills the
// child run: a parent that aborts does not leave a child burning requests.
func (r *Runner) Run(ctx context.Context, goal, scope, report string, opts ...RunOption) (Result, error) {
	settings := runSettings{}
	for _, opt := range opts {
		opt(&settings)
	}
	activity := newStream(settings.emit)
	if strings.TrimSpace(goal) == "" {
		return Result{}, fmt.Errorf("%s goal is required", r.role.Name)
	}
	if r.cfg.Mode == ModeClone {
		return Result{}, fmt.Errorf("%s mode %q is not implemented: the child runs on an empty history", r.role.Name, ModeClone)
	}

	support := r.prefixSupport(ctx)
	role, err := r.role.Head(r.opts.GlobalDir, r.opts.ProjectDir)
	if err != nil {
		return Result{}, fmt.Errorf("reading the %s role: %w", r.role.Name, err)
	}
	first := r.firstMessage(role, goal, scope, report)

	parentCompiler := r.parent.Compiler()
	if parentCompiler == nil {
		return Result{}, fmt.Errorf("the parent agent has no prompt compiler to share")
	}
	// A role that shares the prefix reads the same prompt files on the parent's
	// frozen stamp, so the shared prefix is byte-identical and the provider cache
	// holds. A role that owns its context replaces the system prompt with its own
	// text and pays for that prompt: it is smaller than the parent's, and the run
	// is not asked to obey instructions written for a coding agent.
	promptOpts := parentCompiler.ChildOptions()
	if r.role.OwnContext {
		promptOpts.RoleSystem = role
	}
	compiler := prompt.New(promptOpts)
	// The anchor registry lives for one run: the right to edit a file does not
	// outlive the run that earned it, so a later run cannot undo an earlier one.
	anchors := anchor.NewRegistry()
	registry := r.childRegistry(anchors)
	sess, err := session.Open(r.sessionPath())
	if err != nil {
		return Result{}, err
	}
	defer func() { _ = sess.Close() }()

	budget := &core.Budget{Limit: r.cfg.BudgetRequests}
	agent := core.New(core.Config{
		Model:          r.parent.Model(),
		Provider:       r.parent.Provider(),
		Session:        sess,
		Tools:          registry,
		Compiler:       compiler,
		Analyze:        r.opts.Analyze,
		Notify:         r.opts.Notify,
		Optimize:       r.opts.Optimize,
		PrefixMessages: prefixBoundary(),
		Prefix:         r.pin(support),
	})

	runCtx, stopBudget := core.WithBudget(ctx, budget)
	defer stopBudget()
	activity.head(r.role.Name, r.cfg.Mode)
	settled := drain(agent.Events(), activity)

	if err := agent.Prompt(runCtx, first); err != nil {
		return Result{}, fmt.Errorf("starting %s run: %w", r.role.Name, err)
	}
	r.wait(ctx, agent, settled)
	// A run the parent's context ended leaves its report and its edits behind:
	// the parent has to read that the run stopped short, not that it answered.
	cancelled := ctx.Err() != nil

	usage := agent.State().Usage
	result := Result{
		Role:             r.role.Name,
		Mode:             r.cfg.Mode,
		PrefixPinned:     support.Supported,
		PrefixReason:     support.Reason,
		OwnContext:       r.role.OwnContext,
		Requests:         budget.Used(),
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		BudgetExhausted:  budget.Exhausted(),
		Cancelled:        cancelled,
		Report:           truncate(lastAssistant(agent.Messages()), r.cfg.ReportMaxChars),
		SessionPath:      sess.Path(),
	}
	if result.Report == "" {
		result.Report = fmt.Sprintf("the %s run produced no report.", r.role.Name)
	}

	return result, nil
}

// prefixSupport asks the endpoint whether it holds a pinned boundary. The check
// is bounded by its own timeout, and a check that did not happen is reported as
// words, never as a confirmed pin. A role that owns its context has no boundary
// to pin: asking would report a miss the run never had.
func (r *Runner) prefixSupport(ctx context.Context) provider.PrefixSupport {
	if r.role.OwnContext {
		return provider.PrefixSupport{
			Reason: "the " + r.role.Name + " role runs on its own context: the parent's prefix is not shared",
		}
	}

	model := r.parent.Model()
	if model.Provider == "fake" {
		return provider.PrefixSupport{Reason: "the fake provider has no prefix cache to pin"}
	}

	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()

	support, err := r.probe(ctx, model)
	if err != nil {
		return provider.PrefixSupport{Reason: fmt.Sprintf("the capability check failed: %v", err)}
	}

	return support
}

// pin is the shared-boundary declaration of the request. A role that owns its
// context declares no child boundary at all: the rule that flags an unpinned
// child request has nothing to say about a run that never shared a prefix.
func (r *Runner) pin(support provider.PrefixSupport) prompt.PrefixPin {
	if r.role.OwnContext {
		return prompt.PrefixPin{}
	}

	return prompt.PrefixPin{Child: true, Confirmed: support.Supported, Reason: support.Reason}
}

// firstMessage is the child's first user message: the goal, the scope, the form
// of the report. A role that shares the parent's prefix rides in this message,
// because its text must not enter the system prompt the parent shares. A role
// that owns its context is already the system prompt and is not repeated here.
func (r *Runner) firstMessage(role, goal, scope, report string) string {
	parts := make([]string, 0, 4)
	if !r.role.OwnContext {
		parts = append(parts, role)
	}
	parts = append(parts, "GOAL\n"+strings.TrimSpace(goal))
	if text := strings.TrimSpace(scope); text != "" {
		parts = append(parts, "SCOPE\n"+text)
	}
	if text := strings.TrimSpace(report); text != "" {
		parts = append(parts, "REPORT FORM\n"+text)
	}

	return strings.Join(parts, "\n\n")
}

// childRegistry builds the tool list of the run. A role that shares the parent's
// prefix keeps the parent's schema whole and answers a tool it may not run with
// a refusal: the schema is the first layer of the shared prefix, and any cut of
// it voids the cache. A role that owns its context is offered only the tools it
// may run: its schema is its own, so a stub the model must not call is noise it
// pays for on every request.
func (r *Runner) childRegistry(anchors *anchor.Registry) *tools.Registry {
	parent := r.parent.Tools()
	items := make([]tools.Tool, 0, len(parent.Names()))

	for _, spec := range parent.Specs() {
		if tool, ok := r.childTool(spec.Name, anchors); ok {
			items = append(items, tool)

			continue
		}
		if r.role.OwnContext {
			continue
		}
		items = append(items, refused{spec: spec, text: r.role.Refusal(spec.Name)})
	}

	return tools.NewRegistry(items...)
}

// childTool returns the child instance of an allowed tool. Tools that carry
// the right to edit are rebuilt on the run's own anchor registry, so a
// child read cannot serve an edit the parent has the right to make.
// Everything else is stateless between runs and keeps the parent's instance,
// which is also the one that carries the backends the harness may not have.
func (r *Runner) childTool(name string, anchors *anchor.Registry) (tools.Tool, bool) {
	if !r.role.Allows(name) {
		return nil, false
	}
	parent, ok := r.parent.Tools().Get(name)
	if !ok {
		return nil, false
	}

	switch name {
	case "read":
		// The child reads images with the parent's capability: the run shares the
		// parent's model, so the same vision flag decides.
		return tools.NewRead(r.opts.Root, anchors).
			WithVision(func() bool { return provider.SupportsVision(r.parent.Model()) }), true
	case "grep":
		return tools.NewGrep(r.opts.Root, "", anchors), true
	case "replace":
		return tools.NewReplace(r.opts.Root, anchors), true
	case "replace_match":
		return tools.NewReplaceMatch(r.opts.Root, anchors), true
	case "insert":
		return tools.NewInsert(r.opts.Root, anchors), true
	case "undo_last_change":
		return tools.NewUndo(r.opts.Root, anchors), true
	case "write":
		return tools.NewWrite(r.opts.Root, anchors), true
	default:
		return parent, true
	}
}

// sessionPath names a child session file: the role's directory of the
// project's session family, named after the project so a run is traceable to
// the project that asked for it.
func (r *Runner) sessionPath() string {
	dir := r.opts.SessionsDir
	if dir == "" {
		dir = filepath.Dir(r.parent.Session().Path())
	}
	sum := sha256.Sum256([]byte(r.opts.Root))
	stamp := r.clock().UTC().Format("20060102-150405.000")

	return filepath.Join(dir, r.role.Name,
		fmt.Sprintf("%s-%s-%s%s", r.role.Name, hex.EncodeToString(sum[:4]), stamp, sessionExt))
}

// wait blocks until the child run settles. A cancelled parent aborts the child
// and waits for it to settle, so no child outlives the call that asked for it.
func (r *Runner) wait(ctx context.Context, agent *core.Agent, settled chan struct{}) {
	select {
	case <-settled:
	case <-ctx.Done():
		agent.Abort()
		<-settled
	}
}

// prefixBoundary is the pinned boundary of a child request: the system message
// is the whole shared part, and the child history starts empty.
func prefixBoundary() int {
	return 1
}

// refused is a tool the child sees in its schema and cannot execute. The schema
// stays, the execution does not.
type refused struct {
	spec provider.ToolSpec
	text string
}

// Name implements tools.Tool.
func (t refused) Name() string {
	return t.spec.Name
}

// Description implements tools.Tool.
func (t refused) Description() string {
	return t.spec.Description
}

// Schema implements tools.Tool.
func (t refused) Schema() json.RawMessage {
	return t.spec.Parameters
}

// Execute implements tools.Tool. The refusal is a tool result, not an error out
// of the run: the model reads it and keeps working with the tools it has.
func (t refused) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (tools.Result, error) {
	return tools.Result{Content: t.text, IsError: true}, nil
}

// drain consumes an event stream so a run never blocks on a full buffer, and
// closes the returned channel when the run settles. The loop ends on the settled
// event: a goroutine that outlived the run would leak one per child call.
func drain(events <-chan protocol.Event, activity *stream) chan struct{} {
	settled := make(chan struct{})

	go func() {
		for event := range events {
			activity.event(event)
			if event.Type == protocol.EventAgentSettled {
				close(settled)

				return
			}
		}
	}()

	return settled
}

// lastAssistant returns the final report text of a run: the last assistant
// message that says something.
func lastAssistant(messages []provider.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		msg := messages[i]
		if msg.Role == provider.RoleAssistant && strings.TrimSpace(msg.Content) != "" {
			return strings.TrimSpace(msg.Content)
		}
	}

	return ""
}

// truncate cuts a report to the configured character budget. The cut walks
// back to a line end inside the first half, so a report never ends mid-sentence
// when a line boundary was available.
func truncate(text string, maxChars int) string {
	if maxChars <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	cut := maxChars
	for i := maxChars - 1; i >= maxChars/2; i-- {
		if runes[i] == '\n' {
			cut = i

			break
		}
	}

	return string(runes[:cut]) + "\n\n[report cut to the configured limit]"
}
