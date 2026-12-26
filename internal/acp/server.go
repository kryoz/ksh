package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/transport"
)

// Options configures one ACP server.
type Options struct {
	// Opener opens the project a session/new names. Required.
	Opener Opener
	// Gate is the permission gate the tools of the opened project were wrapped
	// in (app.Options.ToolDecorator). The server binds itself to it for the
	// life of Serve. Nil leaves every gated call refused.
	Gate *Gate
	// AgentInfo names the agent in the initialize answer.
	AgentInfo AgentInfo
	// ErrOut takes the diagnostics: stdout is the protocol. Nil is os.Stderr.
	ErrOut io.Writer
}

// Server speaks ACP v1 over an input and an output stream: one connection,
// one project, one active session and one open session/prompt at a time.
type Server struct {
	opts   Options
	reader *protocol.Reader
	conn   *conn
	errOut io.Writer
	// gone is closed when Serve ends, so every goroutine waiting on the
	// client stops waiting.
	gone     chan struct{}
	goneOnce sync.Once

	mu sync.Mutex
	// initialized is set once initialize was answered.
	initialized bool
	// proj is the open project; nil until the first session/new.
	proj *Project
	// sessions maps every session id the connection issued to its file, and
	// sessionID names the one that answers now. issued is set once a session was
	// adopted or loaded: the first session/new adopts the one the build started,
	// later ones create a new file.
	sessions  map[string]string
	sessionID string
	issued    bool
	// turn is the open session/prompt; nil when no prompt runs.
	turn *turn
	// pending holds the permission questions the client has not answered.
	pending map[string]chan permissionOutcome
	// announcedSeq counts the tool calls whose tool_call update went out,
	// lastCall is the latest of them and announce signals that one did. The
	// core runs calls one at a time, so a gated call asking for permission is
	// the call announced after the previous question: the question waits for
	// that announcement and carries its id, and the client reads the call first.
	announcedSeq int
	askedSeq     int
	lastCall     *protocol.ToolStartData
	announce     chan struct{}
	// sub is the pump's subscription, so a prompt can tell when the queue lost
	// the settled event its answer waits for. droppedLogged is the last drop
	// count the pump said out loud.
	sub           *transport.Subscription
	droppedLogged int64
	// reqSeq numbers the permission questions.
	reqSeq int
}

// NewServer returns a server reading ACP records from in and writing them to
// out, one JSON object per LF-terminated line.
func NewServer(opts Options, in io.Reader, out io.Writer) *Server {
	errOut := opts.ErrOut
	if errOut == nil {
		errOut = os.Stderr
	}

	return &Server{
		opts:     opts,
		reader:   protocol.NewReader(in),
		conn:     &conn{writer: protocol.NewWriter(out)},
		errOut:   errOut,
		gone:     make(chan struct{}),
		sessions: map[string]string{},
		pending:  map[string]chan permissionOutcome{},
		announce: make(chan struct{}, 1),
	}
}

// Serve reads the client until the stream ends or the context does. A prompt
// runs on its own goroutine, so the loop keeps reading and session/cancel
// reaches the agent while the run is in flight. It returns nil on a clean end
// and the stream error otherwise.
func (s *Server) Serve(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if gate := s.opts.Gate; gate != nil {
		gate.bind(s)
		defer gate.unbind()
	}
	defer s.close()

	// The read runs on its own goroutine: a blocked stdin must not keep Serve
	// alive past the context, the way a signal ends it.
	records := make(chan readResult, 1)
	go func() {
		for {
			record, err := s.reader.Read()
			select {
			case records <- readResult{record: record, err: err}:
			case <-ctx.Done():
				return
			}
			if err != nil && !errors.Is(err, protocol.ErrInvalidRecord) {
				return
			}
		}
	}()

	for {
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case next := <-records:
			if errors.Is(next.err, io.EOF) {
				return nil
			}
			if next.err != nil {
				if errors.Is(next.err, protocol.ErrInvalidRecord) {
					s.fail(nil, newError(codeParseError, next.err.Error()))

					continue
				}
				// A record over the size limit leaves the scanner spent: the
				// stream cannot be resynced, so the connection ends with the
				// error said.
				if errors.Is(next.err, protocol.ErrRecordTooLarge) {
					s.fail(nil, newError(codeParseError, next.err.Error()))
				}

				return fmt.Errorf("reading acp record: %w", next.err)
			}

			msg, rpcErr := decodeWire(next.record)
			if rpcErr != nil {
				s.fail(answerableID(msg), rpcErr)

				continue
			}
			req, isRequest := msg.request()
			if req.method == "" {
				s.resolve(msg)

				continue
			}
			s.dispatch(ctx, req, isRequest)
		}
	}
}

// readResult is one read of the input stream: the record, or the error that
// ended it.
type readResult struct {
	record []byte
	err    error
}

// conn serializes the writes of the goroutines that share the output stream.
type conn struct {
	mu     sync.Mutex
	writer *protocol.Writer
}

