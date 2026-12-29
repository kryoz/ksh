package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

// waitLimit bounds how long a test waits for one record from the agent.
const waitLimit = 5 * time.Second

// pngPixel is a 1x1 PNG: the smallest payload the image sniff accepts.
const pngPixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNkYAAAAAYAAjCB0C8AAAAASUVORK5CYII="

// lockedBuffer is an error stream several goroutines may write to.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.String()
}

// script replays scripted turns. Unlike the fake provider it does not append
// its own done event, so a turn may end with the finish reason it names.
type script struct {
	turns [][]provider.Event
}

func (s *script) ID() string { return "script" }

func (s *script) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if len(s.turns) == 0 {
		return nil, fmt.Errorf("script provider: no turns left")
	}
	turn := s.turns[0]
	s.turns = s.turns[1:]

	out := make(chan provider.Event, len(turn)+1)
	for _, ev := range turn {
		out <- ev
	}
	if len(turn) == 0 || turn[len(turn)-1].Type != provider.EventDone {
		out <- provider.Event{Type: provider.EventDone, FinishReason: "stop"}
	}
	close(out)

	return out, nil
}

// callArgs is one tool call a scripted turn asks for; Args is the object it
// carries.
type callArgs struct {
	ID   string
	Name string
	Args map[string]any
}

// toolTurn is a model turn that asks for one tool call and ends itself.
func toolTurn(call callArgs) []provider.Event {
	raw, _ := json.Marshal(call.Args)

	return []provider.Event{
		{Type: provider.EventToolCall, ToolCall: provider.ToolCall{ID: call.ID, Name: call.Name, Args: raw}},
		{Type: provider.EventDone, FinishReason: "tool_calls"},
	}
}

// textTurn is a model turn that answers with one text chunk.
func textTurn(text string, finish string) []provider.Event {
	return []provider.Event{
		{Type: provider.EventDelta, Text: text},
		{Type: provider.EventDone, FinishReason: finish},
	}
}

// opener serves the agent of a test as its one project.
type opener struct {
	agent    *core.Agent
	sessions transport.SessionRotator
	catalog  *catalog
	roots    []string
}

// catalog is the model catalog of a test: two models, so a client can switch.
type catalog struct {
	models []provider.Model
}

func (c *catalog) Get(id string) (provider.Model, bool) {
	for _, model := range c.models {
		if model.ID == id {
			return model, true
		}
	}

	return provider.Model{}, false
}

func (c *catalog) List() []provider.Model {
	return append([]provider.Model(nil), c.models...)
}

func (o *opener) Open(ctx context.Context, cwd string, _ []MCPServer) (Project, error) {
	o.roots = append(o.roots, cwd)

	return Project{
		Root: cwd,
		Dispatcher: transport.NewDispatcher(transport.Deps{
			Agent:    o.agent,
			Sessions: o.sessions,
			Catalog:  o.catalog,
		}),
		Hub: transport.NewHub(ctx, o.agent.Events()),
	}, nil
}

// rotator is the session command set of a test: a new session in place, the
// way the app does it. The commands the adapter does not use refuse.
type rotator struct {
	agent *core.Agent
	dir   string
	seq   int
}

func (r *rotator) NewSession() (string, error) {
	r.seq++
	path := filepath.Join(r.dir, fmt.Sprintf("session-%d.db", r.seq))
	sess, err := session.Open(path)
	if err != nil {
		return "", err
	}
	previous, ok := r.agent.TrySetSession(sess)
	if !ok {
		_ = sess.Close()

		return "", errors.New("a turn is running")
	}
	_ = previous.Close()

	return path, nil
}

func (r *rotator) ListSessions() ([]session.Summary, error) {
	entries, err := os.ReadDir(r.dir)
	if err != nil {
		return nil, err
	}
	var summaries []session.Summary
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".db") {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			return nil, err
		}
		summaries = append(summaries, session.Summary{
			Path:       filepath.Join(r.dir, entry.Name()),
			Name:       entry.Name(),
			ModifiedAt: info.ModTime(),
		})
	}

	return summaries, nil
}

func (r *rotator) ResumeSession(path string) (string, error) {
	sess, err := session.Open(path)
	if err != nil {
		return "", err
	}
	previous, ok := r.agent.TrySetSession(sess)
	if !ok {
		_ = sess.Close()

		return "", errors.New("a turn is running")
	}
	_ = previous.Close()

	return path, nil
}

func (r *rotator) DeleteSession(path string) (string, error) {
	if r.agent.Session() != nil && r.agent.Session().Path() == path {
		return "", errors.New("the open session is refused")
	}
	if err := os.Remove(path); err != nil {
		return "", err
	}

	return path, nil
}

func (r *rotator) DeleteSessions() (int, error) { return 0, errors.New("not wired") }

func (r *rotator) ForkSession(entryID string) (int, error) {
	return r.agent.Session().TruncateTo(entryID)
}

// client is the fake ACP client of a test: it writes requests to the agent's
// stdin and reads the records the agent writes to its stdout.
type client struct {
	t        *testing.T
	in       *io.PipeWriter
	out      *io.PipeWriter
	msgs     chan wire
	readErr  chan error
	serveErr chan error
	errs     *lockedBuffer
}

// rig is one running server with its agent and its client. The handshake is
// the test's to run: the initialize test needs the state before it. dir is the
// project the tools are bound to, so a session is opened on it.
type rig struct {
	t      *testing.T
	dir    string
	client *client
	agent  *core.Agent
	opener *opener
}

// startRig builds an agent on a temp dir with the scripted turns and a read,
// a bash and a write tool behind the permission gate, and serves it.
func startRig(t *testing.T, turns [][]provider.Event) *rig {
	t.Helper()

	return startRigIn(t, t.TempDir(), "session.db", turns)
}

