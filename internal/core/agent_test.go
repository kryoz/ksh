package core_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

func TestAgentTextRun(t *testing.T) {
	t.Parallel()

	agent, sess, fake := newAgent(t, []([]provider.Event){
		provider.TextTurn("hello", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	}, nil)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	if got := eventTypes(events); !strings.Contains(got, protocol.EventAgentStart) ||
		!strings.Contains(got, protocol.EventTextDelta) ||
		!strings.Contains(got, protocol.EventTurnEnd) ||
		!strings.Contains(got, protocol.EventCacheReport) ||
		!strings.Contains(got, protocol.EventAgentEnd) {
		t.Fatalf("event types = %s", got)
	}

	messages := sess.Messages()
	if len(messages) != 2 {
		t.Fatalf("session messages = %+v, want user and assistant", messages)
	}
	if messages[0].Content != "hi" || messages[1].Content != "hello" {
		t.Fatalf("session messages = %+v", messages)
	}

	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(calls))
	}
	if !strings.Contains(calls[0].System, "project system prompt") {
		t.Fatalf("system prompt = %q", calls[0].System)
	}
	if len(calls[0].Messages) != 1 || calls[0].Messages[0].Content != "hi" {
		t.Fatalf("provider messages = %+v", calls[0].Messages)
	}

	state := agent.State()
	if state.Usage.PromptTokens != 10 || state.Usage.CompletionTokens != 2 {
		t.Fatalf("usage = %+v", state.Usage)
	}
	if state.Running {
		t.Fatal("State().Running = true after settle")
	}
}

// TestStateProjectRoot checks that get_state carries the full root beside the
// display name: a client that addresses commands with the name would resolve
// it against the server working directory and double the last element.
func TestStateProjectRoot(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "file body\n")
	agent, _, _ := newAgentWithFile(t, dir, nil, nil)
	state := agent.State()
	if state.Project != filepath.Base(dir) {
		t.Fatalf("State().Project = %q, want the directory name", state.Project)
	}
	if state.ProjectRoot != dir {
		t.Fatalf("State().ProjectRoot = %q, want %q", state.ProjectRoot, dir)
	}
}

func TestAgentToolRun(t *testing.T) {
	t.Parallel()

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	agent, sess, fake := newAgent(t, []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{PromptTokens: 20, CompletionTokens: 3}),
		provider.TextTurn("done", provider.Usage{PromptTokens: 30, CompletionTokens: 4}),
	}, nil)

	if err := agent.Prompt(context.Background(), "read a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	got := eventTypes(events)
	if !strings.Contains(got, protocol.EventToolStart) || !strings.Contains(got, protocol.EventToolEnd) {
		t.Fatalf("event types = %s, want tool events", got)
	}

	messages := sess.Messages()
	if len(messages) != 4 {
		t.Fatalf("session messages = %d, want 4: %+v", len(messages), messages)
	}
	toolMsg := messages[2]
	if toolMsg.Role != provider.RoleTool || toolMsg.ToolCallID != "c1" {
		t.Fatalf("tool message = %+v", toolMsg)
	}
	if !strings.Contains(toolMsg.Content, "file body") {
		t.Fatalf("tool content = %q", toolMsg.Content)
	}

	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	last := calls[1].Messages
	if len(last) == 0 || last[len(last)-1].Role != provider.RoleTool {
		t.Fatalf("second request tail = %+v, want tool result", last)
	}
	if len(calls[0].Tools) == 0 {
		t.Fatal("tools were not sent to the model")
	}
}

// TestAgentCompactsToolResult pins the optimizer hook: what the model reads is
// what the optimizer returned, and the tool result in the session is that same
// text, not the raw output.
func TestAgentCompactsToolResult(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "a.txt", "file body\n")

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	optimizer := &stubOptimizer{}
	agent, sess, _ := newAgentWith(t, dir, []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	}, nil, optimizer)

	if err := agent.Prompt(context.Background(), "read a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	messages := sess.Messages()
	if len(messages) != 4 {
		t.Fatalf("session messages = %d, want 4", len(messages))
	}
	toolMsg := messages[2]
	if !strings.HasPrefix(toolMsg.Content, "[compacted read] ") {
		t.Fatalf("tool content = %q, want the compacted result", toolMsg.Content)
	}
	if !strings.Contains(toolMsg.Content, "file body") {
		t.Fatalf("tool content = %q, want the body kept inside the compacted result", toolMsg.Content)
	}
	if len(optimizer.seen) != 1 || optimizer.seen[0] != "read" {
		t.Fatalf("optimizer saw %v, want one read call", optimizer.seen)
	}
}