// dispatch routes one client call to its handler.
func (s *Server) dispatch(ctx context.Context, req request, isRequest bool) {
	if !s.isInitialized() && req.method != methodInitialize {
		if isRequest {
			s.fail(req.id, newError(codeInvalidRequest, "initialize must be answered before "+req.method))
		}

		return
	}

	switch req.method {
	case methodInitialize:
		if isRequest {
			s.initialize(req)
		}
	case methodSessionNew:
		if isRequest {
			s.newSession(ctx, req)
		}
	case methodSessionOptions:
		if isRequest {
			s.sessionOptions(ctx, req)
		}
	case methodSetConfigOption:
		if isRequest {
			s.setConfigOption(ctx, req)
		}
	case methodSessionList:
		if isRequest {
			s.listSessions(ctx, req)
		}
	case methodSessionLoad:
		if isRequest {
			s.setup(ctx, req, true)
		}
	case methodSessionResume:
		if isRequest {
			s.setup(ctx, req, false)
		}
	case methodSessionDelete:
		if isRequest {
			s.deleteSession(ctx, req)
		}
	case methodSessionClose:
		if isRequest {
			s.closeSession(ctx, req)
		}
	case methodSessionPrompt:
		if isRequest {
			s.prompt(ctx, req)
		}
	case methodSessionCancel:
		s.cancel(ctx, req.params)
	default:
		if isRequest {
			s.fail(req.id, newError(codeMethodNotFound, fmt.Sprintf("method %q is not supported", req.method)))
		}
	}
}

// initialize negotiates the protocol version and states what the agent can do.
// Everything the agent does not state, a client reads as unsupported, which is
// the ordinary state of an ACP agent.
func (s *Server) initialize(req request) {
	if s.isInitialized() {
		s.fail(req.id, newError(codeInvalidRequest, "initialize was already answered"))

		return
	}
	var params initializeParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if params.ProtocolVersion == 0 {
		s.fail(req.id, newError(codeInvalidParams, "protocolVersion is required"))
		return
	}
	if params.ProtocolVersion != protocolVersion {
		s.logf("the client speaks ACP %d; the agent answers with %d\n", params.ProtocolVersion, protocolVersion)
	}
	s.mu.Lock()
	s.initialized = true
	s.mu.Unlock()

	s.reply(req.id, initializeResult{
		ProtocolVersion: protocolVersion,
		AgentCapabilities: agentCapabilities{
			LoadSession:         true,
			PromptCapabilities:  promptCapabilities{Image: true},
			SessionCapabilities: sessionCapabilities{Options: struct{}{}},
		},
		AgentInfo:   s.opts.AgentInfo,
		AuthMethods: []authMethod{},
	})
}

// newSession opens the project of cwd and answers the id of its session. The
// first call builds the project, and the build starts a fresh session; a later
// call on the same directory starts another session in place, the way
// new_session does. One connection serves one project: another directory is
// refused, because the tools and the prompt of the open one are bound to it.
func (s *Server) newSession(ctx context.Context, req request) {
	var params newSessionParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if strings.TrimSpace(params.Cwd) == "" {
		s.fail(req.id, newError(codeInvalidParams, "cwd is required"))

		return
	}
	abs, err := filepath.Abs(params.Cwd)
	if err != nil {
		s.fail(req.id, newError(codeInvalidParams, fmt.Sprintf("cwd %q does not resolve: %v", params.Cwd, err)))

		return
	}
	servers, skipped := mcpSpecs(params.McpServers)
	for _, line := range skipped {
		s.logf("session/new: %s\n", line)
	}

	opened := s.project() == nil
	if opened {
		if rpcErr := s.openProject(ctx, abs, servers); rpcErr != nil {
			s.fail(req.id, rpcErr)

			return
		}
	}
	if root := s.project().Root; !samePath(root, abs) {
		s.fail(req.id, newError(codeInvalidParams,
			fmt.Sprintf("one connection serves one project: %s is open, %s was asked for", root, abs)))

		return
	}
	if !opened && len(servers) > 0 {
		s.logf("session/new: the project is open already; %d client mcpServers were not applied\n", len(servers))
	}
	if s.openTurn() != nil {
		s.fail(req.id, newError(codeInvalidParams, "a prompt is running: cancel it before starting a new session"))

		return
	}

	if !s.sessionIssued() {
		// The build the opener made already started a fresh session.
		s.adoptSession(ctx, req, params.ConfigValues)

		return
	}
	_, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdNewSession}, nil)
	if code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}
	s.adoptSession(ctx, req, params.ConfigValues)
}

// adoptSession reads the file of the session the agent writes to and issues
// the id the client addresses it by.
func (s *Server) adoptSession(ctx context.Context, req request, initial []configValue) {
	data, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdGetState}, nil)
	if code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}
	var state struct {
		SessionPath string `json:"session_path"`
	}
	if err := json.Unmarshal(toRaw(data), &state); err != nil {
		s.fail(req.id, newError(codeInternal, "reading the session of the project: "+err.Error()))

		return
	}
	if state.SessionPath == "" {
		s.fail(req.id, newError(codeInternal, "the project has no session file"))

		return
	}
	id := sessionIDForPath(state.SessionPath)
	s.mu.Lock()
	// The id that was replaced stays mapped: session/list hands ids out
	// for the whole family, and any of them may be loaded later.
	s.sessions[id] = state.SessionPath
	s.sessionID = id
	s.issued = true
	s.mu.Unlock()

	s.applyConfigValues(ctx, initial)

	s.reply(req.id, newSessionResult{SessionID: id, ConfigOptions: s.modelOptions(ctx)})
}

