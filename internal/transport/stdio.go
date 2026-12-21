// Package transport serves the ksh protocol over a byte stream. The stdio
// transport is shared by the TUI client and, with the HTTP one, by the web
// client: both drive the same Dispatcher over the same Hub.
package transport

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"sync"

	"github.com/kryoz/ksh/internal/protocol"
)

// longCommands are the commands that outlive a turn of the read loop, so they
// are the ones a client must be able to interrupt while they run.
var longCommands = map[string]bool{
	protocol.CmdBash:           true,
	protocol.CmdResearch:       true,
	protocol.CmdDetectLang:     true,
	protocol.CmdRTK:            true,
	protocol.CmdDoctor:         true,
	protocol.CmdAnalyzeRequest: true,
	protocol.CmdListFiles:      true,
	// The project commands walk the filesystem: a listing of a huge directory
	// must not park the client that asked for it.
	protocol.CmdListProjects: true,
	// The settings commands rebuild the prompt of the project, so they are as
	// long as the project commands they resemble.
	protocol.CmdSetLang:    true,
	protocol.CmdSetProject: true,
}

// Server answers protocol commands for one agent over JSONL in and out.
type Server struct {
	dispatcher *Dispatcher
	hub        *Hub
	reader     *protocol.Reader
	writer     *protocol.Writer

	mu sync.Mutex
}

// NewServer returns a server speaking JSONL over in/out. The hub is the shared
// event fan-out of the agent: a process with two transports gives them both the
// same hub, so each client sees the events in the same order.
func NewServer(deps Deps, hub *Hub, in io.Reader, out io.Writer) *Server {
	return &Server{
		dispatcher: NewDispatcher(deps),
		hub:        hub,
		reader:     protocol.NewReader(in),
		writer:     protocol.NewWriter(out),
	}
}

// Serve reads commands until the stream ends, answering each one and
// forwarding agent events as they arrive.
func (s *Server) Serve(ctx context.Context) error {
	sub := s.hub.Subscribe()
	defer sub.Close()
	go s.pump(ctx, sub)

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
		// A long command (bash, research) runs on its own goroutine so the loop
		// keeps reading: the client that sent it must still be able to send
		// abort. The short ones stay in order, which is what a stateful command
		// (new_session, then get_state) depends on.
		if longCommands[cmd.Type] {
			go s.handle(ctx, cmd)
			continue
		}
		s.handle(ctx, cmd)
	}
}

func (s *Server) pump(ctx context.Context, sub *Subscription) {
	events := sub.Events()
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Done():
			return
		case ev := <-events:
			s.write(ev)
		}
	}
}

func (s *Server) handle(ctx context.Context, cmd protocol.Command) {
	data, code, message := s.dispatcher.Dispatch(ctx, cmd, func(event protocol.Event) {
		s.write(event)
	})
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

func (s *Server) write(record any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = s.writer.Write(record)
}