// stubOptimizer marks the results it compacts, so the test can see which tools
// the hook ran on.
type stubOptimizer struct {
	seen []string
}

func (s *stubOptimizer) Compact(tool string, args json.RawMessage, content string) string {
	s.seen = append(s.seen, tool)

	return "[compacted " + tool + "] " + content
}

// TestAgentMutationResultCarriesTheContinuationLine pins the note a mutation
// closes with: a tool result is the message the model answers next, and a model
// that reads it as a turn of the user stops to narrate it. A read result and a
// refused edit carry nothing.
func TestAgentMutationResultCarriesTheContinuationLine(t *testing.T) {
	t.Parallel()

	readCall := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	body := anchor.Allocate([]string{"file body"}).Anchors()[0]
	editArgs := func(from, to, text string) json.RawMessage {
		return json.RawMessage(`{"path":"a.txt","remove_from":"` + from + `","remove_to":"` + to + `","text":"` + text + `"}`)
	}
	editCall := provider.ToolCall{ID: "c2", Name: "edit", Args: editArgs(body, body, `edited body\n`)}
	staleCall := provider.ToolCall{ID: "c2", Name: "edit", Args: editArgs("zzzzz", "zzzzz", `x\n`)}

	cases := []struct {
		name  string
		calls []provider.ToolCall
		want  bool
	}{
		{name: "read", calls: []provider.ToolCall{readCall}, want: false},
		{name: "edit", calls: []provider.ToolCall{readCall, editCall}, want: true},
		{name: "refused edit", calls: []provider.ToolCall{readCall, staleCall}, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			writeFile(t, dir, "a.txt", "file body\n")

			turns := make([]([]provider.Event), 0, len(tc.calls)+1)
			for _, call := range tc.calls {
				turns = append(turns, provider.ToolTurn("", call, provider.Usage{}))
			}
			turns = append(turns, provider.TextTurn("done", provider.Usage{}))

			agent, sess, _ := newAgentWith(t, dir, turns, nil, nil)
			if err := agent.Prompt(context.Background(), "work on a.txt"); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			collect(t, agent, protocol.EventAgentSettled)

			var result provider.Message
			for _, msg := range sess.Messages() {
				if msg.Role == provider.RoleTool {
					result = msg
				}
			}
			got := strings.Contains(result.Content, "make the next tool call now")
			if got != tc.want {
				t.Fatalf("tool result carries the note = %v, want %v: %q", got, tc.want, result.Content)
			}
		})
	}
}

// TestAgentToolCallProgress checks that argument fragments reach the client as
// the growing size of one call: without it a long write is a minute of silence.
func TestAgentToolCallProgress(t *testing.T) {
	t.Parallel()

	first := json.RawMessage(`{"pa`)
	second := json.RawMessage(`th":"a.txt","x":"l1\n`)
	third := json.RawMessage(`l2"}`)
	deltas := func() []provider.Event {
		return []provider.Event{
			{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{ID: "c1", Name: "read", Args: first}},
			{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{ID: "c1", Name: "read", Args: second}},
			{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{ID: "c1", Name: "read", Args: third}},
			{Type: provider.EventToolCall, ToolCall: provider.ToolCall{
				ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt","x":"l1\nl2"}`),
			}},
		}
	}

	agent, _, _ := newAgent(t, []([]provider.Event){
		deltas(),
		provider.TextTurn("done", provider.Usage{}),
	}, nil)

	if err := agent.Prompt(context.Background(), "read a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	var got []protocol.ToolCallDeltaData
	for _, event := range events {
		if event.Type != protocol.EventToolCallDelta {
			continue
		}
		var data protocol.ToolCallDeltaData
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatalf("decoding a tool call delta: %v", err)
		}
		got = append(got, data)
	}

	// The counts and the arguments accumulate over fragments, and a JSON payload
	// newline is the escape \n, so one escape makes two lines.
	want := []protocol.ToolCallDeltaData{
		{ID: "c1", Name: "read", Bytes: len(first), Lines: 1, Args: string(first)},
		{ID: "c1", Name: "read", Bytes: len(first) + len(second), Lines: 2, Args: string(first) + string(second)},
		{ID: "c1", Name: "read", Bytes: len(first) + len(second) + len(third), Lines: 2,
			Args: string(first) + string(second) + string(third)},
	}
	if len(got) != len(want) {
		t.Fatalf("deltas = %+v, want %d", got, len(want))
	}
	for i, wantDelta := range want {
		if got[i] != wantDelta {
			t.Fatalf("delta[%d] = %+v, want %+v", i, got[i], wantDelta)
		}
	}
}