// openProject opens the project of a directory and starts the event pump for
// it. The servers are the MCP servers the setup call carried; it is the shared
// body of every call that needs the project built.
func (s *Server) openProject(ctx context.Context, abs string, servers []MCPServer) *rpcError {
	info, err := os.Stat(abs)
	if err != nil || !info.IsDir() {
		return newError(codeInvalidParams, fmt.Sprintf("cwd %q is not a directory", abs))
	}
	proj, err := s.opts.Opener.Open(ctx, abs, servers)
	if err != nil {
		return newError(codeInternal, "opening the project: "+err.Error())
	}
	s.mu.Lock()
	s.proj = &proj
	sub := proj.Hub.Subscribe()
	s.sub = sub
	s.mu.Unlock()
	go s.pump(ctx, sub)

	return nil
}

// sessionOptions answers what a session on cwd would start with. The catalog
// lives in the project build, so answering builds the project; no session id
// is issued and the conversation is left untouched.
func (s *Server) sessionOptions(ctx context.Context, req request) {
	var params sessionOptionsParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if strings.TrimSpace(params.Cwd) == "" {
		s.fail(req.id, newError(codeInvalidParams, "cwd is required"))

		return
	}
	abs, err := filepath.Abs(params.Cwd)
	if err != nil {
		s.fail(req.id, newError(codeInvalidParams, fmt.Sprintf("cwd %q does not resolve: %v", params.Cwd, err)))

		return
	}
	if s.project() == nil {
		if rpcErr := s.openProject(ctx, abs, nil); rpcErr != nil {
			s.fail(req.id, rpcErr)

			return
		}
	}
	if root := s.project().Root; !samePath(root, abs) {
		s.fail(req.id, newError(codeInvalidParams,
			fmt.Sprintf("one connection serves one project: %s is open, %s was asked for", root, abs)))

		return
	}

	s.reply(req.id, sessionOptionsResult{ConfigOptions: s.modelOptions(ctx)})
}

// setConfigOption changes one option of the open session. The model is the
// option the adapter offers; anything else is a bad parameter.
func (s *Server) setConfigOption(ctx context.Context, req request) {
	var params setConfigOptionParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if rpcErr := s.checkSession(params.SessionID); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if params.ConfigID != configIDModel {
		s.fail(req.id, newError(codeInvalidParams, fmt.Sprintf("configId %q is not a known option", params.ConfigID)))

		return
	}
	raw, err := json.Marshal(protocol.SetModelParams{Model: params.Value})
	if err != nil {
		s.fail(req.id, newError(codeInternal, "encoding the command: "+err.Error()))

		return
	}
	_, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdSetModel, Params: raw}, nil)
	if code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}

	s.reply(req.id, setConfigOptionResult{ConfigOptions: s.modelOptions(ctx)})
}

// modelOptions builds the model selector out of the catalog of the open
// project and the model the agent runs on.
func (s *Server) modelOptions(ctx context.Context) []sessionConfig {
	proj := s.project()
	if proj == nil {
		return []sessionConfig{}
	}

	var models []provider.Model
	if data, code, message := proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdListModels}, nil); code != "" {
		s.logf("model selector: listing models: %s\n", message)
	} else if list, ok := data.([]provider.Model); ok {
		models = list
	} else if err := json.Unmarshal(toRaw(data), &models); err != nil {
		s.logf("model selector: decoding models: %v\n", err)
	}
	var state struct {
		Model string `json:"model"`
	}
	if data, code, message := proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdGetState}, nil); code != "" {
		s.logf("model selector: reading the state: %s\n", message)
	} else if err := json.Unmarshal(toRaw(data), &state); err != nil {
		s.logf("model selector: decoding the state: %v\n", err)
	}
	options := make([]configSelectOption, 0, len(models))
	for _, model := range models {
		options = append(options, configSelectOption{Value: model.ID, Name: model.ID, Description: model.Provider})
	}

	return []sessionConfig{{
		ID:           configIDModel,
		Name:         "Model",
		Category:     configCategoryModel,
		Type:         configTypeSelect,
		CurrentValue: state.Model,
		Options:      options,
	}}
}

// prompt starts a turn and holds the request open until the run settles. The
// turn is opened here, in the read loop, so a second prompt that arrives
// while the first runs is refused and never turned into a steer.
func (s *Server) prompt(ctx context.Context, req request) {
	var params promptParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	message, images, rpcErr := promptPayload(params.Prompt)
	if rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if rpcErr := s.checkSession(params.SessionID); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if s.project() == nil || s.currentSession() == "" {
		s.fail(req.id, newError(codeInvalidParams, "no session is open: call session/new first"))

		return
	}

	// The turn opens and the prompt leaves here, in the read loop: a second
	// prompt that arrives while this one runs finds it and is refused, and a
	// session/cancel that follows finds the run already started.
	s.mu.Lock()
	if s.turn != nil {
		s.mu.Unlock()
		s.fail(req.id, newError(codeInvalidParams, "a prompt is already running: session/cancel it first"))

		return
	}
	t := newTurn()
	s.turn = t
	s.mu.Unlock()

	raw, err := json.Marshal(protocol.PromptParams{Message: message, Images: images})
	if err != nil {
		s.endTurn(t)
		s.fail(req.id, newError(codeInternal, "encoding the prompt: "+err.Error()))

		return
	}
	_, code, dispatchMsg := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdPrompt, Params: raw}, nil)
	if code != "" {
		s.endTurn(t)
		s.fail(req.id, dispatchError(code, dispatchMsg))

		return
	}
	go s.waitTurn(ctx, req.id, t)
}