// startRigIn builds a rig on the given directory and session file.
func startRigIn(t *testing.T, dir, sessionFile string, turns [][]provider.Event) *rig {
	t.Helper()

	sess, err := session.Open(filepath.Join(dir, sessionFile))
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "script", ContextWindow: 4096, MaxOutput: 256}
	anchors := anchor.NewRegistry()
	gate := NewGate()
	registry := tools.NewRegistry(
		gate.Decorate(tools.NewRead(dir, anchors)),
		gate.Decorate(tools.NewBash(dir, "", 0)),
		gate.Decorate(tools.NewWrite(dir, anchors)),
	)
	agent := core.New(core.Config{
		Model:    model,
		Provider: &script{turns: turns},
		Session:  sess,
		Tools:    registry,
		Compiler: prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model}),
	})

	models := []provider.Model{
		{ID: "test-model", Provider: "script", ContextWindow: 4096, MaxOutput: 256},
		{ID: "other-model", Provider: "script", ContextWindow: 8192, MaxOutput: 256},
	}
	ctx, cancel := context.WithCancel(context.Background())
	open := &opener{agent: agent, sessions: &rotator{agent: agent, dir: dir}, catalog: &catalog{models: models}}
	errs := &lockedBuffer{}
	inReader, inWriter := io.Pipe()
	outReader, outWriter := io.Pipe()
	server := NewServer(Options{
		Opener:    open,
		Gate:      gate,
		AgentInfo: AgentInfo{Name: "ksh", Version: "test"},
		ErrOut:    errs,
	}, inReader, outWriter)

	c := &client{t: t, in: inWriter, out: outWriter, msgs: make(chan wire, 128), readErr: make(chan error, 1), serveErr: make(chan error, 1), errs: errs}
	go func() {
		scanner := bufio.NewScanner(outReader)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var msg wire
			if err := json.Unmarshal([]byte(line), &msg); err != nil {
				c.readErr <- fmt.Errorf("the agent wrote a record that is not JSON: %w", err)

				return
			}
			c.msgs <- msg
		}
		if err := scanner.Err(); err != nil {
			c.readErr <- err
		}
		close(c.msgs)
	}()
	go func() {
		c.serveErr <- server.Serve(ctx)
	}()
	t.Cleanup(func() {
		_ = inWriter.Close()
		_ = outWriter.Close()
		cancel()
	})
	return &rig{t: t, dir: dir, client: c, agent: agent, opener: open}
}

// mustInitialize performs the handshake every other test step assumes.
func (r *rig) mustInitialize() {
	r.t.Helper()

	r.client.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": methodInitialize, "params": map[string]any{"protocolVersion": 1}})
	response := r.client.waitResponse("1")
	if response.Error != nil {
		r.t.Fatalf("initialize error = %d %s", response.Error.Code, response.Error.Message)
	}
}

// mustSession performs session/new on dir and returns the session id.
func (r *rig) mustSession(dir string) string {
	r.t.Helper()

	r.client.send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": methodSessionNew, "params": map[string]any{"cwd": dir}})
	response := r.client.waitResponse("2")
	if response.Error != nil {
		r.t.Fatalf("session/new error = %d %s", response.Error.Code, response.Error.Message)
	}
	var result newSessionResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		r.t.Fatalf("session/new result = %s", response.Result)
	}

	return result.SessionID
}

// TestServerModelOptions covers the model selector: session/options answers
// without a session, session/new carries the options, set_config_option
// switches the model, and unknown options or values are refused.
func TestServerModelOptions(t *testing.T) {
	rig := startRig(t, nil)
	rig.mustInitialize()

	// session/options answers before any session exists.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": methodSessionOptions, "params": map[string]any{"cwd": rig.dir}})
	response := rig.client.waitResponse("3")
	if response.Error != nil {
		t.Fatalf("session/options error = %+v", response.Error)
	}
	var listed sessionOptionsResult
	if err := json.Unmarshal(response.Result, &listed); err != nil || len(listed.ConfigOptions) != 1 {
		t.Fatalf("session/options result = %s", response.Result)
	}
	selector := listed.ConfigOptions[0]
	if selector.ID != configIDModel || selector.Type != configTypeSelect || selector.CurrentValue != "test-model" || len(selector.Options) != 2 {
		t.Fatalf("model selector = %+v", selector)
	}

	// session/new carries the options too; the session it issues is the one
	// the following calls address.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 4, "method": methodSessionNew, "params": map[string]any{"cwd": rig.dir}})
	response = rig.client.waitResponse("4")
	var created newSessionResult
	if err := json.Unmarshal(response.Result, &created); err != nil || len(created.ConfigOptions) != 1 || created.ConfigOptions[0].CurrentValue != "test-model" {
		t.Fatalf("session/new result = %s", response.Result)
	}
	sessionID := created.SessionID
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 5, "method": methodSetConfigOption, "params": map[string]any{
		"sessionId": sessionID, "configId": configIDModel, "value": "other-model",
	}})
	response = rig.client.waitResponse("5")
	if response.Error != nil {
		t.Fatalf("set_config_option error = %+v", response.Error)
	}
	var switched setConfigOptionResult
	if err := json.Unmarshal(response.Result, &switched); err != nil || switched.ConfigOptions[0].CurrentValue != "other-model" {
		t.Fatalf("set_config_option result = %s", response.Result)
	}
	if got := rig.agent.Model().ID; got != "other-model" {
		t.Fatalf("agent model = %q, want other-model", got)
	}

	// An unknown value, an unknown option and a foreign session are refused.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 6, "method": methodSetConfigOption, "params": map[string]any{
		"sessionId": sessionID, "configId": configIDModel, "value": "no-such-model",
	}})
	if got := rig.client.waitResponse("6"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("an unknown model = %+v, want -32602", got.Error)
	}
	if got := rig.agent.Model().ID; got != "other-model" {
		t.Fatalf("agent model after a refused switch = %q, want other-model", got)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 7, "method": methodSetConfigOption, "params": map[string]any{
		"sessionId": sessionID, "configId": "effort", "value": "high",
	}})
	if got := rig.client.waitResponse("7"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("an unknown configId = %+v, want -32602", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 8, "method": methodSetConfigOption, "params": map[string]any{
		"sessionId": "s-other", "configId": configIDModel, "value": "test-model",
	}})
	if got := rig.client.waitResponse("8"); got.Error == nil || got.Error.Code != codeUnknownSession {
		t.Fatalf("an unknown session = %+v, want -32002", got.Error)
	}
}

// send writes one record to the agent.
func (c *client) send(record map[string]any) {
	c.t.Helper()

	raw, err := json.Marshal(record)
	if err != nil {
		c.t.Fatalf("encoding a client record: %v", err)
	}
	if _, err := fmt.Fprintf(c.in, "%s\n", raw); err != nil {
		c.t.Fatalf("writing a client record: %v", err)
	}
}

// sendLine writes one raw line to the agent.
func (c *client) sendLine(line string) {
	c.t.Helper()

	if _, err := fmt.Fprintln(c.in, line); err != nil {
		c.t.Fatalf("writing a client line: %v", err)
	}
}

// prompt sends a session/prompt with one text block.
func (c *client) prompt(id int, sessionID, text string) {
	c.t.Helper()

	c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": methodSessionPrompt, "params": map[string]any{
		"sessionId": sessionID, "prompt": []any{map[string]any{"type": blockText, "text": text}},
	}})
}

// wait reads the next record the agent wrote.
func (c *client) wait() wire {
	c.t.Helper()

	select {
	case msg, ok := <-c.msgs:
		if !ok {
			c.t.Fatalf("the agent closed its output before the test was done")
		}

		return msg
	case err := <-c.serveErr:
		c.t.Fatalf("Serve() ended early: %v", err)
	case err := <-c.readErr:
		c.t.Fatalf("reading the agent's output: %v", err)
	case <-time.After(waitLimit):
		c.t.Fatalf("no record from the agent within %v", waitLimit)
	}

	return wire{}
}

