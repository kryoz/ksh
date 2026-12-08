// Package core runs the agent loop: compile the request, call the model,
// execute requested tools, repeat, and stream events to clients.
package core

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// eventBuffer bounds the event channel; the transport drains it continuously.
const eventBuffer = 256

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

// Config wires one agent.
type Config struct {
	Model    provider.Model
	Provider provider.Provider
	Session  *session.Session
	Tools    *tools.Registry
	Compiler *prompt.Compiler
	Analyze  Analyzer
	Notify   Notifier
	Tail     func() string
}

// State is the snapshot clients poll with get_state.
type State struct {
	Model       string         `json:"model"`
	SessionPath string         `json:"session_path"`
	Running     bool           `json:"running"`
	Steer       int            `json:"steer"`
	FollowUp    int            `json:"follow_up"`
	Usage       provider.Usage `json:"usage"`
}

// toolCallProgress is how much of a tool call the model has written so far.
type toolCallProgress struct {
	bytes int
	lines int
}

// Agent owns one session and its run loop.
type Agent struct {
	cfg    Config
	events chan protocol.Event

	mu        sync.Mutex
	running   bool
	cancel    context.CancelFunc
	steers    []string
	followUps []string
	usage     provider.Usage
}

// New returns an agent bound to the given session.
func New(cfg Config) *Agent {
	return &Agent{
		cfg:    cfg,
		events: make(chan protocol.Event, eventBuffer),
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
		SessionPath: a.cfg.Session.Path(),
		Running:     a.running,
		Steer:       len(a.steers),
		FollowUp:    len(a.followUps),
		Usage:       a.usage,
	}
}

// Prompt starts a run, or steers the running one.
func (a *Agent) Prompt(ctx context.Context, text string) error {
	a.mu.Lock()
	if a.running {
		a.steers = append(a.steers, text)
		a.mu.Unlock()
		a.emitQueue()
		return nil
	}
	a.running = true
	runCtx, cancel := context.WithCancel(ctx)
	a.cancel = cancel
	a.mu.Unlock()

	a.emitQueue()
	go a.run(runCtx, cancel, text)
	return nil
}

// Steer queues a mid-run instruction for the next turn boundary.
func (a *Agent) Steer(text string) {
	a.mu.Lock()
	a.steers = append(a.steers, text)
	a.mu.Unlock()
	a.emitQueue()
}

// FollowUp queues a message to run after the current run settles.
func (a *Agent) FollowUp(text string) {
	a.mu.Lock()
	a.followUps = append(a.followUps, text)
	a.mu.Unlock()
	a.emitQueue()
}

// Abort cancels the running turn.
func (a *Agent) Abort() {
	a.mu.Lock()
	cancel := a.cancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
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
	a.emit(protocol.EventModelChange, protocol.ModelChangeData{Model: model.ID})
}

// Tools returns the active tool registry.
func (a *Agent) Tools() *tools.Registry {
	return a.cfg.Tools
}

// Session returns the session the agent writes to.
func (a *Agent) Session() *session.Session {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.Session
}

// SetSession swaps the session the agent writes to and resets the usage
// counters, which describe the conversation that is being replaced. The caller
// owns the lifecycle of both files: closing the old one is not this method's
// business, because a client may still be reading it.
func (a *Agent) SetSession(sess *session.Session) {
	a.mu.Lock()
	a.cfg.Session = sess
	a.usage = provider.Usage{}
	a.mu.Unlock()
}

// session returns the active session for internal use. Every read of the
// field goes through it, so a session swap cannot race a running turn.
func (a *Agent) session() *session.Session {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.cfg.Session
}

// Preview compiles the request for the current session and runs the
// pre-flight analyzer without calling the model. It backs analyze_request.
func (a *Agent) Preview() (json.RawMessage, string, error) {
	plan, err := a.buildPlan()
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

func (a *Agent) run(ctx context.Context, cancel context.CancelFunc, initial string) {
	defer cancel()

	text := initial
	for {
		if ctx.Err() != nil {
			a.emit(protocol.EventAgentEnd, nil)
			a.emit(protocol.EventAgentSettled, nil)
			a.finishRun()
			return
		}
		if !a.runOnce(ctx, text) {
			a.finishRun()
			return
		}

		a.mu.Lock()
		next := a.followUps
		a.followUps = nil
		a.mu.Unlock()
		if len(next) == 0 {
			a.finishRun()
			return
		}
		a.emitQueue()
		text = strings.Join(next, "\n")
	}
}

// runOnce runs one prompt to completion. It returns false when the context
// was cancelled and the agent should stop.
func (a *Agent) runOnce(ctx context.Context, text string) bool {
	a.emit(protocol.EventAgentStart, nil)

	if text != "" {
		if err := a.appendMessage(provider.Message{Role: provider.RoleUser, Content: text}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
			a.emit(protocol.EventAgentEnd, nil)
			a.emit(protocol.EventAgentSettled, nil)
			return false
		}
	}

	for ctx.Err() == nil {
		a.drainSteers()

		plan, err := a.buildPlan()
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: fmt.Sprintf("compiling request: %v", err)})
			break
		}
		report, verdict := a.analyze(plan)
		a.emit(protocol.EventRequestReport, protocol.RequestReportData{Report: report})
		if verdict == "block" {
			a.emit(protocol.EventLog, protocol.LogData{Level: "warn", Message: "request blocked by pre-flight analytics"})
			break
		}

		a.emit(protocol.EventTurnStart, nil)
		assistant, calls, usage, err := a.streamTurn(ctx, plan)
		if err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: fmt.Sprintf("model call: %v", err)})
			break
		}
		if err := a.appendMessage(assistant); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
			break
		}
		if len(calls) > 0 {
			a.executeTools(ctx, calls)
		}

		a.addUsage(usage)
		a.emit(protocol.EventTurnEnd, protocol.TurnEndData{StopReason: stopReason(calls), Usage: usagePayload(usage)})
		a.emit(protocol.EventCacheReport, protocol.CacheReportData{Usage: usagePayload(usage)})

		if len(calls) == 0 {
			break
		}
	}

	a.emit(protocol.EventAgentEnd, nil)
	a.emit(protocol.EventAgentSettled, nil)
	return ctx.Err() == nil
}