// waitTurn answers the open session/prompt when the run settles.
func (s *Server) waitTurn(ctx context.Context, id json.RawMessage, t *turn) {
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case outcome := <-t.done:
			if outcome.failed != "" {
				s.fail(id, newError(codeInternal, outcome.failed))
			} else {
				s.reply(id, promptResult{StopReason: outcome.reason})
			}
			return
		case <-ctx.Done():
			s.endTurn(t)

			return
		case <-s.gone:
			return
		case <-ticker.C:
			// The subscription queue drops its oldest events, and a dropped
			// agent_settled would leave the request open forever. A settled
			// run that the pump never saw is answered from the state it left
			// behind instead.
			if s.settledLost() {
				s.settleLost(t)
			}
		}
	}
}

// settledLost reports that the run ended without the pump seeing the settled
// event: events were dropped and the agent no longer runs.
func (s *Server) settledLost() bool {
	s.mu.Lock()
	sub := s.sub
	s.mu.Unlock()
	if sub == nil || sub.Dropped() == 0 {
		return false
	}

	return !s.agentRunning()
}

// agentRunning asks the dispatcher for the state of the agent.
func (s *Server) agentRunning() bool {
	proj := s.project()
	if proj == nil {
		return false
	}
	data, code, _ := proj.Dispatcher.Dispatch(context.Background(), protocol.Command{ID: "acp", Type: protocol.CmdGetState}, nil)
	if code != "" {
		return true
	}
	var state struct {
		Running bool `json:"running"`
	}
	if err := json.Unmarshal(toRaw(data), &state); err != nil {
		return true
	}

	return state.Running
}

// settleLost closes the open turn the way settle does, for a run whose settled
// event the queue dropped. It reports whether it closed the turn.
func (s *Server) settleLost(t *turn) bool {
	s.mu.Lock()
	if s.turn != t {
		s.mu.Unlock()

		return false
	}
	outcome := turnOutcome{reason: t.stopReason()}
	if t.lastStop == "" && t.failed != "" {
		outcome.failed = t.failed
	}
	s.turn = nil
	s.mu.Unlock()

	t.done <- outcome
	t.finish()
	return true
}

// cancel aborts the running turn. The notification is answered by nothing;
// the open session/prompt answers cancelled once the run settles.
func (s *Server) cancel(ctx context.Context, raw json.RawMessage) {
	var params sessionIDParams
	if decodeParams(raw, &params) != nil || s.checkSession(params.SessionID) != nil {
		s.logf("session/cancel for a session this connection does not serve was ignored\n")

		return
	}
	s.mu.Lock()
	if s.turn != nil {
		s.turn.cancelled = true
	}
	s.mu.Unlock()
	if proj := s.project(); proj != nil {
		_, _, _ = proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdAbort}, nil)
	}
}

// pump forwards the events of the agent until the connection ends.
func (s *Server) pump(ctx context.Context, sub *transport.Subscription) {
	defer sub.Close()

	events := sub.Events()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Done():
			return
		case event := <-events:
			s.onEvent(event)
			if dropped := sub.Dropped(); dropped > s.droppedLogged {
				s.droppedLogged = dropped
				s.logf("the event queue dropped %d events; the stream may have gaps\n", dropped)
			}
		}
	}
}

// onEvent maps one agent event onto the wire.
func (s *Server) onEvent(event protocol.Event) {
	switch event.Type {
	case protocol.EventTurnEnd:
		var data protocol.TurnEndData
		if json.Unmarshal(event.Data, &data) != nil {
			return
		}
		s.mu.Lock()
		if s.turn != nil {
			s.turn.lastStop = data.StopReason
		}
		s.mu.Unlock()
	case protocol.EventAgentSettled:
		s.settle()
	case protocol.EventLog:
		var data protocol.LogData
		if json.Unmarshal(event.Data, &data) == nil && (data.Level == "error" || data.Level == "warn") {
			if data.Level == "error" {
				s.mu.Lock()
				if s.turn != nil && s.turn.lastStop == "" && s.turn.failed == "" {
					s.turn.failed = data.Message
				}
				s.mu.Unlock()
			}
			s.logf("%s: %s\n", data.Level, data.Message)
		}
	case protocol.EventToolStart:
		var data protocol.ToolStartData
		if json.Unmarshal(event.Data, &data) != nil {
			return
		}
		s.forwardUpdate(event)
		s.mu.Lock()
		s.lastCall = &data
		s.announcedSeq++
		s.mu.Unlock()
		select {
		case s.announce <- struct{}{}:
		default:
		}
	case protocol.EventTextDelta, protocol.EventThinkingDelta, protocol.EventToolUpdate, protocol.EventToolEnd:
		s.forwardUpdate(event)
	}
}

// forwardUpdate maps an event onto its session update and puts it on the wire.
func (s *Server) forwardUpdate(event protocol.Event) {
	s.mu.Lock()
	id, root := s.sessionID, ""
	if s.proj != nil {
		root = s.proj.Root
	}
	s.mu.Unlock()

	if update, ok := updateFor(event, root); ok {
		s.notify(methodSessionUpdate, sessionUpdateParams{SessionID: id, Update: update})
	}
}

