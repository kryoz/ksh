// Package transport serves the ksh protocol over a byte stream. The stdio
// transport is shared by the TUI client and, later, by the WebSocket one.
package transport

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// bashTimeout bounds one direct bash command from the client.
const bashTimeout = 60 * time.Second

// maxPromptImageBytes bounds one attachment of a prompt: the record limit is
// 32 MB, and a client that sends more than this is sending a file, not a
// picture.
const maxPromptImageBytes = 8 << 20

// SessionRotator manages the session file of a running agent: it starts a
// fresh session in place, lists the sessions of the project, and switches to an
// existing one. It is the app's method set, injected so the transport does not
// import the app.
type SessionRotator interface {
	NewSession() (string, error)
	ListSessions() ([]session.Summary, error)
	ResumeSession(path string) (string, error)
}

// RTKReporter answers the /rtk command of the output optimizer. It is the
// app's method, injected so the transport does not import the app.
type RTKReporter interface {
	RTK(ctx context.Context, action string) (json.RawMessage, error)
}

// Researcher answers the /research command: one child run on the parent's
// prefix. It is the app's method, injected so the transport does not import the
// app.
type Researcher interface {
	Research(ctx context.Context, goal, scope, report string) (json.RawMessage, error)
}

// LangDetector answers the /detect-lang command: scan the project for its
// primary programming language and store it in the project config. It is the
// app's method, injected so the transport does not import the app.
type LangDetector interface {
	DetectLang(ctx context.Context) (json.RawMessage, error)
}

// Server answers protocol commands for one agent.
type Server struct {
	agent      *core.Agent
	catalog    *config.Catalog
	sessions   SessionRotator
	rtkReport  RTKReporter
	research   Researcher
	detectLang LangDetector
	reader     *protocol.Reader
	writer     *protocol.Writer

	mu sync.Mutex
}

// NewServer returns a server speaking JSONL over in/out. sessions, rtkReport
// and researcher may be nil, which leaves new_session, rtk, research and
// detect_lang unsupported.
func NewServer(agent *core.Agent, catalog *config.Catalog, sessions SessionRotator, rtkReport RTKReporter, researcher Researcher, detector LangDetector, in io.Reader, out io.Writer) *Server {
	return &Server{
		agent:      agent,
		catalog:    catalog,
		sessions:   sessions,
		rtkReport:  rtkReport,
		research:   researcher,
		detectLang: detector,
		reader:     protocol.NewReader(in),
		writer:     protocol.NewWriter(out),
	}
}

// Serve reads commands until the stream ends, answering each one and
// forwarding agent events as they arrive.
func (s *Server) Serve(ctx context.Context) error {
	go s.pump(ctx)

	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		record, err := s.reader.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			s.write(protocol.NewErrorResponse(protocol.Command{ID: "", Type: "frame"}, "frame_error", err.Error()))
			continue
		}

		var cmd protocol.Command
		if err := json.Unmarshal(record, &cmd); err != nil {
			s.write(protocol.NewErrorResponse(protocol.Command{Type: "command"}, "command_error", err.Error()))
			continue
		}
		s.handle(ctx, cmd)
	}
}

func (s *Server) pump(ctx context.Context) {
	events := s.agent.Events()
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-events:
			s.write(ev)
		}
	}
}

func (s *Server) handle(ctx context.Context, cmd protocol.Command) {
	data, code, message := s.dispatch(ctx, cmd)
	if code != "" {
		s.write(protocol.NewErrorResponse(cmd, code, message))
		return
	}
	response, err := protocol.NewResponse(cmd, data)
	if err != nil {
		s.write(protocol.NewErrorResponse(cmd, "encode_error", err.Error()))
		return
	}
	s.write(response)
}

func (s *Server) dispatch(ctx context.Context, cmd protocol.Command) (any, string, string) {
	switch cmd.Type {
	case protocol.CmdPrompt:
		return s.prompt(ctx, cmd)
	case protocol.CmdSteer:
		return s.steer(cmd)
	case protocol.CmdAbort:
		s.agent.Abort()
		return nil, "", ""
	case protocol.CmdGetState:
		return s.agent.State(), "", ""
	case protocol.CmdGetMessages:
		return s.agent.Messages(), "", ""
	case protocol.CmdSetModel:
		return s.setModel(cmd)
	case protocol.CmdListModels:
		return s.catalog.List(), "", ""
	case protocol.CmdAnalyzeRequest:
		return s.analyze()
	case protocol.CmdGetCommands:
		return s.commands(), "", ""
	case protocol.CmdBash:
		return s.bash(ctx, cmd)
	case protocol.CmdRTK:
		return s.rtk(ctx, cmd)
	case protocol.CmdResearch:
		return s.runResearch(ctx, cmd)
	case protocol.CmdDetectLang:
		return s.runDetectLang(ctx, cmd)
	case protocol.CmdNewSession:
		return s.newSession()
	case protocol.CmdListSessions:
		return s.listSessions()
	case protocol.CmdResumeSession:
		return s.resumeSession(cmd)
	default:
		return nil, "unknown_command", fmt.Sprintf("command %q is not supported", cmd.Type)
	}
}

