package research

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

// readOnlyTools are the tools a research run may execute. Everything else the
// parent offers stays in the child's tool schema and refuses to run: the schema
// is the first layer of the cached prefix, so cutting a tool out of it would
// void the cache the whole mode exists to save.
var readOnlyTools = map[string]bool{
	"read":            true,
	"grep":            true,
	"find":            true,
	"lsp_diagnostics": true,
	"web_fetch":       true,
	"web_search":      true,
}

// sessionExt is the file extension of a session file, the same one the app uses
// for a project family.
const sessionExt = ".jsonl"

// refusalText is what a refused tool call answers.
const refusalText = `[E_READONLY] research runs are read-only: this tool does not execute here. ` +
	`Answer from what read, grep, find, lsp_diagnostics, web_fetch and web_search give you.`

// refusalDepth is the answer of the research tool inside a child run: a child
// does not spawn a grandchild.
const refusalDepth = `[E_READONLY] research runs are one level deep: this run has no research tool.`

// Options are the parts a child run needs that the parent does not hand over by
// itself: the project location and the sources of the read-only tools.
type Options struct {
	// Root is the project directory.
	Root string
	// GlobalDir and ProjectDir are the prompt slot directories, used to resolve
	// the researcher role file.
	GlobalDir  string
	ProjectDir string
	// SessionsDir is where child session files live: the research directory
	// beside the parent session file, so a research transcript is never
	// mistaken for a conversation.
	SessionsDir string
	// Anchors is the child anchor registry, kept apart from the parent's so a
	// child read cannot serve an edit the parent has the right to make.
	Anchors *anchor.Registry
	// Diagnostics and Web are the sources of the read-only tools that need a
	// backend. Nil leaves those tools refusing, as they do for the parent.
	Diagnostics tools.DiagnosticSource
	Web         tools.WebSource
	// Analyze is the pre-flight analyzer of the child run, so K014 fires on a
	// research request whose boundary the engine did not confirm. Nil leaves the
	// child requests unanalyzed.
	Analyze core.Analyzer
}

// Result is what one research run reports back to the parent.
type Result struct {
	// Mode is the mode the run used, declared to the model in the result.
	Mode string
	// PrefixPinned says the engine confirmed the shared boundary.
	PrefixPinned bool
	// PrefixReason says why the boundary is not held.
	PrefixReason string
	// Requests counts the model calls the run made.
	Requests int
	// Tokens are the prompt and completion tokens the run spent.
	PromptTokens     int
	CompletionTokens int
	// BudgetExhausted marks a run that stopped on its budget, not on an answer.
	BudgetExhausted bool
	// Report is the child's final message, cut to the configured limit.
	Report string
	// SessionPath is the child session file.
	SessionPath string
}

// Runner builds and runs a child research agent on the parent's prefix.
type Runner struct {
	parent  *core.Agent
	cfg     Config
	opts    Options
	probe   func(context.Context, provider.Model) (provider.PrefixSupport, error)
	clock   func() time.Time
	timeout time.Duration
}

// New returns a runner for one parent agent. The probe is the shared-prefix
// capability check; nil uses the provider probe.
func New(parent *core.Agent, cfg Config, opts Options, probe func(context.Context, provider.Model) (provider.PrefixSupport, error)) *Runner {
	if probe == nil {
		probe = provider.ProbePrefixSupport
	}
	cfg = cfg.Normalized()

	return &Runner{
		parent:  parent,
		cfg:     cfg,
		opts:    opts,
		probe:   probe,
		clock:   time.Now,
		timeout: time.Duration(cfg.PrefixSupportMs) * time.Millisecond,
	}
}

// Config returns the configuration the runner runs under.
func (r *Runner) Config() Config {
	return r.cfg
}

// Run starts one research run and returns its report. Cancelling ctx kills the
// child run: a parent that aborts does not leave a child burning requests.
func (r *Runner) Run(ctx context.Context, goal, scope, report string) (Result, error) {
	if strings.TrimSpace(goal) == "" {
		return Result{}, fmt.Errorf("research goal is required")
	}
	if r.cfg.Mode == ModeClone {
		return Result{}, fmt.Errorf("research mode %q is not implemented: the child runs on an empty history", ModeClone)
	}

	support := r.prefixSupport(ctx)
	first, err := r.firstMessage(goal, scope, report)
	if err != nil {
		return Result{}, err
	}

	parentCompiler := r.parent.Compiler()
	if parentCompiler == nil {
		return Result{}, fmt.Errorf("the parent agent has no prompt compiler to share")
	}
	// The child compiler reads the same prompt files on the parent's frozen
	// stamp, so the shared prefix is byte-identical and the provider cache holds.
	compiler := prompt.New(parentCompiler.ChildOptions())
	registry := r.childRegistry()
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
		PrefixMessages: prefixBoundary(),
		Prefix: prompt.PrefixPin{
			Research:  true,
			Confirmed: support.Supported,
			Reason:    support.Reason,
		},
	})

	runCtx, stopBudget := core.WithBudget(ctx, budget)
	defer stopBudget()
	settled := drain(agent.Events())

	if err := agent.Prompt(runCtx, first); err != nil {
		return Result{}, fmt.Errorf("starting research run: %w", err)
	}
	r.wait(ctx, agent, settled)

	usage := agent.State().Usage
	result := Result{
		Mode:             r.cfg.Mode,
		PrefixPinned:     support.Supported,
		PrefixReason:     support.Reason,
		Requests:         budget.Used(),
		PromptTokens:     usage.PromptTokens,
		CompletionTokens: usage.CompletionTokens,
		BudgetExhausted:  budget.Exhausted(),
		Report:           truncate(lastAssistant(agent.Messages()), r.cfg.ReportMaxChars),
		SessionPath:      sess.Path(),
	}
	if result.Report == "" {
		result.Report = "the research run produced no report."
	}

	return result, nil
}