// announceWait bounds how long a permission question waits for the tool_call
// update of its call: the pump is a goroutine of its own, and a client must
// never be left without the question because an event was lost.
const announceWait = time.Second

// replayPageSize bounds one page of the history a session/load replays.
const replayPageSize = 100

// awaitAnnouncement returns the id of the call announced after the previous
// permission question, once it is the call asking: the same name and the same
// arguments. The core runs calls one at a time, so that announcement is the
// gated call. The id is empty when nothing matching was announced within the
// bound, and a call the stream never announced does not wait for another.
func (s *Server) awaitAnnouncement(ctx context.Context, name string, args json.RawMessage) string {
	timer := time.NewTimer(announceWait)
	defer timer.Stop()

	for {
		s.mu.Lock()
		seq, asked, last := s.announcedSeq, s.askedSeq, s.lastCall
		s.mu.Unlock()
		if seq > asked && last != nil && last.Name == name && bytes.Equal(last.Args, args) {
			s.mu.Lock()
			s.askedSeq = seq
			s.mu.Unlock()

			return last.ID
		}

		select {
		case <-s.announce:
		case <-timer.C:
			s.logf("the tool_call update of %s did not arrive before its permission question\n", name)

			return ""
		case <-ctx.Done():
			return ""
		case <-s.gone:
			return ""
		}
	}
}

// settle closes the open turn with the reason the run ended by.
func (s *Server) settle() {
	s.mu.Lock()
	t := s.turn
	s.turn = nil
	// The reason is read under the lock: cancel and the last turn_end write
	// the same fields, and a late read would answer end_turn for a cancel.
	var outcome turnOutcome
	if t != nil {
		outcome.reason = t.stopReason()
		if t.lastStop == "" && t.failed != "" {
			outcome.failed = t.failed
		}
	}
	s.mu.Unlock()
	if t == nil {
		return
	}

	t.done <- outcome
	t.finish()
}

// requestPermission asks the client about one gated call and waits for the
// answer, the end of the turn or the end of the connection.
func (s *Server) requestPermission(ctx context.Context, name string, args json.RawMessage) (permissionOutcome, error) {
	s.mu.Lock()
	id := fmt.Sprintf("permission-%d", s.reqSeq)
	s.reqSeq++
	sessionID, root := s.sessionID, ""
	if s.proj != nil {
		root = s.proj.Root
	}
	answer := make(chan permissionOutcome, 1)
	s.pending[id] = answer
	s.mu.Unlock()
	defer s.dropPending(id)

	call := describe(name, args, root)
	call.ToolCallID = s.awaitAnnouncement(ctx, name, args)
	call.Status = statusPending
	s.send(outgoingRequest{
		JSONRPC: jsonRPCVersion,
		ID:      id,
		Method:  methodRequestPermission,
		Params: requestPermissionParams{
			SessionID: sessionID,
			ToolCall:  call,
			Options: []permissionOption{
				{OptionID: optionAllowOnce, Name: "Allow", Kind: optionAllowOnce},
				{OptionID: optionAllowAlways, Name: "Always allow", Kind: optionAllowAlways},
				{OptionID: optionRejectOnce, Name: "Reject", Kind: optionRejectOnce},
				{OptionID: optionRejectAlways, Name: "Always reject", Kind: optionRejectAlways},
			},
		},
	})

	select {
	case outcome := <-answer:
		return outcome, nil
	case <-ctx.Done():
		return permissionOutcome{}, fmt.Errorf("the turn ended before the client answered: %w", ctx.Err())
	case <-s.gone:
		return permissionOutcome{}, errors.New("the client connection is closed")
	}
}

// resolve hands a client response to the permission question it answers.
func (s *Server) resolve(msg wire) {
	key := responseKey(msg.ID)
	s.mu.Lock()
	answer := s.pending[key]
	delete(s.pending, key)
	s.mu.Unlock()
	if answer == nil {
		s.logf("a response names no pending request: %s\n", string(msg.ID))

		return
	}

	if msg.Error != nil {
		s.logf("the client refused to answer a permission request: %d %s\n", msg.Error.Code, msg.Error.Message)
		answer <- permissionOutcome{Outcome: outcomeCancelled}

		return
	}
	outcome, ok := parsePermissionOutcome(msg.Result)
	if !ok {
		s.logf("a permission answer is not an outcome: %s\n", string(msg.Result))
	}
	answer <- outcome
}

// parsePermissionOutcome reads the decision the client answered with. The
// protocol carries it nested under result.outcome; the flat pair and the bare
// string are accepted the same way, so a client that speaks neither shape is
// not confused with a refusal. ok is false when the answer names no outcome,
// and the decision is cancelled.
func parsePermissionOutcome(raw []byte) (permissionOutcome, bool) {
	cancelled := permissionOutcome{Outcome: outcomeCancelled}

	var envelope struct {
		Outcome json.RawMessage `json:"outcome"`
	}
	if err := json.Unmarshal(raw, &envelope); err == nil {
		if trimmed := bytes.TrimSpace(envelope.Outcome); len(trimmed) > 0 && trimmed[0] == '{' {
			var outcome permissionOutcome
			if err := json.Unmarshal(trimmed, &outcome); err != nil {
				return cancelled, false
			}
			if outcome.Outcome != outcomeSelected && outcome.Outcome != outcomeCancelled {
				return cancelled, false
			}

			return outcome, true
		}
	}

	var flat permissionOutcome
	if err := json.Unmarshal(raw, &flat); err == nil && (flat.Outcome == outcomeSelected || flat.Outcome == outcomeCancelled) {
		return flat, true
	}

	var bare string
	if err := json.Unmarshal(raw, &bare); err == nil && (bare == outcomeSelected || bare == outcomeCancelled) {
		return permissionOutcome{Outcome: bare}, true
	}

	return cancelled, false
}