func (s *Server) prompt(ctx context.Context, cmd protocol.Command) (any, string, string) {
	var params protocol.PromptParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	if params.Message == "" {
		return nil, "bad_params", "message is required"
	}

	images, code, message := wireImages(params.Images)
	if code != "" {
		return nil, code, message
	}

	if params.Mode == protocol.ModeSteer {
		s.agent.SteerImages(params.Message, images)
		return nil, "", ""
	}
	// A follow-up only has a queue to join while a run is in progress: the core
	// drains it at the end of that run. On an idle agent it would sit there
	// forever, so the message goes straight into a run instead.
	if params.Mode == protocol.ModeFollowUp && s.agent.State().Running {
		s.agent.FollowUpImages(params.Message, images)
		return nil, "", ""
	}
	if err := s.agent.PromptImages(ctx, params.Message, images); err != nil {
		return nil, "prompt_failed", err.Error()
	}
	return map[string]any{"accepted": true}, "", ""
}

// wireImages validates prompt attachments and turns them into provider images.
// A payload that is not base64, not an image, or too large is refused here, at
// the trust boundary: it must not reach the session file, where every later
// turn of the conversation would carry the broken bytes.
func wireImages(items []protocol.ImagePayload) ([]provider.Image, string, string) {
	if len(items) == 0 {
		return nil, "", ""
	}

	images := make([]provider.Image, 0, len(items))
	for _, item := range items {
		raw, err := base64.StdEncoding.DecodeString(item.DataB64)
		if err != nil {
			return nil, "bad_params", fmt.Sprintf("image %s is not base64: %v", item.Filename, err)
		}
		if len(raw) > maxPromptImageBytes {
			return nil, "bad_params", fmt.Sprintf("image %s is %d bytes, over the %d byte limit",
				item.Filename, len(raw), maxPromptImageBytes)
		}
		mime := anchor.ImageMIME(raw)
		if mime == "" {
			return nil, "bad_params", fmt.Sprintf("image %s is not a recognized image format", item.Filename)
		}
		// The sniffed type is the one shipped: a client that names a payload
		// wrongly would hand the endpoint bytes it does not decode.
		images = append(images, provider.Image{
			MIME:     mime,
			DataB64:  item.DataB64,
			Filename: item.Filename,
		})
	}

	return images, "", ""
}

func (s *Server) steer(cmd protocol.Command) (any, string, string) {
	var params protocol.PromptParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	images, code, message := wireImages(params.Images)
	if code != "" {
		return nil, code, message
	}
	s.agent.SteerImages(params.Message, images)
	return nil, "", ""
}

func (s *Server) setModel(cmd protocol.Command) (any, string, string) {
	var params protocol.SetModelParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	model, ok := s.catalog.Get(params.Model)
	if !ok {
		return nil, "unknown_model", fmt.Sprintf("model %q is not in the catalog", params.Model)
	}
	s.agent.SetModel(model)
	return map[string]any{"model": model.ID}, "", ""
}

func (s *Server) analyze() (any, string, string) {
	report, verdict, err := s.agent.Preview()
	if err != nil {
		return nil, "analyze_failed", err.Error()
	}
	return map[string]any{"report": json.RawMessage(report), "verdict": verdict}, "", ""
}

func (s *Server) commands() any {
	ids := make([]string, 0, len(s.catalog.List()))
	for _, model := range s.catalog.List() {
		ids = append(ids, model.ID)
	}
	return map[string]any{
		"commands": []string{
			protocol.CmdPrompt, protocol.CmdSteer, protocol.CmdAbort,
			protocol.CmdGetState, protocol.CmdGetMessages, protocol.CmdSetModel,
			protocol.CmdListModels, protocol.CmdAnalyzeRequest, protocol.CmdGetCommands,
			protocol.CmdBash, protocol.CmdRTK, protocol.CmdResearch, protocol.CmdDetectLang,
			protocol.CmdNewSession, protocol.CmdListSessions, protocol.CmdResumeSession,
		},
		"tools":  s.agent.Tools().Names(),
		"models": ids,
	}
}