// prefixSupport asks the endpoint whether it holds a pinned boundary. The check
// is bounded by its own timeout, and a check that did not happen is reported as
// words, never as a confirmed pin.
func (r *Runner) prefixSupport(ctx context.Context) provider.PrefixSupport {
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

// firstMessage is the child's first user message: the researcher role, then the
// goal. The role lives here and not in a system layer, so the system prompt
// stays byte-identical to the parent's.
func (r *Runner) firstMessage(goal, scope, report string) (string, error) {
	role, err := prompt.ResearchRole(r.opts.GlobalDir, r.opts.ProjectDir)
	if err != nil {
		return "", fmt.Errorf("reading the researcher role: %w", err)
	}

	parts := []string{role, "GOAL\n" + strings.TrimSpace(goal)}
	if text := strings.TrimSpace(scope); text != "" {
		parts = append(parts, "SCOPE\n"+text)
	}
	if text := strings.TrimSpace(report); text != "" {
		parts = append(parts, "REPORT FORM\n"+text)
	}

	return strings.Join(parts, "\n\n"), nil
}

// childRegistry keeps the parent's tool list whole and refuses the writes.
func (r *Runner) childRegistry() *tools.Registry {
	parent := r.parent.Tools()
	items := make([]tools.Tool, 0, len(parent.Names()))

	for _, spec := range parent.Specs() {
		if tool, ok := r.readOnlyTool(spec.Name); ok {
			items = append(items, tool)

			continue
		}
		items = append(items, refused{spec: spec})
	}

	return tools.NewRegistry(items...)
}

// readOnlyTool returns the child instance of an allowed tool, built on the
// child's own anchor registry. A tool the child cannot build keeps the parent's
// instance: every tool that needs a backend the harness does not have is
// read-only by nature.
func (r *Runner) readOnlyTool(name string) (tools.Tool, bool) {
	if !readOnlyTools[name] {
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
		return tools.NewRead(r.opts.Root, r.opts.Anchors).
			WithVision(func() bool { return provider.SupportsVision(r.parent.Model()) }), true
	case "grep":
		return tools.NewGrep(r.opts.Root, "", r.opts.Anchors), true
	case "find":
		return tools.NewFind(r.opts.Root, ""), true
	case "lsp_diagnostics":
		if r.opts.Diagnostics == nil {
			return parent, true
		}

		return tools.NewDiagnostics(r.opts.Root, r.opts.Diagnostics), true
	case "web_fetch":
		if r.opts.Web == nil {
			return parent, true
		}

		return tools.NewWebFetch(r.opts.Web), true
	case "web_search":
		if r.opts.Web == nil {
			return parent, true
		}

		return tools.NewWebSearch(r.opts.Web), true
	default:
		return parent, true
	}
}

// sessionPath names a child session file: the research directory of the
// project's session family, named after the project so a run is traceable to
// the project that asked for it.
func (r *Runner) sessionPath() string {
	dir := r.opts.SessionsDir
	if dir == "" {
		dir = filepath.Dir(r.parent.Session().Path())
	}
	sum := sha256.Sum256([]byte(r.opts.Root))
	stamp := r.clock().UTC().Format("20060102-150405.000")

	return filepath.Join(dir, "research",
		fmt.Sprintf("research-%s-%s%s", hex.EncodeToString(sum[:4]), stamp, sessionExt))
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
	text := refusalText
	if t.spec.Name == "research" {
		text = refusalDepth
	}

	return tools.Result{Content: text, IsError: true}, nil
}

// drain consumes an event stream so a run never blocks on a full buffer, and
// closes the returned channel when the run settles. The loop ends on the settled
// event: a goroutine that outlived the run would leak one per research call.
func drain(events <-chan protocol.Event) chan struct{} {
	settled := make(chan struct{})

	go func() {
		for event := range events {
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