// checkSession validates the session a call names: absent is a bad parameter,
// another id is an unknown session.
func (s *Server) checkSession(id string) *rpcError {
	if id == "" {
		return newError(codeInvalidParams, "sessionId is required")
	}
	if id != s.currentSession() {
		return unknownSession(id)
	}

	return nil
}

// unknownSession builds the error of an id this connection does not serve.
func unknownSession(id string) *rpcError {
	return newError(codeUnknownSession, "the session is not served by this connection").
		withData(sessionIDParams{SessionID: id})
}

// endTurn drops a turn the dispatcher refused, so the next prompt is not
// refused as a parallel one.
func (s *Server) endTurn(t *turn) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.turn == t {
		s.turn = nil
		t.finish()
	}
}

// dropPending forgets a permission question nobody will answer anymore.
func (s *Server) dropPending(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.pending, id)
}

// close ends the connection: the open run is aborted and every waiter is
// released. It is safe to call more than once.
func (s *Server) close() {
	s.goneOnce.Do(func() {
		if proj := s.project(); proj != nil {
			_, _, _ = proj.Dispatcher.Dispatch(context.Background(), protocol.Command{ID: "acp", Type: protocol.CmdAbort}, nil)
		}
		close(s.gone)
	})
}

// reply answers a request with a result.
func (s *Server) reply(id json.RawMessage, result any) {
	s.send(response{JSONRPC: jsonRPCVersion, ID: id, Result: result})
}

// fail answers a request with an error.
func (s *Server) fail(id json.RawMessage, rpcErr *rpcError) {
	s.send(response{JSONRPC: jsonRPCVersion, ID: id, Error: rpcErr})
}

// notify sends a message nobody answers.
func (s *Server) notify(method string, params any) {
	s.send(notification{JSONRPC: jsonRPCVersion, Method: method, Params: params})
}

// send writes one record. A stream that cannot be written to is a connection
// that is gone: the waiters are released instead of parking on it.
func (s *Server) send(v any) {
	s.conn.mu.Lock()
	err := s.conn.writer.Write(v)
	s.conn.mu.Unlock()
	if err != nil {
		s.logf("writing to the client: %v\n", err)
		s.close()
	}
}

// logf writes a diagnostic to the error stream.
func (s *Server) logf(format string, args ...any) {
	_, _ = fmt.Fprintf(s.errOut, "ksh acp: "+format, args...)
}

func (s *Server) isInitialized() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.initialized
}

func (s *Server) project() *Project {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.proj
}

// sessionIssued reports whether a session was already adopted or loaded: the
// first session/new adopts the session the build started, later ones create one.
func (s *Server) sessionIssued() bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.issued
}

func (s *Server) openTurn() *turn {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.turn
}

func (s *Server) currentSession() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sessionID
}

// listSessions answers the session files of the project family, newest first.
// Every file gets an opaque id the connection keeps mapped to its path, so a
// later session/load can name any of them.
func (s *Server) listSessions(ctx context.Context, req request) {
	var params sessionListParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if params.Cursor != "" {
		s.fail(req.id, newError(codeInvalidParams, "cursor is not supported: the whole family is answered at once"))

		return
	}
	cwd := params.Cwd
	if strings.TrimSpace(cwd) == "" && s.project() != nil {
		cwd = s.project().Root
	}
	if rpcErr := s.ensureProject(ctx, cwd, nil); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	data, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdListSessions}, nil)
	if code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}
	var page struct {
		Sessions []sessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(toRaw(data), &page); err != nil {
		s.fail(req.id, newError(codeInternal, "reading the sessions of the project: "+err.Error()))

		return
	}

	root := s.project().Root
	infos := make([]sessionInfo, 0, len(page.Sessions))
	for _, summary := range page.Sessions {
		id := s.idForPath(summary.Path)
		infos = append(infos, sessionInfo{
			SessionID: id,
			Cwd:       root,
			Title:     summary.FirstText,
			UpdatedAt: summary.ModifiedAt.UTC().Format(time.RFC3339),
			Meta:      sessionMeta{MessageCount: summary.Messages},
		})
	}

	s.reply(req.id, sessionListResult{Sessions: infos})
}

// sessionSummary is one row of the list_sessions answer.
type sessionSummary struct {
	Path       string    `json:"path"`
	FirstText  string    `json:"first_text,omitempty"`
	ModifiedAt time.Time `json:"modified_at"`
	Messages   int       `json:"messages"`
}