func (s *Server) bash(ctx context.Context, cmd protocol.Command) (any, string, string) {
	var params protocol.BashParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	tool, ok := s.agent.Tools().Get("bash")
	if !ok {
		return nil, "no_bash", "the bash tool is not active"
	}

	args, err := json.Marshal(map[string]string{"command": params.Command})
	if err != nil {
		return nil, "encode_error", err.Error()
	}

	// The run streams its newest output line as tool_update keyed by the command
	// id, so a client shows a moving tail while a long command writes.
	emit := func(chunk string) {
		event, err := protocol.NewEvent(protocol.EventToolUpdate, protocol.ToolUpdateData{ID: cmd.ID, Text: chunk})
		if err != nil {
			return
		}
		s.write(event)
	}

	runCtx, cancel := context.WithTimeout(ctx, bashTimeout)
	defer cancel()
	result, err := tool.Execute(runCtx, args, emit)
	if err != nil {
		return nil, "bash_failed", err.Error()
	}
	return map[string]any{"output": result.Content, "is_error": result.IsError}, "", ""
}

// rtk answers the optimizer command. The report is text the server renders,
// so a client shows it without knowing the feature's configuration.
func (s *Server) rtk(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if s.rtkReport == nil {
		return nil, "unsupported", "the rtk optimizer is not active in this server"
	}

	var params protocol.RTKParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}

	report, err := s.rtkReport.RTK(ctx, params.Action)
	if err != nil {
		return nil, "rtk_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// runResearch answers the research command: one child run, one report. The run
// is synchronous: the caller waits for the report, and cancelling the command
// context kills the child.
func (s *Server) runResearch(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if s.research == nil {
		return nil, "unsupported", "the research mode is not active in this server"
	}

	var params protocol.ResearchParams
	if len(cmd.Params) > 0 {
		if err := json.Unmarshal(cmd.Params, &params); err != nil {
			return nil, "bad_params", err.Error()
		}
	}
	if strings.TrimSpace(params.Goal) == "" {
		return nil, "bad_params", "goal is required"
	}

	report, err := s.research.Research(ctx, params.Goal, params.Scope, params.Report)
	if err != nil {
		return nil, "research_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// runDetectLang answers the language detection command: the app scans the
// project, stores the language in its config and renders the report, so a
// client shows the evidence without knowing the scan.
func (s *Server) runDetectLang(ctx context.Context, cmd protocol.Command) (any, string, string) {
	if s.detectLang == nil {
		return nil, "unsupported", "language detection is not active in this server"
	}

	report, err := s.detectLang.DetectLang(ctx)
	if err != nil {
		return nil, "detect_lang_failed", err.Error()
	}

	return json.RawMessage(report), "", ""
}

// newSession starts a fresh session in place, so a running client gets a clean
// conversation without a restart. A running turn is refused: its messages would
// be split across two session files, which is not a history anyone can read.
func (s *Server) newSession() (any, string, string) {
	if s.sessions == nil {
		return nil, "unsupported", "new_session is not available in this server"
	}
	if s.agent.State().Running {
		return nil, "busy", "a turn is running: abort it before starting a new session"
	}

	path, err := s.sessions.NewSession()
	if err != nil {
		return nil, "new_session_failed", err.Error()
	}

	return map[string]any{"session_path": path}, "", ""
}

// listSessions describes the session files of this project. It backs the
// list_sessions command: the client shows the list and hands one path to
// resume_session.
func (s *Server) listSessions() (any, string, string) {
	if s.sessions == nil {
		return nil, "unsupported", "list_sessions is not available in this server"
	}
	summaries, err := s.sessions.ListSessions()
	if err != nil {
		return nil, "list_sessions_failed", err.Error()
	}

	return map[string]any{"sessions": summaries}, "", ""
}

// resumeSession switches the running agent to an existing session file of this
// project. A running turn is refused: its messages would be appended to the
// resumed history, which is not a conversation anyone can read back.
func (s *Server) resumeSession(cmd protocol.Command) (any, string, string) {
	if s.sessions == nil {
		return nil, "unsupported", "resume_session is not available in this server"
	}
	if s.agent.State().Running {
		return nil, "busy", "a turn is running: abort it before resuming a session"
	}
	var params protocol.ResumeSessionParams
	if err := json.Unmarshal(cmd.Params, &params); err != nil {
		return nil, "bad_params", err.Error()
	}
	if params.Path == "" {
		return nil, "bad_params", "path is required"
	}

	path, err := s.sessions.ResumeSession(params.Path)
	if err != nil {
		return nil, "resume_session_failed", err.Error()
	}

	return map[string]any{"session_path": path}, "", ""
}

func (s *Server) write(record any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.writer.Write(record)
}