// waitResponse reads until the response to the id arrives. key is the id as
// the client wrote it: "1", `"1"` or "null".
func (c *client) waitResponse(key string) wire {
	c.t.Helper()

	for {
		msg := c.wait()
		if msg.Method == "" {
			if idKey(msg.ID) != key {
				c.t.Fatalf("a response arrived for id %s, want %s", msg.ID, key)
			}

			return msg
		}
		if msg.Method != methodSessionUpdate {
			c.t.Fatalf("wanted the response to %s, got %q", key, msg.Method)
		}
	}
}

// waitUpdate reads until an update of the kind arrives and returns its call.
func (c *client) waitUpdate(kind string) toolCall {
	c.t.Helper()

	for {
		msg := c.wait()
		if msg.Method != methodSessionUpdate {
			c.t.Fatalf("wanted a %s update, got %q", kind, msg.Method)
		}
		var params sessionUpdateParams
		var update struct {
			SessionUpdate string `json:"sessionUpdate"`
			toolCall
		}
		params.Update = &update
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			c.t.Fatalf("session/update params = %s: %v", msg.Params, err)
		}
		if update.SessionUpdate != kind {
			continue
		}
		if update.ToolCallID == "" {
			c.t.Fatalf("a %s update carries no toolCallId: %s", kind, msg.Params)
		}

		return update.toolCall
	}
}

// waitChunk reads until a chunk of the kind arrives and returns its text.
func (c *client) waitChunk(kind string) string {
	c.t.Helper()

	for {
		msg := c.wait()
		if msg.Method != methodSessionUpdate {
			c.t.Fatalf("wanted a %s chunk, got %q", kind, msg.Method)
		}
		var params sessionUpdateParams
		var update chunkUpdate
		params.Update = &update
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			c.t.Fatalf("session/update params = %s: %v", msg.Params, err)
		}
		if update.SessionUpdate != kind {
			continue
		}

		return update.Content.Text
	}
}

// waitPermission reads until a permission request arrives and returns its id
// and the call it asks about. Session updates on the way are consumed.
func (c *client) waitPermission() (string, requestPermissionParams) {
	c.t.Helper()

	for {
		msg := c.wait()
		if msg.Method == methodSessionUpdate {
			continue
		}
		if msg.Method != methodRequestPermission {
			c.t.Fatalf("wanted a permission request, got %q", msg.Method)
		}
		id, err := strconv.Unquote(string(msg.ID))
		if err != nil {
			c.t.Fatalf("permission request id = %s: %v", msg.ID, err)
		}
		var params requestPermissionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			c.t.Fatalf("request_permission params = %s: %v", msg.Params, err)
		}
		want := []permissionOption{
			{OptionID: optionAllowOnce, Name: "Allow", Kind: optionAllowOnce},
			{OptionID: optionAllowAlways, Name: "Always allow", Kind: optionAllowAlways},
			{OptionID: optionAllowAll, Name: "Allow all", Kind: optionAllowAll},
			{OptionID: optionRejectOnce, Name: "Reject", Kind: optionRejectOnce},
			{OptionID: optionRejectAlways, Name: "Always reject", Kind: optionRejectAlways},
		}
		if len(params.ToolCall.Locations) > 0 {
			want = append(want,
				permissionOption{OptionID: optionAllowDirectory, Name: "Allow for directory", Kind: optionAllowDirectory},
				permissionOption{OptionID: optionRejectDirectory, Name: "Reject for directory", Kind: optionRejectDirectory},
			)
		}
		if !reflect.DeepEqual(params.Options, want) {
			c.t.Fatalf("permission options = %+v, want the four once and always options", params.Options)
		}

		return id, params
	}
}

// answer answers a permission request with the given option.
func (c *client) answer(requestID, optionID string) {
	c.t.Helper()

	c.send(map[string]any{
		"jsonrpc": jsonRPCVersion,
		"id":      requestID,
		"result":  map[string]any{"outcome": outcomeSelected, "optionId": optionID},
	})
}

// eventually fails the test unless cond holds within the wait limit.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()

	deadline := time.Now().Add(waitLimit)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("%s did not happen within %v", what, waitLimit)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestServerInitialize pins the handshake and the errors around it.
func TestServerInitialize(t *testing.T) {
	rig := startRig(t, nil)
	dir := t.TempDir()

	// A request before initialize is an invalid request.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 1, "method": methodSessionNew, "params": map[string]any{"cwd": dir}})
	if got := rig.client.waitResponse("1"); got.Error == nil || got.Error.Code != codeInvalidRequest {
		t.Fatalf("session/new before initialize = %+v, want -32600", got.Error)
	}
	// An initialize without a version is a bad parameter; the handshake is
	// still open after it.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 9, "method": methodInitialize, "params": map[string]any{}})
	if got := rig.client.waitResponse("9"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("initialize without a version = %+v, want -32602", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": methodInitialize, "params": map[string]any{"protocolVersion": 1}})
	response := rig.client.waitResponse("2")
	if response.Error != nil {
		t.Fatalf("initialize error = %+v", response.Error)
	}
	var result initializeResult
	if err := json.Unmarshal(response.Result, &result); err != nil {
		t.Fatalf("initialize result = %s", response.Result)
	}
	if result.ProtocolVersion != protocolVersion {
		t.Fatalf("protocolVersion = %d, want %d", result.ProtocolVersion, protocolVersion)
	}
	want := `"agentCapabilities":{"loadSession":true,"promptCapabilities":{"image":true},"mcpCapabilities":{},"sessionCapabilities":{"options":{},"list":{},"resume":{},"close":{},"delete":{}}}`
	if !bytes.Contains(response.Result, []byte(want)) {
		t.Fatalf("capabilities = %s, want %s", response.Result, want)
	}
	if result.AgentInfo != (AgentInfo{Name: "ksh", Version: "test"}) || result.AuthMethods == nil || len(result.AuthMethods) != 0 {
		t.Fatalf("agentInfo = %+v, authMethods = %+v", result.AgentInfo, result.AuthMethods)
	}
	// A second initialize is refused; a method the agent did not state is not found.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": methodInitialize, "params": map[string]any{"protocolVersion": 1}})
	if got := rig.client.waitResponse("3"); got.Error == nil || got.Error.Code != codeInvalidRequest {
		t.Fatalf("second initialize = %+v, want -32600", got.Error)
	}
	for _, method := range []string{"fs/read_text_file", "terminal/create", "session/mode/set"} {
		rig.client.send(map[string]any{"jsonrpc": "2.0", "id": method, "method": method})
		if got := rig.client.waitResponse(`"` + method + `"`); got.Error == nil || got.Error.Code != codeMethodNotFound {
			t.Fatalf("%s = %+v, want -32601", method, got.Error)
		}
	}
	// Malformed records are answered and the stream goes on.
	rig.client.sendLine("not json")
	if got := rig.client.waitResponse("null"); got.Error == nil || got.Error.Code != codeParseError {
		t.Fatalf("a non-JSON line = %+v, want -32700", got.Error)
	}
	rig.client.sendLine(`{"jsonrpc":"1.0","id":30,"method":"initialize"}`)
	if got := rig.client.waitResponse("30"); got.Error == nil || got.Error.Code != codeInvalidRequest {
		t.Fatalf("a wrong envelope version = %+v, want -32600", got.Error)
	}
	rig.client.sendLine(`{"id":31,"method":"initialize"}`)
	if got := rig.client.waitResponse("31"); got.Error == nil || got.Error.Code != codeInvalidRequest {
		t.Fatalf("an envelope without jsonrpc = %+v, want -32600", got.Error)
	}
	rig.client.sendLine(`{"jsonrpc":"2.0","id":32}`)
	if got := rig.client.waitResponse("32"); got.Error == nil || got.Error.Code != codeInvalidRequest {
		t.Fatalf("an envelope without a method = %+v, want -32600", got.Error)
	}
	// A notification the agent does not know is dropped without an answer.
	rig.client.sendLine(`{"jsonrpc":"2.0","method":"session/set_title","params":{}}`)
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 33, "method": "session/set_title"})
	if got := rig.client.waitResponse("33"); got.Error == nil || got.Error.Code != codeMethodNotFound {
		t.Fatalf("a request after an unknown notification = %+v, want -32601 on a live connection", got.Error)
	}
}