// setup is the shared body of session/load and session/resume: the session
// named by its id is resumed onto the project of cwd, its config options are
// applied, and session/load replays the conversation before the answer goes
// out. session/resume answers without the replay.
func (s *Server) setup(ctx context.Context, req request, replay bool) {
	var params setupParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if params.SessionID == "" {
		s.fail(req.id, newError(codeInvalidParams, "sessionId is required"))

		return
	}
	if s.openTurn() != nil {
		s.fail(req.id, newError(codeInvalidParams, "a prompt is running: cancel it before switching sessions"))

		return
	}
	servers, skipped := mcpSpecs(params.McpServers)
	for _, line := range skipped {
		s.logf("session setup: %s\n", line)
	}
	opened := s.project() == nil
	if rpcErr := s.ensureProject(ctx, params.Cwd, servers); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if !opened && len(servers) > 0 {
		s.logf("session setup: the project is open already; %d client mcpServers were not applied\n", len(servers))
	}
	path, rpcErr := s.resolveSessionPath(ctx, params.SessionID)
	if rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	raw, err := json.Marshal(protocol.ResumeSessionParams{Path: path})
	if err != nil {
		s.fail(req.id, newError(codeInternal, "encoding the command: "+err.Error()))

		return
	}
	if _, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdResumeSession, Params: raw}, nil); code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}
	s.mu.Lock()
	s.sessionID = params.SessionID
	s.issued = true
	s.mu.Unlock()

	s.applyConfigValues(ctx, params.ConfigValues)
	if replay {
		s.replayHistory(ctx, params.SessionID)
	}

	s.reply(req.id, setupResult{ConfigOptions: s.modelOptions(ctx)})
}

// deleteSession removes a session file of the family. The open session is
// refused: the agent writes to it, and a running client must not have its
// conversation unlinked under it.
func (s *Server) deleteSession(ctx context.Context, req request) {
	var params sessionIDParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	path, rpcErr := s.resolveSessionPath(ctx, params.SessionID)
	if rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if params.SessionID == s.currentSession() {
		s.fail(req.id, newError(codeInvalidParams, "the session is open: load another one before deleting it"))

		return
	}
	raw, err := json.Marshal(protocol.DeleteSessionParams{Path: path})
	if err != nil {
		s.fail(req.id, newError(codeInternal, "encoding the command: "+err.Error()))

		return
	}
	if _, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdDeleteSession, Params: raw}, nil); code != "" {
		s.fail(req.id, dispatchError(code, message))

		return
	}
	s.mu.Lock()
	delete(s.sessions, params.SessionID)
	s.mu.Unlock()

	s.reply(req.id, struct{}{})
}

// closeSession cancels any work of the session and frees it on this
// connection. It is idempotent: an id that names nothing still answers empty.
func (s *Server) closeSession(ctx context.Context, req request) {
	var params sessionIDParams
	if rpcErr := decodeParams(req.params, &params); rpcErr != nil {
		s.fail(req.id, rpcErr)

		return
	}
	if _, known := s.sessionPath(params.SessionID); !known {
		s.reply(req.id, struct{}{})

		return
	}
	if params.SessionID == s.currentSession() {
		s.mu.Lock()
		t := s.turn
		if t != nil {
			t.cancelled = true
		}
		s.mu.Unlock()
		if proj := s.project(); proj != nil {
			_, _, _ = proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdAbort}, nil)
		}
		if t != nil {
			select {
			case <-t.finished:
			case <-ctx.Done():
			case <-s.gone:
			}
		}
		s.mu.Lock()
		if s.sessionID == params.SessionID {
			s.sessionID = ""
		}
		s.mu.Unlock()
	}
	s.mu.Lock()
	delete(s.sessions, params.SessionID)
	s.mu.Unlock()

	s.reply(req.id, struct{}{})
}

// replayHistory streams the conversation of the active session to the client
// the way a live turn does, before the session/load answer goes out.
func (s *Server) replayHistory(ctx context.Context, sessionID string) {
	proj := s.project()
	if proj == nil {
		return
	}
	root := proj.Root
	offset := 0
	for {
		params, err := json.Marshal(protocol.MessagesParams{Offset: offset, Limit: replayPageSize})
		if err != nil {
			s.logf("session/load: encoding the history page: %v\n", err)

			return
		}
		data, code, message := proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdGetMessages, Params: params}, nil)
		if code != "" || data == nil {
			s.logf("session/load: the history of the session was not read: %s\n", code+message)

			return
		}
		var page protocol.MessagesPage
		if err := json.Unmarshal(toRaw(data), &page); err != nil {
			s.logf("session/load: the history of the session was not decoded: %v\n", err)

			return
		}
		for _, msg := range page.Messages {
			for _, update := range replayFor(msg, root) {
				s.notify(methodSessionUpdate, sessionUpdateParams{SessionID: sessionID, Update: update})
			}
		}
		offset += len(page.Messages)
		if len(page.Messages) == 0 || offset >= page.Total {
			return
		}
	}
}

// applyConfigValues applies the initial values a setup call carried, the way
// session/set_config_option would have. An unknown option is ignored, not
// refused: the protocol asks the session to start on its default instead.
func (s *Server) applyConfigValues(ctx context.Context, initial []configValue) {
	for _, value := range initial {
		if value.ConfigID != configIDModel {
			s.logf("configOption %q is not a known option\n", value.ConfigID)

			continue
		}
		raw, err := json.Marshal(protocol.SetModelParams{Model: value.Value})
		if err != nil {
			continue
		}
		if _, code, message := s.project().Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdSetModel, Params: raw}, nil); code != "" {
			s.logf("configOption model=%s ignored: %s\n", value.Value, message)
		}
	}
}