func (a *Agent) finishRun() {
	a.mu.Lock()
	a.running = false
	a.cancel = nil
	a.mu.Unlock()
	a.emitQueue()
}

// streamTurn performs one model call and streams its events.
func (a *Agent) streamTurn(ctx context.Context, plan prompt.Plan) (provider.Message, []provider.ToolCall, provider.Usage, error) {
	stream, err := a.cfg.Provider.Stream(ctx, provider.Request{
		Model:     plan.Model,
		System:    plan.System,
		Messages:  plan.History,
		Tools:     a.cfg.Tools.Specs(),
		MaxTokens: plan.Model.MaxOutput,
	})
	if err != nil {
		return provider.Message{}, nil, provider.Usage{}, err
	}

	var (
		text     strings.Builder
		thinking strings.Builder
		calls    []provider.ToolCall
		usage    provider.Usage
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
			if ev.Error != "" {
				a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: ev.Error})
			}
		case provider.EventToolCallDelta:
			a.reportToolCallProgress(progress, ev.ToolCall)
		case provider.EventToolCall:
			calls = append(calls, ev.ToolCall)
		case provider.EventUsage:
			usage = ev.Usage
		}
	}

	assistant := provider.Message{
		Role:      provider.RoleAssistant,
		Content:   text.String(),
		ToolCalls: calls,
	}
	a.emit(protocol.EventMessageEnd, nil)
	return assistant, calls, usage, nil
}

// reportToolCallProgress forwards one argument fragment as the running size of
// its call. Arguments arrive as JSON, where a payload newline is the escape \n,
// so the line count reads the escape; a payload of N breaks is N+1 lines.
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
	seen.bytes += len(raw)
	seen.lines += strings.Count(raw, `\n`)

	a.emit(protocol.EventToolCallDelta, protocol.ToolCallDeltaData{
		ID:    call.ID,
		Name:  call.Name,
		Bytes: seen.bytes,
		Lines: seen.lines + 1,
	})
}

func (a *Agent) executeTools(ctx context.Context, calls []provider.ToolCall) {
	for _, call := range calls {
		if ctx.Err() != nil {
			return
		}
		a.emit(protocol.EventToolStart, protocol.ToolStartData{ID: call.ID, Name: call.Name, Args: call.Args})

		result := a.runTool(ctx, call)
		if err := a.appendMessage(provider.Message{
			Role:       provider.RoleTool,
			ToolCallID: call.ID,
			Name:       call.Name,
			Content:    result.Content,
		}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		}
		a.emit(protocol.EventToolEnd, protocol.ToolEndData{
			ID:      call.ID,
			Name:    call.Name,
			Content: result.Content,
			IsError: result.IsError,
		})
	}
}

func (a *Agent) runTool(ctx context.Context, call provider.ToolCall) tools.Result {
	tool, ok := a.cfg.Tools.Get(call.Name)
	if !ok {
		return tools.Result{Content: fmt.Sprintf("unknown tool %q", call.Name), IsError: true}
	}

	emit := func(chunk string) {
		a.emit(protocol.EventToolUpdate, protocol.ToolUpdateData{ID: call.ID, Text: chunk})
	}
	result, err := tool.Execute(ctx, call.Args, emit)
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

	return result
}

func (a *Agent) buildPlan() (prompt.Plan, error) {
	tail := ""
	if a.cfg.Tail != nil {
		tail = a.cfg.Tail()
	}
	return a.cfg.Compiler.Compile(a.cfg.Tools.Specs(), a.session().Messages(), tail)
}

func (a *Agent) analyze(plan prompt.Plan) (json.RawMessage, string) {
	if a.cfg.Analyze == nil {
		return nil, "ok"
	}
	return a.cfg.Analyze(plan)
}

func (a *Agent) appendMessage(msg provider.Message) error {
	if _, err := a.session().AppendMessage(msg); err != nil {
		return fmt.Errorf("appending session message: %w", err)
	}
	return nil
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

	for _, text := range steers {
		if err := a.appendMessage(provider.Message{Role: provider.RoleUser, Content: text}); err != nil {
			a.emit(protocol.EventLog, protocol.LogData{Level: "error", Message: err.Error()})
		}
	}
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