// TestServerSessionNewAndPrompt covers the happy path: the project opens on
// cwd, a prompt streams its tool calls and its answer, and the request stays
// open until the run settles.
func TestServerSessionNewAndPrompt(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "read", Args: map[string]any{"path": "notes.txt"}}),
		textTurn("answer", "stop"),
	})
	rig.mustInitialize()
	dir := rig.dir
	if err := os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("note\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 2, "method": methodSessionNew})
	if got := rig.client.waitResponse("2"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/new without cwd = %+v, want -32602", got.Error)
	}
	// Editors send their own MCP servers with every session/new: the list is
	// ignored, not refused, and the session is created.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 3, "method": methodSessionNew, "params": map[string]any{
		"cwd": dir, "mcpServers": []any{map[string]any{"name": "x", "command": "x"}},
	}})
	if got := rig.client.waitResponse("3"); got.Error != nil {
		t.Fatalf("session/new with mcpServers = %+v, want the session created", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 4, "method": methodSessionNew, "params": map[string]any{"cwd": filepath.Join(dir, "missing")}})
	if got := rig.client.waitResponse("4"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/new on a missing cwd = %+v, want -32602", got.Error)
	}

	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 5, "method": methodSessionNew, "params": map[string]any{"cwd": dir, "mcpServers": []any{}}})
	response := rig.client.waitResponse("5")
	if response.Error != nil {
		t.Fatalf("session/new error = %+v", response.Error)
	}
	var created newSessionResult
	if err := json.Unmarshal(response.Result, &created); err != nil || !strings.HasPrefix(created.SessionID, "s-") {
		t.Fatalf("session/new result = %s", response.Result)
	}
	if roots := rig.opener.roots; len(roots) != 1 || roots[0] != dir {
		t.Fatalf("the opener opened %v, want %s once", roots, dir)
	}

	// Another directory is refused: one connection, one project.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 6, "method": methodSessionNew, "params": map[string]any{"cwd": t.TempDir()}})
	if got := rig.client.waitResponse("6"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/new on another cwd = %+v, want -32602", got.Error)
	}

	// A prompt for a session this connection did not issue is unknown.
	rig.client.prompt(7, "s-other", "hi")
	got := rig.client.waitResponse("7")
	if got.Error == nil || got.Error.Code != codeUnknownSession || !bytes.Contains(got.Error.Data, []byte(`"s-other"`)) {
		t.Fatalf("prompt on an unknown session = %+v, want -32002 with the id", got.Error)
	}

	// The same directory again starts another session in place.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 8, "method": methodSessionNew, "params": map[string]any{"cwd": dir + string(filepath.Separator)}})
	response = rig.client.waitResponse("8")
	var second newSessionResult
	if err := json.Unmarshal(response.Result, &second); err != nil || second.SessionID == created.SessionID {
		t.Fatalf("a second session/new result = %s, want a new id", response.Result)
	}
	if roots := rig.opener.roots; len(roots) != 1 {
		t.Fatalf("the opener opened %v, want the project opened once", roots)
	}
	// The id that was replaced is no longer served.
	rig.client.prompt(9, created.SessionID, "hi")
	if got := rig.client.waitResponse("9"); got.Error == nil || got.Error.Code != codeUnknownSession {
		t.Fatalf("prompt on the replaced session = %+v, want -32002", got.Error)
	}

	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 10, "method": methodSessionPrompt, "params": map[string]any{
		"sessionId": second.SessionID,
		"prompt": []any{
			map[string]any{"type": blockText, "text": "read it"},
			map[string]any{"type": blockImage, "data": pngPixel, "mimeType": "image/png"},
		},
	}})

	call := rig.client.waitUpdate(updateToolCall)
	if call.ToolCallID != "call-1" || call.Kind != kindRead || call.Status != statusInProgress {
		t.Fatalf("tool_call = %+v", call)
	}
	if call.Title != "read: notes.txt" || len(call.Locations) != 1 || call.Locations[0].Path != filepath.Join(dir, "notes.txt") {
		t.Fatalf("tool_call title/locations = %q %+v", call.Title, call.Locations)
	}
	if !bytes.Contains(call.RawInput, []byte(`"path":"notes.txt"`)) {
		t.Fatalf("tool_call rawInput = %s", call.RawInput)
	}
	// A read is not gated: the next record is the result of the call.
	done := rig.client.waitUpdate(updateToolCallUpd)
	if done.ToolCallID != "call-1" || done.Status != statusCompleted || len(done.Content) != 1 || !strings.Contains(done.Content[0].Content.Text, "note") {
		t.Fatalf("tool_call_update = %+v", done)
	}
	if text := rig.client.waitChunk(updateAgentMessage); text != "answer" {
		t.Fatalf("agent_message_chunk = %q", text)
	}
	settled := rig.client.waitResponse("10")
	var stopped promptResult
	if err := json.Unmarshal(settled.Result, &stopped); err != nil || stopped.StopReason != stopEndTurn {
		t.Fatalf("prompt result = %s, want end_turn", settled.Result)
	}
	// The image rode the user message into the session.
	first := rig.agent.Messages()[0]
	if first.Content != "read it" || len(first.Images) != 1 || first.Images[0].MIME != "image/png" {
		t.Fatalf("first message = %+v", first)
	}
}