// ensureProject resolves the directory a call names and opens the project of
// it, passing the client MCP servers into the build. A project that is open
// already must match: one connection serves one project.
func (s *Server) ensureProject(ctx context.Context, cwd string, servers []MCPServer) *rpcError {
	if strings.TrimSpace(cwd) == "" {
		return newError(codeInvalidParams, "cwd is required")
	}
	abs, err := filepath.Abs(cwd)
	if err != nil {
		return newError(codeInvalidParams, fmt.Sprintf("cwd %q does not resolve: %v", cwd, err))
	}
	if s.project() == nil {
		if rpcErr := s.openProject(ctx, abs, servers); rpcErr != nil {
			return rpcErr
		}
	}
	if root := s.project().Root; !samePath(root, abs) {
		return newError(codeInvalidParams,
			fmt.Sprintf("one connection serves one project: %s is open, %s was asked for", root, abs))
	}

	return nil
}

// sessionPath returns the file an issued session id names.
func (s *Server) sessionPath(id string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	path, ok := s.sessions[id]

	return path, ok
}

// idForPath returns the id a session file answers by and keeps the file mapped
// to it, so a later session/load or session/delete names it without listing.
func (s *Server) idForPath(path string) string {
	id := sessionIDForPath(path)
	s.mu.Lock()
	s.sessions[id] = path
	s.mu.Unlock()

	return id
}

// resolveSessionPath returns the file an id names. A connection that kept an id
// from an earlier run does not have it in the map yet: the family of the open
// project is matched by the deterministic id of each file.
func (s *Server) resolveSessionPath(ctx context.Context, id string) (string, *rpcError) {
	if path, known := s.sessionPath(id); known {
		return path, nil
	}
	proj := s.project()
	if proj == nil {
		return "", unknownSession(id)
	}
	data, code, message := proj.Dispatcher.Dispatch(ctx, protocol.Command{ID: "acp", Type: protocol.CmdListSessions}, nil)
	if code != "" {
		return "", newError(codeInternal, "listing the sessions of the project: "+message)
	}
	var page struct {
		Sessions []sessionSummary `json:"sessions"`
	}
	if err := json.Unmarshal(toRaw(data), &page); err != nil {
		return "", newError(codeInternal, "reading the sessions of the project: "+err.Error())
	}
	for _, summary := range page.Sessions {
		if sessionIDForPath(summary.Path) == id {
			s.mu.Lock()
			s.sessions[id] = summary.Path
			s.mu.Unlock()

			return summary.Path, nil
		}
	}

	return "", unknownSession(id)
}

// promptPayload folds the content blocks of a prompt into the message and the
// images the ksh command carries. Text blocks join with newlines; an image
// block is base64 with its MIME type, validated where the command validates
// every attachment. A resource link becomes a text reference the model can
// read itself. Anything else is a bad parameter.
func promptPayload(blocks []promptBlock) (string, []protocol.ImagePayload, *rpcError) {
	var (
		texts  []string
		images []protocol.ImagePayload
	)
	for i, block := range blocks {
		switch block.Type {
		case blockText:
			if block.Text != "" {
				texts = append(texts, block.Text)
			}
		case blockImage:
			if block.Data == "" || block.MimeType == "" {
				return "", nil, newError(codeInvalidParams, fmt.Sprintf("prompt[%d]: an image block needs data and mimeType", i))
			}
			images = append(images, protocol.ImagePayload{MIME: block.MimeType, DataB64: block.Data})
		case blockResourceLink:
			if block.URI == "" {
				return "", nil, newError(codeInvalidParams, fmt.Sprintf("prompt[%d]: a resource_link block needs a uri", i))
			}
			if block.Name != "" {
				texts = append(texts, block.Name+" ("+block.URI+")")
			} else {
				texts = append(texts, block.URI)
			}
		default:
			return "", nil, newError(codeInvalidParams, fmt.Sprintf("prompt[%d]: block type %q is not supported", i, block.Type))
		}
	}
	if len(texts) == 0 && len(images) == 0 {
		return "", nil, newError(codeInvalidParams, "prompt is required")
	}

	return strings.Join(texts, "\n"), images, nil
}

// dispatchError maps the failure of a ksh command onto a JSON-RPC error.
func dispatchError(code, message string) *rpcError {
	switch code {
	case "bad_params", "busy", "unknown_command", "unknown_model":
		return newError(codeInvalidParams, message)
	}

	return newError(codeInternal, message)
}

// answerableID returns the id an error to a malformed record is sent under:
// the id the record carried when it is readable, null otherwise.
func answerableID(msg wire) json.RawMessage {
	if validID(msg.ID) && !isNullID(msg.ID) {
		return msg.ID
	}

	return nil
}

// samePath compares two directories as the one project they name.
func samePath(a, b string) bool {
	return filepath.Clean(a) == filepath.Clean(b)
}

// toRaw encodes the data of a command answer for the reader that follows.
func toRaw(data any) json.RawMessage {
	raw, err := json.Marshal(data)
	if err != nil {
		return nil
	}

	return raw
}