// TestAgentAnchoredEditRun drives the full anchored cycle the model is given:
// read serves a row, replace addresses it by anchor, the file changes.
func TestAgentAnchoredEditRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")
	target := filepath.Join(dir, "a.txt")

	read := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	anchor := anchor.Allocate([]string{"file body"}).Anchors()[0]
	edit := provider.ToolCall{
		ID:   "c2",
		Name: "edit",
		Args: json.RawMessage(`{"path":"a.txt","remove_from":"` + anchor + `","remove_to":"` + anchor + `","text":"edited body\n"}`),
	}

	agent, _, _ := newAgentWithFile(t, dir, []([]provider.Event){
		provider.ToolTurn("reading", read, provider.Usage{}),
		provider.ToolTurn("editing", edit, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	}, nil)

	if err := agent.Prompt(context.Background(), "edit a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	raw, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("reading the edited file: %v", err)
	}
	if string(raw) != "edited body\n" {
		t.Fatalf("file = %q, want the anchored edit applied", string(raw))
	}
}

func TestAgentBlockedByAnalytics(t *testing.T) {
	t.Parallel()

	analyze := func(prompt.Plan) (json.RawMessage, string) {
		return json.RawMessage(`{"verdict":"block"}`), "block"
	}
	agent, sess, fake := newAgent(t, []([]provider.Event){
		provider.TextTurn("should not run", provider.Usage{}),
	}, analyze)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	if len(fake.Calls()) != 0 {
		t.Fatalf("provider calls = %d, want 0 for a blocked request", len(fake.Calls()))
	}
	if !strings.Contains(eventTypes(events), protocol.EventRequestReport) {
		t.Fatalf("event types = %s, want request_report", eventTypes(events))
	}
	var logged string
	for _, ev := range events {
		if ev.Type == protocol.EventLog {
			var data protocol.LogData
			if err := json.Unmarshal(ev.Data, &data); err == nil {
				logged += data.Message
			}
		}
	}
	if !strings.Contains(logged, "blocked") {
		t.Fatalf("log messages = %q, want a blocked notice", logged)
	}
	if len(sess.Messages()) != 1 {
		t.Fatalf("session messages = %+v, want only the user message", sess.Messages())
	}
}

// TestAgentCalibratesWindowShare pins the loop the status bar depends on: the
// prompt count the engine measured calibrates the estimate, so the report of the
// next request shows the window share as the engine counts it.
func TestAgentCalibratesWindowShare(t *testing.T) {
	t.Parallel()

	// The engine claims a prompt twice the size of the bytes/4 estimate.
	analyze := func(plan prompt.Plan) (json.RawMessage, string) {
		raw, err := json.Marshal(analysis.Analyze(plan, analysis.Options{}))
		if err != nil {
			return nil, "ok"
		}
		return raw, "ok"
	}
	agent, _, _ := newAgent(t, []([]provider.Event){
		provider.TextTurn("first", provider.Usage{PromptTokens: 8192, CompletionTokens: 1}),
	}, analyze)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	raw, _, err := agent.Preview()
	if err != nil {
		t.Fatalf("Preview() error = %v", err)
	}
	var report analysis.Report
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report: %v", err)
	}
	if report.Totals.TokenFactor <= 1 {
		t.Fatalf("token factor = %v, want the measured ratio above 1", report.Totals.TokenFactor)
	}
	if report.Totals.PromptTokens < 4096 {
		t.Fatalf("prompt tokens = %d, want the calibrated size of the measured prompt",
			report.Totals.PromptTokens)
	}
}