// TestServerPermissionGate covers the gate: a mutating call asks, a refusal
// is written into the run as a result, a second prompt meanwhile is refused,
// and an allowed call runs.
func TestServerPermissionGate(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "write", Args: map[string]any{"path": "made.txt", "content": "x"}}),
		toolTurn(callArgs{ID: "call-2", Name: "write", Args: map[string]any{"path": "made.txt", "content": "x"}}),
		textTurn("done", "stop"),
	})
	rig.mustInitialize()
	dir := rig.dir
	sessionID := rig.mustSession(dir)
	made := filepath.Join(dir, "made.txt")

	// An empty prompt and an unknown block are bad parameters.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 20, "method": methodSessionPrompt, "params": map[string]any{"sessionId": sessionID, "prompt": []any{}}})
	if got := rig.client.waitResponse("20"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("an empty prompt = %+v, want -32602", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 21, "method": methodSessionPrompt, "params": map[string]any{
		"sessionId": sessionID, "prompt": []any{map[string]any{"type": "audio", "data": "x"}},
	}})
	if got := rig.client.waitResponse("21"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("an audio block = %+v, want -32602", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 22, "method": methodSessionPrompt, "params": map[string]any{
		"sessionId": sessionID, "prompt": []any{map[string]any{"type": blockImage, "data": "not base64!", "mimeType": "image/png"}},
	}})
	if got := rig.client.waitResponse("22"); got.Error == nil || got.Error.Code != codeInvalidParams || !strings.Contains(got.Error.Message, "base64") {
		t.Fatalf("an image that is not base64 = %+v, want -32602 from the command", got.Error)
	}

	rig.client.prompt(23, sessionID, "write it")
	if call := rig.client.waitUpdate(updateToolCall); call.Kind != kindEdit || call.Status != statusInProgress {
		t.Fatalf("tool_call = %+v, want an edit in progress", call)
	}
	requestID, question := rig.client.waitPermission()
	if question.SessionID != sessionID || question.ToolCall.ToolCallID != "call-1" || question.ToolCall.Kind != kindEdit || question.ToolCall.Status != statusPending {
		t.Fatalf("permission question = %+v", question)
	}
	if question.ToolCall.Title != "write: made.txt" || question.ToolCall.Locations[0].Path != made {
		t.Fatalf("permission question title/locations = %q %+v", question.ToolCall.Title, question.ToolCall.Locations)
	}

	// A second prompt while the first waits for permission is refused.
	rig.client.prompt(24, sessionID, "again")
	if got := rig.client.waitResponse("24"); got.Error == nil || got.Error.Code != codeInvalidParams || !strings.Contains(got.Error.Message, "already running") {
		t.Fatalf("a parallel prompt = %+v, want -32602 already running", got.Error)
	}
	// A new session under a running prompt is refused as well.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": 25, "method": methodSessionNew, "params": map[string]any{"cwd": dir}})
	if got := rig.client.waitResponse("25"); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/new under a running prompt = %+v, want -32602", got.Error)
	}

	rig.client.answer(requestID, optionRejectOnce)
	refused := rig.client.waitUpdate(updateToolCallUpd)
	if refused.ToolCallID != "call-1" || refused.Status != statusFailed || !strings.Contains(refused.Content[0].Content.Text, "rejected") {
		t.Fatalf("the refused call = %+v", refused)
	}
	if _, err := os.Stat(made); err == nil {
		t.Fatal("the refused write created its file")
	}

	// The model asks again; this time the client allows it.
	if call := rig.client.waitUpdate(updateToolCall); call.ToolCallID != "call-2" {
		t.Fatalf("second tool_call = %+v", call)
	}
	requestID, _ = rig.client.waitPermission()
	rig.client.answer(requestID, optionAllowOnce)
	allowed := rig.client.waitUpdate(updateToolCallUpd)
	if allowed.ToolCallID != "call-2" || allowed.Status != statusCompleted {
		t.Fatalf("the allowed call = %+v", allowed)
	}
	if data, err := os.ReadFile(made); err != nil || string(data) != "x" {
		t.Fatalf("the allowed write did not land: %q %v", data, err)
	}
	if text := rig.client.waitChunk(updateAgentMessage); text != "done" {
		t.Fatalf("agent_message_chunk = %q", text)
	}
	if got := rig.client.waitResponse("23"); got.Error != nil {
		t.Fatalf("the first prompt ended with an error: %+v", got.Error)
	}
	// Every call the model asked for has a result in the session.
	ids := map[string]bool{}
	for _, msg := range rig.agent.Messages() {
		if msg.Role == provider.RoleTool {
			ids[msg.ToolCallID] = true
		}
	}
	if !ids["call-1"] || !ids["call-2"] {
		t.Fatalf("tool results in the session = %v, want both calls answered", ids)
	}
}

// TestServerPermissionAnswers pins what counts as an answer: an error
// response, a cancelled outcome and an unknown option all leave the call unrun.
func TestServerPermissionAnswers(t *testing.T) {
	tests := []struct {
		name   string
		answer func(c *client, id string)
	}{
		{name: "error response", answer: func(c *client, id string) {
			c.send(map[string]any{"jsonrpc": jsonRPCVersion, "id": id, "error": map[string]any{"code": -32800, "message": "cancelled"}})
		}},
		{name: "cancelled outcome", answer: func(c *client, id string) {
			c.send(map[string]any{"jsonrpc": jsonRPCVersion, "id": id, "result": map[string]any{"outcome": outcomeCancelled}})
		}},
		{name: "unknown option", answer: func(c *client, id string) {
			c.send(map[string]any{"jsonrpc": jsonRPCVersion, "id": id, "result": map[string]any{"outcome": outcomeSelected, "optionId": "bogus"}})
		}},
		{name: "malformed result", answer: func(c *client, id string) {
			c.send(map[string]any{"jsonrpc": jsonRPCVersion, "id": id, "result": "yes"})
		}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			rig := startRig(t, [][]provider.Event{
				toolTurn(callArgs{ID: "call-1", Name: "bash", Args: map[string]any{"command": "echo ran > made.txt"}}),
				textTurn("ok", "stop"),
			})
			rig.mustInitialize()
			dir := rig.dir
			sessionID := rig.mustSession(dir)
			rig.client.prompt(8, sessionID, "run it")
			if call := rig.client.waitUpdate(updateToolCall); call.Kind != kindExecute || call.Title != "bash: echo ran > made.txt" {
				t.Fatalf("tool_call = %+v", call)
			}
			requestID, _ := rig.client.waitPermission()
			test.answer(rig.client, requestID)
			if done := rig.client.waitUpdate(updateToolCallUpd); done.Status != statusFailed {
				t.Fatalf("the call ended %q, want failed", done.Status)
			}
			rig.client.waitChunk(updateAgentMessage)
			if got := rig.client.waitResponse("8"); got.Error != nil {
				t.Fatalf("prompt error = %+v", got.Error)
			}
			if _, err := os.Stat(filepath.Join(dir, "made.txt")); err == nil {
				t.Fatal("the unanswered call ran")
			}
		})
	}
}