func TestAgentSteerQueuedBeforeTheRunStarts(t *testing.T) {
	t.Parallel()

	agent, sess, _ := newAgent(t, []([]provider.Event){
		provider.TextTurn("first", provider.Usage{}),
	}, nil)

	agent.Steer("steered")
	if state := agent.State(); state.Steer != 1 {
		t.Fatalf("queue state = %+v, want the steer queued", state)
	}

	if err := agent.Prompt(context.Background(), "start"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	var contents []string
	for _, msg := range sess.Messages() {
		if msg.Role == provider.RoleUser {
			contents = append(contents, msg.Content)
		}
	}
	want := []string{"start", "steered"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("user messages = %v, want %v", contents, want)
	}
}

// TestAgentFollowUpJoinsOnlyARunningRun pins the promise a follow_up makes: the
// message joins the queue of a run that is in progress. On an idle agent there is
// no queue to join and the caller is told so, because a message left in a queue
// nobody drains answers the client with a run that never starts.
func TestAgentFollowUpJoinsOnlyARunningRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	gate := gateTool{entered: make(chan struct{}), release: make(chan struct{})}
	agent, sess := wireAgent(t, dir, provider.NewFake(
		provider.ToolTurn("working", provider.ToolCall{ID: "c1", Name: "gate", Args: json.RawMessage(`{}`)}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
		provider.TextTurn("after", provider.Usage{}),
	), nil, nil, gate)

	if agent.FollowUp("idle note") {
		t.Fatal("FollowUp() on an idle agent = queued, want the caller told to start a run")
	}
	if state := agent.State(); state.FollowUp != 0 {
		t.Fatalf("follow-up queue = %d, want nothing queued for a run that is not there", state.FollowUp)
	}

	if err := agent.Prompt(context.Background(), "start"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-gate.entered
	if !agent.FollowUp("and then some") {
		t.Fatal("FollowUp() during a run = refused, want the message queued")
	}
	close(gate.release)
	collect(t, agent, protocol.EventAgentSettled)
	collect(t, agent, protocol.EventAgentSettled)

	var contents []string
	for _, msg := range sess.Messages() {
		if msg.Role == provider.RoleUser {
			contents = append(contents, msg.Content)
		}
	}
	want := []string{"start", "and then some"}
	if strings.Join(contents, "|") != strings.Join(want, "|") {
		t.Fatalf("user messages = %v, want %v", contents, want)
	}
}

// TestAgentTrySetSessionRefusesARunningTurn pins the switch a session command
// makes: a file replaced under a running turn splits that turn's messages over
// two files, so the switch is refused while a turn runs and granted once it ends.
func TestAgentTrySetSessionRefusesARunningTurn(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	gate := gateTool{entered: make(chan struct{}), release: make(chan struct{})}
	agent, sess := wireAgent(t, dir, provider.NewFake(
		provider.ToolTurn("working", provider.ToolCall{ID: "c1", Name: "gate", Args: json.RawMessage(`{}`)}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	), nil, nil, gate)

	if err := agent.Prompt(context.Background(), "start"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-gate.entered

	busy, err := session.New(filepath.Join(dir, "busy.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open(busy) error = %v", err)
	}
	t.Cleanup(func() { _ = busy.Close() })

	if _, ok := agent.TrySetSession(busy); ok {
		t.Fatal("TrySetSession() during a turn = granted, want the switch refused")
	}
	if agent.Session() != sess {
		t.Fatal("the refused switch moved the agent off its session file")
	}

	close(gate.release)
	collect(t, agent, protocol.EventAgentSettled)

	idle, err := session.New(filepath.Join(dir, "idle.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open(idle) error = %v", err)
	}
	t.Cleanup(func() { _ = idle.Close() })

	previous, ok := agent.TrySetSession(idle)
	if !ok {
		t.Fatal("TrySetSession() on an idle agent = refused, want the switch granted")
	}
	if previous != sess {
		t.Fatalf("previous session = %v, want the file the agent wrote to", previous)
	}
	if agent.Session() != idle {
		t.Fatal("the granted switch did not move the agent to the new file")
	}
}

// TestAgentSetProjectDefersASwapMadeWhileRunning pins the deferral: a swap asked
// for during a turn keeps the request in flight on the parts it compiled with and
// lands when the run ends, so the client does not have to abort to change the
// prompt of the running session.
func TestAgentSetProjectDefersASwapMadeWhileRunning(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	other := t.TempDir()
	writeFile(t, other, "SYSTEM.md", "another project prompt")

	fake := provider.NewFake(
		provider.ToolTurn("working", provider.ToolCall{ID: "c1", Name: "gate", Args: json.RawMessage(`{}`)}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	)
	gate := gateTool{entered: make(chan struct{}), release: make(chan struct{})}
	agent, sess := wireAgent(t, dir, fake, nil, nil, gate)
	if err := agent.Prompt(context.Background(), "start"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-gate.entered

	next := prompt.New(prompt.Options{ProjectDir: other, ContextFiles: []string{}})
	if agent.SetProject(core.ProjectParts{Session: sess, Tools: agent.Tools(), Compiler: next}) {
		t.Fatal("SetProject() during a turn = in force, want it deferred to the end of the run")
	}

	close(gate.release)
	collect(t, agent, protocol.EventAgentSettled)

	if agent.Compiler() != next {
		t.Fatal("the deferred swap never landed after the run")
	}
	if got := fake.Calls()[0].System; !strings.Contains(got, "project system prompt") {
		t.Fatalf("the request in flight compiled %q, want the prompt it started with", got)
	}
}

func TestAgentSetModel(t *testing.T) {
	t.Parallel()

	agent, sess, _ := newAgent(t, nil, nil)
	agent.SetModel(provider.Model{ID: "qwen-flash", ContextWindow: 1000})

	if got := agent.State().Model; got != "qwen-flash" {
		t.Fatalf("State().Model = %q", got)
	}
	if got := sess.Model(); got != "qwen-flash" {
		t.Fatalf("session model = %q", got)
	}
}

func TestAgentAbortCancelsInFlightStream(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	backend := &gatingProvider{started: make(chan struct{}), release: make(chan struct{})}
	agent, _ := wireAgent(t, dir, backend, nil, nil)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-backend.started
	agent.Abort()
	if !agent.Aborted() {
		t.Fatal("Aborted() = false right after Abort during a live stream")
	}
	close(backend.release)
	collect(t, agent, protocol.EventAgentSettled)

	if agent.Running() {
		t.Fatal("State().Running = true after Abort")
	}
	if backend.calls != 1 {
		t.Fatalf("model calls = %d, want 1: an abort must not start another turn", backend.calls)
	}

	if err := agent.Prompt(context.Background(), "again"); err != nil {
		t.Fatalf("second Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)
	if agent.Aborted() {
		t.Fatal("Aborted() = true after a new run started")
	}
	if backend.calls != 2 {
		t.Fatalf("model calls = %d, want 2 after the new prompt", backend.calls)
	}
}

func TestAgentAbortCancelsInFlightTool(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	call := provider.ToolCall{ID: "c1", Name: "gate", Args: json.RawMessage(`{}`)}
	unrun := provider.ToolCall{ID: "c2", Name: "gate", Args: json.RawMessage(`{}`)}
	turn := []provider.Event{
		{Type: provider.EventToolCall, ToolCall: call},
		{Type: provider.EventToolCall, ToolCall: unrun},
		{Type: provider.EventDone, FinishReason: "tool_calls"},
	}
	backend := &scriptedProvider{turn: turn}
	entered := make(chan struct{})
	release := make(chan struct{})
	gate := gateTool{entered: entered, release: release}
	agent, sess := wireAgent(t, dir, backend, nil, nil, gate)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-entered
	agent.Abort()
	close(release)
	collect(t, agent, protocol.EventAgentSettled)

	if !agent.Aborted() {
		t.Fatal("Aborted() = false after Abort during a live tool call")
	}
	messages := sess.Messages()
	if len(messages) < 4 {
		t.Fatalf("session messages = %+v, want results for both tool calls", messages)
	}
	if !strings.HasPrefix(messages[3].Content, "[aborted: the run was cancelled before this call ran.]") {
		t.Fatalf("the unrun call got %q, want the aborted result", messages[3].Content)
	}
}

// scriptedProvider streams one turn exactly as given, done event included,
// so a test can cut the answer the way an endpoint does.
type scriptedProvider struct {
	turn  []provider.Event
	calls int
}

func (p *scriptedProvider) ID() string { return "scripted" }

func (p *scriptedProvider) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Event, error) {
	p.calls++
	out := make(chan provider.Event, len(p.turn)+1)
	for _, ev := range p.turn {
		out <- ev
	}
	close(out)
	return out, nil
}

// gatingProvider holds its first stream open until released, so a test can
// queue a steer while the model is writing its final answer.
type gatingProvider struct {
	started chan struct{}
	release chan struct{}
	calls   int
}

func (p *gatingProvider) ID() string { return "gating" }

func (p *gatingProvider) Stream(ctx context.Context, _ provider.Request) (<-chan provider.Event, error) {
	p.calls++
	out := make(chan provider.Event, 3)
	go func() {
		defer close(out)
		if p.calls == 1 {
			close(p.started)
			<-p.release
		}
		out <- provider.Event{Type: provider.EventDelta, Text: "answer"}
		out <- provider.Event{Type: provider.EventDone, FinishReason: "stop"}
	}()
	return out, nil
}

// cancelTool cancels the run from inside a tool, the way a user's abort
// lands in the middle of a tool turn.
type cancelTool struct{ cancel context.CancelFunc }

func (t cancelTool) Name() string { return "cancel_run" }

func (t cancelTool) Description() string { return "cancel the running turn" }

func (t cancelTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (t cancelTool) Execute(context.Context, json.RawMessage, func(string)) (tools.Result, error) {
	t.cancel()
	return tools.Result{Content: "cancelled"}, nil
}

// gateTool holds a tool turn open until the test releases it, so a caller can
// reach the agent while a run is in progress.
type gateTool struct {
	entered chan struct{}
	release chan struct{}
}

func (t gateTool) Name() string { return "gate" }

func (t gateTool) Description() string { return "hold the run open until released" }

func (t gateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{}}`)
}

func (t gateTool) Execute(ctx context.Context, _ json.RawMessage, _ func(string)) (tools.Result, error) {
	close(t.entered)
	select {
	case <-t.release:
		return tools.Result{Content: "released"}, nil
	case <-ctx.Done():
		return tools.Result{}, ctx.Err()
	}
}

func TestAgentUnrunToolCallsGetResults(t *testing.T) {
	t.Parallel()

	read := provider.ToolCall{ID: "call_read", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	cancelCall := provider.ToolCall{ID: "call_cancel", Name: "cancel_run", Args: json.RawMessage(`{}`)}
	cases := []struct {
		name     string
		turn     []provider.Event
		abort    bool
		wantStop string
		want     []string
	}{
		{
			name:     "max_tokens cut the arguments",
			turn:     []provider.Event{{Type: provider.EventToolCall, ToolCall: read}, {Type: provider.EventDone, FinishReason: "length"}},
			wantStop: "length",
			want:     []string{"[error: this call did not run: the answer hit max_tokens"},
		},
		{
			name:     "stream broke",
			turn:     []provider.Event{{Type: provider.EventToolCall, ToolCall: read}, {Type: provider.EventDone, Error: "the stream broke before the endpoint finished: unexpected EOF"}},
			wantStop: "error",
			want:     []string{"[error: this call did not run. the stream broke"},
		},
		{
			name:     "abort during the tool turn",
			turn:     []provider.Event{{Type: provider.EventToolCall, ToolCall: cancelCall}, {Type: provider.EventToolCall, ToolCall: read}, {Type: provider.EventDone, FinishReason: "stop"}},
			abort:    true,
			wantStop: "tool_calls",
			want:     []string{"cancelled", "[aborted: the run was cancelled before this call ran.]"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "SYSTEM.md", "project system prompt")
			writeFile(t, dir, "a.txt", "file body\n")

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var extra []tools.Tool
			if tc.abort {
				extra = append(extra, cancelTool{cancel: cancel})
			}
			backend := &scriptedProvider{turn: tc.turn}
			agent, sess := wireAgent(t, dir, backend, nil, nil, extra...)
			if err := agent.Prompt(ctx, "hi"); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			events := collect(t, agent, protocol.EventAgentSettled)

			if backend.calls != 1 {
				t.Fatalf("model calls = %d, want 1: a cut turn must not ask for another", backend.calls)
			}
			messages := sess.Messages()
			if len(messages) != 2+len(tc.want) {
				t.Fatalf("session messages = %+v, want user, assistant and %d results", messages, len(tc.want))
			}
			for i, prefix := range tc.want {
				if messages[2+i].Role != provider.RoleTool || !strings.HasPrefix(messages[2+i].Content, prefix) {
					t.Fatalf("result[%d] = %+v, want prefix %q", i, messages[2+i], prefix)
				}
			}
			if strings.Contains(strings.Join(messageTexts(messages), "\n"), "file body") {
				t.Fatal("the read tool ran although its call was not meant to run")
			}
			if stop := turnStop(events); stop != tc.wantStop {
				t.Fatalf("turn stop reason = %q, want %q", stop, tc.wantStop)
			}
		})
	}
}

// TestAgentReportsCutTurn pins what a user sees when a turn stops before the
// answer was complete: the run ends and the reason shows up as a log line, not
// as a silent stop.
func TestAgentReportsCutTurn(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		done      provider.Event
		wantLevel string
		wantText  string
		wantStop  string
	}{
		{
			name:      "the endpoint failed inside its own stream",
			done:      provider.Event{Type: provider.EventDone, Error: "the endpoint reported an error: model overloaded"},
			wantLevel: "error",
			wantText:  "model overloaded",
			wantStop:  "error",
		},
		{
			name:      "the answer hit the output token limit",
			done:      provider.Event{Type: provider.EventDone, FinishReason: "length"},
			wantLevel: "warn",
			wantText:  "output token limit",
			wantStop:  "length",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFile(t, dir, "SYSTEM.md", "project system prompt")

			backend := &scriptedProvider{turn: []provider.Event{
				{Type: provider.EventDelta, Text: "partial"},
				tc.done,
			}}
			agent, sess := wireAgent(t, dir, backend, nil, nil)
			if err := agent.Prompt(context.Background(), "hi"); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			events := collect(t, agent, protocol.EventAgentSettled)

			if backend.calls != 1 {
				t.Fatalf("model calls = %d, want 1: a cut turn ends the run", backend.calls)
			}
			var logged string
			for _, ev := range events {
				if ev.Type != protocol.EventLog {
					continue
				}
				var data protocol.LogData
				if err := json.Unmarshal(ev.Data, &data); err == nil && data.Level == tc.wantLevel {
					logged += data.Message
				}
			}
			if !strings.Contains(logged, tc.wantText) {
				t.Fatalf("%s log = %q, want the reason for the cut turn", tc.wantLevel, logged)
			}
			if stop := turnStop(events); stop != tc.wantStop {
				t.Fatalf("turn stop reason = %q, want %q", stop, tc.wantStop)
			}
			if messages := sess.Messages(); len(messages) != 2 || messages[1].Content != "partial" {
				t.Fatalf("session messages = %+v, want the user and the partial answer", messages)
			}
		})
	}
}

func TestAgentSteerDuringFinalAnswerStartsNextTurn(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	backend := &gatingProvider{started: make(chan struct{}), release: make(chan struct{})}
	agent, sess := wireAgent(t, dir, backend, nil, nil)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-backend.started
	agent.Steer("and then some")
	close(backend.release)
	collect(t, agent, protocol.EventAgentSettled)

	if backend.calls != 2 {
		t.Fatalf("model calls = %d, want 2: the steer starts the next turn", backend.calls)
	}
	texts := messageTexts(sess.Messages())
	want := []string{"hi", "answer", "and then some", "answer"}
	if strings.Join(texts, "|") != strings.Join(want, "|") {
		t.Fatalf("session texts = %q, want %q", texts, want)
	}
}

func messageTexts(messages []provider.Message) []string {
	texts := make([]string, 0, len(messages))
	for _, msg := range messages {
		texts = append(texts, msg.Content)
	}
	return texts
}

func turnStop(events []protocol.Event) string {
	for _, ev := range events {
		if ev.Type != protocol.EventTurnEnd {
			continue
		}
		var data protocol.TurnEndData
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			return ""
		}
		return data.StopReason
	}
	return ""
}

// TestAgentEmptyAnswerAsksAgain pins the shape of a turn the endpoint left with
// no answer text: the run asks the model again with the note in the tail, and a
// run that keeps getting none ends with a word to the user, not with a thinking
// block as the last thing on screen.
func TestAgentEmptyAnswerAsksAgain(t *testing.T) {
	t.Parallel()

	thinking := []provider.Event{
		{Type: provider.EventDelta, Thinking: "the answer, written where the user cannot read it"},
		{Type: provider.EventUsage, Usage: provider.Usage{CompletionTokens: 7}},
	}

	cases := []struct {
		name      string
		turns     []([]provider.Event)
		wantCalls int
		wantFinal string
		wantAsk   bool
		wantLog   string
	}{
		{
			name:      "the ask brings the answer back as text",
			turns:     [][]provider.Event{thinking, provider.TextTurn("the answer", provider.Usage{})},
			wantCalls: 2,
			wantFinal: "the answer",
			wantAsk:   true,
		},
		{
			name:      "a model that stays in the thinking channel ends with a notice",
			turns:     [][]provider.Event{thinking, thinking, thinking},
			wantCalls: 3,
			wantLog:   "no answer text",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			agent, sess, fake := newAgent(t, tc.turns, nil)

			if err := agent.Prompt(context.Background(), "hi"); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			events := collect(t, agent, protocol.EventAgentSettled)

			calls := fake.Calls()
			if len(calls) != tc.wantCalls {
				t.Fatalf("provider calls = %d, want %d", len(calls), tc.wantCalls)
			}
			messages := sess.Messages()
			if got := messages[len(messages)-1].Content; got != tc.wantFinal {
				t.Fatalf("last assistant message = %q, want %q", got, tc.wantFinal)
			}

			asked := ""
			if len(calls) > 1 {
				last := calls[1].Messages[len(calls[1].Messages)-1]
				if last.Role == provider.RoleUser {
					asked = last.Content
				}
			}
			if tc.wantAsk {
				if !strings.Contains(asked, "no answer text") {
					t.Fatalf("second request tail = %q, want the note asking for answer text", asked)
				}
				for _, msg := range messages {
					if strings.Contains(msg.Content, "no answer text") {
						t.Fatalf("session recorded the tail note: %+v", messages)
					}
				}
			}

			logged := ""
			for _, ev := range events {
				if ev.Type != protocol.EventLog {
					continue
				}
				var data protocol.LogData
				if err := json.Unmarshal(ev.Data, &data); err == nil {
					logged += data.Message
				}
			}
			if !strings.Contains(logged, tc.wantLog) {
				t.Fatalf("log messages = %q, want %q", logged, tc.wantLog)
			}
		})
	}
}

func TestAgentSessionChangeOnRotation(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fake := provider.NewFake(
		provider.TextTurn("one", provider.Usage{}),
		provider.TextTurn("two", provider.Usage{}),
		provider.TextTurn("three", provider.Usage{}),
	)
	agent, first := wireAgent(t, dir, fake, nil, nil)

	if err := agent.Prompt(context.Background(), "first"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)
	if strings.Contains(eventTypes(events), protocol.EventSessionChange) {
		t.Fatalf("initial session emitted session_change: %s", eventTypes(events))
	}

	second, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if !agent.TrySetProject(core.ProjectParts{
		Session:  second,
		Tools:    agent.Tools(),
		Compiler: agent.Compiler(),
	}) {
		t.Fatal("TrySetProject() = false")
	}

	if err := agent.Prompt(context.Background(), "review request"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events = collect(t, agent, protocol.EventAgentSettled)
	if got := eventTypes(events); !strings.Contains(got, protocol.EventSessionChange) {
		t.Fatalf("rotated session emitted no session_change: %s", got)
	}
	var announced string
	for _, ev := range events {
		if ev.Type != protocol.EventSessionChange {
			continue
		}
		var data protocol.SessionChangeData
		if err := json.Unmarshal(ev.Data, &data); err != nil {
			t.Fatalf("unmarshalling session_change: %v", err)
		}
		announced = data.SessionPath
	}
	if announced != second.Handle() || announced == first.Handle() {
		t.Fatalf("session_change path = %q, want %q", announced, second.Handle())
	}

	if err := agent.Prompt(context.Background(), "third"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events = collect(t, agent, protocol.EventAgentSettled)
	if strings.Contains(eventTypes(events), protocol.EventSessionChange) {
		t.Fatalf("same session emitted session_change twice: %s", eventTypes(events))
	}
}

func newAgent(t *testing.T, turns []([]provider.Event), analyze core.Analyzer) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	return newAgentWithFile(t, dir, turns, analyze)
}

// newAgentWithFile builds an agent over a directory that already holds the
// files under test, so a test can name the path the model edits.
func newAgentWithFile(t *testing.T, dir string, turns []([]provider.Event), analyze core.Analyzer) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	return newAgentWith(t, dir, turns, analyze, nil)
}

// newAgentWith is the full wiring: a test that needs the optimizer hook passes
// one, every other test leaves it nil.
func newAgentWith(t *testing.T, dir string, turns []([]provider.Event), analyze core.Analyzer, optimize core.Optimizer) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	fake := provider.NewFake(turns...)
	agent, sess := wireAgent(t, dir, fake, analyze, optimize)
	return agent, sess, fake
}

// wireAgent is the full wiring over a given backend and extra tools: a test
// that scripts the done event or cancels from inside a tool passes its own.
func wireAgent(t *testing.T, dir string, backend provider.Provider, analyze core.Analyzer, optimize core.Optimizer, extra ...tools.Tool) (*core.Agent, *session.Session) {
	t.Helper()
	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	compiler := prompt.New(prompt.Options{
		ProjectDir:   dir,
		ContextFiles: []string{},
		Model:        model,
	})
	anchors := anchor.NewRegistry()
	registry := tools.NewRegistry(
		tools.NewRead(dir, anchors),
		tools.NewReplace(dir, anchors),
		tools.NewGrep(dir, "", anchors),
	)
	for _, tool := range extra {
		registry.Add(tool)
	}

	agent := core.New(core.Config{
		Model:    model,
		Provider: backend,
		Session:  sess,
		Tools:    registry,
		Compiler: compiler,
		Analyze:  analyze,
		Optimize: optimize,
	})
	return agent, sess
}

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// collect drains events until the given type arrives, failing on timeout.
func collect(t *testing.T, agent *core.Agent, until string) []protocol.Event {
	t.Helper()

	var events []protocol.Event
	deadline := time.After(5 * time.Second)
	for {
		select {
		case ev := <-agent.Events():
			events = append(events, ev)
			if ev.Type == until {
				return events
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q, got %s", until, eventTypes(events))
		}
	}
}

func eventTypes(events []protocol.Event) string {
	types := make([]string, 0, len(events))
	for _, ev := range events {
		types = append(types, ev.Type)
	}
	return strings.Join(types, ",")
}