// TestServerCancel pins the cancel path: session/cancel aborts the run, the
// open prompt answers cancelled, and the call that was waiting for permission
// still gets its result.
func TestServerCancel(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "bash", Args: map[string]any{"command": "sleep 30"}}),
	})
	rig.mustInitialize()
	sessionID := rig.mustSession(rig.dir)
	rig.client.prompt(8, sessionID, "run it")
	rig.client.waitUpdate(updateToolCall)
	requestID, _ := rig.client.waitPermission()

	// A cancel for another session changes nothing.
	rig.client.send(map[string]any{"jsonrpc": jsonRPCVersion, "method": methodSessionCancel, "params": map[string]any{"sessionId": "s-other"}})
	select {
	case msg := <-rig.client.msgs:
		t.Fatalf("a cancel for another session produced %q", msg.Method)
	case <-time.After(100 * time.Millisecond):
	}
	if !rig.agent.State().Running {
		t.Fatal("the cancel for another session stopped the run")
	}

	rig.client.send(map[string]any{"jsonrpc": jsonRPCVersion, "method": methodSessionCancel, "params": map[string]any{"sessionId": sessionID}})
	done := rig.client.waitUpdate(updateToolCallUpd)
	if done.ToolCallID != "call-1" || done.Status != statusFailed {
		t.Fatalf("the cancelled call = %+v, want call-1 failed", done)
	}
	var stopped promptResult
	settled := rig.client.waitResponse("8")
	if err := json.Unmarshal(settled.Result, &stopped); err != nil || stopped.StopReason != stopCancelled {
		t.Fatalf("prompt result = %s, want cancelled", settled.Result)
	}
	answered := false
	for _, msg := range rig.agent.Messages() {
		if msg.Role == provider.RoleTool && msg.ToolCallID == "call-1" {
			answered = true
		}
	}
	if !answered {
		t.Fatal("the cancelled call has no result in the session")
	}
	if rig.agent.State().Running {
		t.Fatal("the agent still runs after the cancel")
	}

	// A late answer to the cancelled question is dropped with a note.
	rig.client.answer(requestID, optionAllowOnce)
	eventually(t, "the note about the late answer", func() bool {
		return strings.Contains(rig.client.errs.String(), "names no pending request")
	})
	// The next prompt is not refused as a parallel one.
	rig.client.prompt(9, sessionID, "once more")
	// The script is spent, so the model call fails and the run ends at once:
	// the prompt is accepted and answered with the failure, not refused as a
	// parallel one.
	settled = rig.client.waitResponse("9")
	if settled.Error == nil || settled.Error.Code != codeInternal || !strings.Contains(settled.Error.Message, "no turns left") {
		t.Fatalf("a prompt after the cancel = %s %+v, want -32603 naming the failure", settled.Result, settled.Error)
	}
}

// TestServerFailedRun pins that a run which dies before the model answers
// (the endpoint refusing the request, for example) answers the prompt with
// the error, not with a silent end_turn.
func TestServerFailedRun(t *testing.T) {
	rig := startRig(t, nil)
	rig.mustInitialize()
	sessionID := rig.mustSession(rig.dir)
	rig.client.prompt(8, sessionID, "go")
	if got := rig.client.waitResponse("8"); got.Error == nil || got.Error.Code != codeInternal ||
		!strings.Contains(got.Error.Message, "no turns left") {
		t.Fatalf("a prompt on a dead model = %+v, want -32603 naming the failure", got.Error)
	}
}

// TestServerStopReasons covers the reasons a run ends by: the token limit end
// to end, the rest on the mapping.
func TestServerStopReasons(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		{{Type: provider.EventDelta, Text: "cut"}, {Type: provider.EventDone, FinishReason: finishLength}},
	})
	rig.mustInitialize()
	sessionID := rig.mustSession(rig.dir)
	rig.client.prompt(8, sessionID, "go")
	if text := rig.client.waitChunk(updateAgentMessage); text != "cut" {
		t.Fatalf("agent_message_chunk = %q", text)
	}
	var stopped promptResult
	if err := json.Unmarshal(rig.client.waitResponse("8").Result, &stopped); err != nil || stopped.StopReason != stopMaxTokens {
		t.Fatalf("stop reason = %q, want max_tokens", stopped.StopReason)
	}

	tests := []struct {
		lastStop  string
		cancelled bool
		want      string
	}{
		{lastStop: "stop", want: stopEndTurn},
		{lastStop: "tool_calls", want: stopEndTurn},
		{lastStop: "error", want: stopEndTurn},
		{lastStop: "", want: stopEndTurn},
		{lastStop: finishLength, want: stopMaxTokens},
		{lastStop: finishContentFilter, want: stopRefusal},
		{lastStop: finishLength, cancelled: true, want: stopCancelled},
	}
	for _, test := range tests {
		got := (&turn{lastStop: test.lastStop, cancelled: test.cancelled}).stopReason()
		if got != test.want {
			t.Fatalf("stop reason of %q cancelled=%v = %q, want %q", test.lastStop, test.cancelled, got, test.want)
		}
	}
}

// TestServerStreamEnds pins that the end of stdin ends Serve cleanly.
func TestServerStreamEnds(t *testing.T) {
	rig := startRig(t, nil)
	rig.mustInitialize()

	select {
	case err := <-rig.client.serveErr:
		t.Fatalf("Serve() ended before stdin did: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	_ = rig.client.in.Close()
	select {
	case err := <-rig.client.serveErr:
		if err != nil {
			t.Fatalf("Serve() on EOF = %v, want nil", err)
		}
	case <-time.After(waitLimit):
		t.Fatal("Serve() did not end on EOF")
	}
}

// TestServerUpdateFor maps every event that reaches the wire and drops the rest.
func TestServerUpdateFor(t *testing.T) {
	t.Parallel()

	startArgs := json.RawMessage(`{"path":"internal/acp/server.go","text":"x"}`)
	tests := []struct {
		name  string
		event protocol.Event
		want  string
	}{
		{name: "text", event: event(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "he"}),
			want: `{"sessionUpdate":"agent_message_chunk","content":{"type":"text","text":"he"}}`},
		{name: "thinking", event: event(t, protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: "hm"}),
			want: `{"sessionUpdate":"agent_thought_chunk","content":{"type":"text","text":"hm"}}`},
		{name: "tool start", event: event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "c", Name: "insert", Args: startArgs}),
			want: `{"sessionUpdate":"tool_call","toolCallId":"c","title":"insert: internal/acp/server.go","kind":"edit","status":"in_progress","locations":[{"path":"/proj/internal/acp/server.go"}],"rawInput":{"path":"internal/acp/server.go","text":"x"}}`},
		{name: "tool update", event: event(t, protocol.EventToolUpdate, protocol.ToolUpdateData{ID: "c", Text: "running"}),
			want: `{"sessionUpdate":"tool_call_update","toolCallId":"c","content":[{"type":"content","content":{"type":"text","text":"running"}}]}`},
		{name: "tool end", event: event(t, protocol.EventToolEnd, protocol.ToolEndData{ID: "c", Content: "ok"}),
			want: `{"sessionUpdate":"tool_call_update","toolCallId":"c","status":"completed","content":[{"type":"content","content":{"type":"text","text":"ok"}}]}`},
		{name: "tool failed", event: event(t, protocol.EventToolEnd, protocol.ToolEndData{ID: "c", IsError: true}),
			want: `{"sessionUpdate":"tool_call_update","toolCallId":"c","status":"failed"}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			update, ok := updateFor(test.event, "/proj")
			if !ok {
				t.Fatal("the event was dropped")
			}
			raw, err := json.Marshal(update)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != test.want {
				t.Fatalf("update = %s\nwant      %s", raw, test.want)
			}
		})
	}

	for _, typ := range []string{protocol.EventAgentSettled, protocol.EventLog, protocol.EventRequestReport, protocol.EventToolCallDelta} {
		if _, ok := updateFor(event(t, typ, protocol.LogData{Level: "warn"}), "/proj"); ok {
			t.Fatalf("an event of type %q reached the wire", typ)
		}
	}
	if _, ok := updateFor(event(t, protocol.EventToolUpdate, protocol.ToolUpdateData{ID: "c"}), "/proj"); ok {
		t.Fatal("an empty progress line reached the wire")
	}
	if _, ok := updateFor(protocol.Event{Type: protocol.EventTextDelta, Data: json.RawMessage("{")}, "/proj"); ok {
		t.Fatal("an event with a broken payload reached the wire")
	}
}

// event builds an agent event of a type with its payload.
func event(t *testing.T, typ string, data any) protocol.Event {
	t.Helper()

	built, err := protocol.NewEvent(typ, data)
	if err != nil {
		t.Fatal(err)
	}

	return *built
}

// TestServerSessionLifecycle covers the stage-2 session methods: the list
// answers the family and refuses another cwd, a load replays the conversation
// before it answers, a resume answers without the replay, the open session is
// refused to delete, and a close frees the id.
func TestServerSessionLifecycle(t *testing.T) {
	rig := startRig(t, [][]provider.Event{textTurn("answer", "stop")})
	rig.mustInitialize()
	dir := rig.dir
	sessionID := rig.mustSession(dir)
	// A turn writes history into the session file, so a load has a story.
	rig.client.prompt(10, sessionID, "say it")
	if got := rig.client.waitChunk(updateAgentMessage); got != "answer" {
		t.Fatalf("agent chunk = %q, want answer", got)
	}
	if got := rig.client.waitResponse("10"); got.Error != nil {
		t.Fatalf("prompt error = %+v", got.Error)
	}

	// The list answers the family with the id the connection issued.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "list", "method": methodSessionList, "params": map[string]any{"cwd": dir}})
	response := rig.client.waitResponse(`"list"`)
	if response.Error != nil {
		t.Fatalf("session/list error = %+v", response.Error)
	}
	var listed sessionListResult
	if err := json.Unmarshal(response.Result, &listed); err != nil {
		t.Fatalf("session/list result = %s", response.Result)
	}
	if len(listed.Sessions) == 0 || listed.Sessions[0].SessionID != sessionID || listed.Sessions[0].Cwd != dir {
		t.Fatalf("sessions = %+v, want the open session of %s", listed.Sessions, dir)
	}

	// A list for another cwd is refused: one connection serves one project.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "list-other", "method": methodSessionList, "params": map[string]any{"cwd": t.TempDir()}})
	if got := rig.client.waitResponse(`"list-other"`); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/list for another cwd = %+v, want -32602", got.Error)
	}

	// A load replays the conversation: the user line, then the answer.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "load", "method": methodSessionLoad,
		"params": map[string]any{"sessionId": sessionID, "cwd": dir}})
	if got := rig.client.waitChunk(updateUserMessage); got != "say it" {
		t.Fatalf("replayed user chunk = %q, want the prompt", got)
	}
	if got := rig.client.waitChunk(updateAgentMessage); got != "answer" {
		t.Fatalf("replayed agent chunk = %q, want the answer", got)
	}
	if got := rig.client.waitResponse(`"load"`); got.Error != nil {
		t.Fatalf("session/load error = %+v", got.Error)
	}

	// A resume answers without the replay.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "resume", "method": methodSessionResume,
		"params": map[string]any{"sessionId": sessionID, "cwd": dir}})
	if got := rig.client.waitResponse(`"resume"`); got.Error != nil {
		t.Fatalf("session/resume error = %+v", got.Error)
	}

	// The open session is refused to delete.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "delete", "method": methodSessionDelete, "params": map[string]any{"sessionId": sessionID}})
	if got := rig.client.waitResponse(`"delete"`); got.Error == nil || got.Error.Code != codeInvalidParams {
		t.Fatalf("session/delete of the open session = %+v, want -32602", got.Error)
	}

	// A close frees the session: a prompt on it is unknown from then on.
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "close", "method": methodSessionClose, "params": map[string]any{"sessionId": sessionID}})
	if got := rig.client.waitResponse(`"close"`); got.Error != nil {
		t.Fatalf("session/close error = %+v", got.Error)
	}
	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "close-again", "method": methodSessionClose, "params": map[string]any{"sessionId": sessionID}})
	if got := rig.client.waitResponse(`"close-again"`); got.Error != nil {
		t.Fatalf("a second session/close error = %+v, want the idempotent empty answer", got.Error)
	}
	rig.client.prompt(11, sessionID, "again")
	if got := rig.client.waitResponse("11"); got.Error == nil || got.Error.Code != codeUnknownSession {
		t.Fatalf("prompt on a closed session = %+v, want -32002", got.Error)
	}
}

// TestServerAlwaysPermissions pins the remembered permission answers: after
// allow_always the next call of the same tool runs without a second question.
func TestServerAlwaysPermissions(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "write", Args: map[string]any{"path": "one.txt", "content": "x"}}),
		toolTurn(callArgs{ID: "call-2", Name: "write", Args: map[string]any{"path": "two.txt", "content": "y"}}),
		textTurn("done", "stop"),
	})
	rig.mustInitialize()
	sessionID := rig.mustSession(rig.dir)
	rig.client.prompt(30, sessionID, "write twice")
	rig.client.waitUpdate(updateToolCall)
	requestID, _ := rig.client.waitPermission()
	rig.client.answer(requestID, optionAllowAlways)

	if call := rig.client.waitUpdate(updateToolCall); call.ToolCallID != "call-2" {
		t.Fatalf("second tool_call = %+v, want call-2 without a second question", call)
	}
	if got := rig.client.waitResponse("30"); got.Error != nil {
		t.Fatalf("prompt error = %+v", got.Error)
	}
	if data, err := os.ReadFile(filepath.Join(rig.dir, "two.txt")); err != nil || string(data) != "y" {
		t.Fatalf("the second write did not land: %q %v", data, err)
	}
}

// TestServerCancelImmediately pins that a cancel sent right behind the prompt
// stops the run: the prompt is dispatched before the next record is read.
func TestServerCancelImmediately(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "bash", Args: map[string]any{"command": "sleep 30"}}),
	})
	rig.mustInitialize()
	sessionID := rig.mustSession(rig.dir)
	rig.client.prompt(40, sessionID, "run it")
	rig.client.send(map[string]any{"jsonrpc": jsonRPCVersion, "method": methodSessionCancel, "params": map[string]any{"sessionId": sessionID}})

	got := rig.client.waitResponsesSkipping("40")["40"]
	var stopped promptResult
	if err := json.Unmarshal(got.Result, &stopped); err != nil || stopped.StopReason != stopCancelled {
		t.Fatalf("prompt result = %s, want cancelled", got.Result)
	}
	eventually(t, "the agent to stop", func() bool { return !rig.agent.State().Running })
}

// TestServerLoadAfterReconnect pins the stable session id: a new connection
// loads the session by the id it kept from the earlier run, after matching it
// against the session family of the project.
func TestServerLoadAfterReconnect(t *testing.T) {
	first := startRig(t, [][]provider.Event{textTurn("answer", "stop")})
	first.mustInitialize()
	dir := first.dir
	sessionID := first.mustSession(dir)
	first.client.prompt(10, sessionID, "say it")
	if got := first.client.waitChunk(updateAgentMessage); got != "answer" {
		t.Fatalf("agent chunk = %q, want answer", got)
	}
	if got := first.client.waitResponse("10"); got.Error != nil {
		t.Fatalf("prompt error = %+v", got.Error)
	}

	second := startRigIn(t, dir, "fresh.db", nil)
	second.mustInitialize()
	second.client.send(map[string]any{"jsonrpc": "2.0", "id": "load", "method": methodSessionLoad,
		"params": map[string]any{"sessionId": sessionID, "cwd": dir}})
	if got := second.client.waitChunk(updateUserMessage); got != "say it" {
		t.Fatalf("replayed user chunk = %q, want the prompt", got)
	}
	if got := second.client.waitChunk(updateAgentMessage); got != "answer" {
		t.Fatalf("replayed agent chunk = %q, want the answer", got)
	}
	if got := second.client.waitResponse(`"load"`); got.Error != nil {
		t.Fatalf("session/load on a new connection = %+v", got.Error)
	}
}

// TestServerCloseDuringPrompt pins session/close under a running turn: the
// prompt answers cancelled, the connection stops getting updates for the
// closed id, and the next session/new creates a fresh file instead of
// resurrecting the closed session.
func TestServerCloseDuringPrompt(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "bash", Args: map[string]any{"command": "sleep 30"}}),
	})
	rig.mustInitialize()
	dir := rig.dir
	sessionID := rig.mustSession(dir)
	rig.client.prompt(50, sessionID, "run it")
	rig.client.waitUpdate(updateToolCall)
	rig.client.waitPermission()

	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "close", "method": methodSessionClose, "params": map[string]any{"sessionId": sessionID}})
	responses := rig.client.waitResponsesSkipping("50", "close")
	var stopped promptResult
	if err := json.Unmarshal(responses["50"].Result, &stopped); err != nil || stopped.StopReason != stopCancelled {
		t.Fatalf("prompt result = %s, want cancelled", responses["50"].Result)
	}
	if responses["close"].Error != nil {
		t.Fatalf("session/close error = %+v", responses["close"].Error)
	}
	eventually(t, "the agent to stop", func() bool { return !rig.agent.State().Running })

	rig.client.send(map[string]any{"jsonrpc": "2.0", "id": "new", "method": methodSessionNew, "params": map[string]any{"cwd": dir}})
	created := rig.client.waitResponse(`"new"`)
	if created.Error != nil {
		t.Fatalf("session/new after close error = %+v", created.Error)
	}
	var next newSessionResult
	if err := json.Unmarshal(created.Result, &next); err != nil {
		t.Fatalf("session/new result = %s", created.Result)
	}
	if next.SessionID == sessionID {
		t.Fatal("session/new after close reused the closed session")
	}
}

// waitResponsesSkipping reads until every named response arrived, skipping
// notifications and updates on the way.
func (c *client) waitResponsesSkipping(keys ...string) map[string]wire {
	c.t.Helper()

	want := map[string]bool{}
	for _, key := range keys {
		want[key] = true
	}
	got := map[string]wire{}
	for len(got) < len(want) {
		msg := c.wait()
		if msg.Method != "" {
			continue
		}
		key := responseKey(msg.ID)
		if !want[key] {
			c.t.Fatalf("a response arrived for id %s, want one of %v", msg.ID, keys)
		}
		got[key] = msg
	}

	return got
}

// TestServerPermissionNestedOutcome answers the question in the shape the
// protocol lays out - the decision nested under result.outcome - and the
// allowed call runs. Editors speak this shape; the flat one is covered by
// TestServerPermissionGate.
func TestServerPermissionNestedOutcome(t *testing.T) {
	rig := startRig(t, [][]provider.Event{
		toolTurn(callArgs{ID: "call-1", Name: "bash", Args: map[string]any{"command": "echo ran > made.txt"}}),
		textTurn("ok", "stop"),
	})
	rig.mustInitialize()
	dir := rig.dir
	sessionID := rig.mustSession(dir)

	rig.client.prompt(8, sessionID, "run it")
	if call := rig.client.waitUpdate(updateToolCall); call.Kind != kindExecute {
		t.Fatalf("tool_call = %+v", call)
	}
	requestID, _ := rig.client.waitPermission()
	rig.client.send(map[string]any{"jsonrpc": jsonRPCVersion, "id": requestID, "result": map[string]any{
		"outcome": map[string]any{"outcome": outcomeSelected, "optionId": optionAllowOnce},
	}})
	if done := rig.client.waitUpdate(updateToolCallUpd); done.Status != statusCompleted {
		t.Fatalf("the call ended %q, want completed", done.Status)
	}
	rig.client.waitChunk(updateAgentMessage)
	if got := rig.client.waitResponse("8"); got.Error != nil {
		t.Fatalf("prompt error = %+v", got.Error)
	}
	if _, err := os.Stat(filepath.Join(dir, "made.txt")); err != nil {
		t.Fatalf("the allowed call did not run: %v", err)
	}
}
