// Package httpsrv serves the ksh protocol over HTTP: a Server-Sent Events
// stream carries agent events to a client, one POST endpoint takes commands
// back. It is the web transport of the same dispatcher the stdio one drives.
package httpsrv

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
)

// heartbeat is how often an idle stream gets a comment, so a proxy between the
// browser and the server does not close a connection it thinks is dead.
const heartbeat = 15 * time.Second

// maxCommandBytes bounds one command body: the protocol record limit is 32 MB,
// and a prompt with images is the only thing that gets near it.
const maxCommandBytes = 32 << 20

// tokenHeader carries the access token. EventSource cannot set headers, so the
// events endpoint also takes the token as a query parameter.
const tokenHeader = "X-Ksh-Token"

// loopbackHosts are the names a local server is addressed by. A rebinding
// attack reaches the server under a domain name, which is not in this set, so
// the request is refused before it is read.
var loopbackHosts = map[string]bool{
	"localhost": true, "127.0.0.1": true, "::1": true, "[::1]": true, "0.0.0.0": true,
}

// TaskAttachmentReader serves stored ticket files for download.
type TaskAttachmentReader interface {
	Attachment(ctx context.Context, id string) (protocol.TaskAttachmentData, error)
}

// Options configures one HTTP server.
type Options struct {
	// Token authenticates every request. An empty token refuses to start.
	Token string
	// AllowBash lets the bash command through. It is off by default: a page in
	// a browser is not a terminal the user is sitting at.
	AllowBash bool
	// ExtraHosts are host names the server answers on top of the loopback ones,
	// which is how an explicit --addr bind is allowed through.
	ExtraHosts []string
	// AnyHost answers a request under any host name, which is what a wildcard
	// bind needs: the name a client types is not known to the server.
	AnyHost bool
	// TaskHub carries manager events for all projects to the ?view=tasks board.
	TaskHub *transport.Hub
	// Attachments serves the files attached to tickets.
	Attachments TaskAttachmentReader
}

// Server serves commands and events for the projects one process runs.
type Server struct {
	router *transport.Router
	sinks  *transport.Hub
	// sinkSource is the queue of command-produced events: the moving tail of a
	// bash run, keyed by the command id and carried to every open stream.
	sinkSource chan protocol.Event
	opts       Options
}

// sinkBuffer bounds the queue of command-produced events. A tail nobody reads
// is dropped: the command answer is the record that matters.
const sinkBuffer = 64

// New returns an HTTP server over the project router: a command is answered by
// the project its `project` field names, and an event stream carries the events
// of the project its `project` query names. The sinks hub carries the events a
// single command produces (the moving tail of a bash run) to every open event
// stream of every client, keyed by the command id, and ends with ctx.
func New(ctx context.Context, router *transport.Router, opts Options) *Server {
	sinkSource := make(chan protocol.Event, sinkBuffer)

	return &Server{
		router:     router,
		sinks:      transport.NewHub(ctx, sinkSource),
		sinkSource: sinkSource,
		opts:       opts,
	}
}

// Handler returns the routes of the server, so a test drives them on a
// httptest.Server without a listener.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", s.handleIndex)
	mux.HandleFunc("GET /events", s.handleEvents)
	mux.HandleFunc("POST /command", s.handleCommand)
	mux.HandleFunc("GET /task-attachment", s.handleTaskAttachment)
	return mux
}

// Serve binds the listener and answers requests until ctx ends.
func (s *Server) Serve(ctx context.Context, listener net.Listener) error {
	if s.opts.Token == "" {
		return errors.New("httpsrv: an access token is required")
	}

	httpServer := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = httpServer.Close()
	}()

	err := httpServer.Serve(listener)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}

	return err
}

// guard answers the request when the token and the origin are not both right.
func (s *Server) guard(w http.ResponseWriter, r *http.Request) bool {
	if !s.allowedHost(r) {
		http.Error(w, "host not allowed", http.StatusMisdirectedRequest)
		return false
	}
	if !s.sameOrigin(r) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return false
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return false
	}

	return true
}

// authorized compares the presented token with the configured one in constant
// time: a local server is a timing oracle like any other.
func (s *Server) authorized(r *http.Request) bool {
	presented := r.Header.Get(tokenHeader)
	if presented == "" {
		presented = r.URL.Query().Get("token")
	}

	return subtle.ConstantTimeCompare([]byte(presented), []byte(s.opts.Token)) == 1
}

// sameOrigin refuses a cross-origin page: the browser sends Origin on a
// cross-origin request, and a local server has no business answering one.
func (s *Server) sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}

	return strings.EqualFold(strings.TrimSuffix(origin, "/"), "http://"+r.Host)
}

// allowedHost refuses a request addressed to a name the server was not bound
// to, which is what a DNS rebinding attack presents.
func (s *Server) allowedHost(r *http.Request) bool {
	host := r.Host
	if bare, _, err := net.SplitHostPort(host); err == nil {
		host = bare
	}
	host = strings.ToLower(strings.Trim(host, "[]"))
	if s.opts.AnyHost || loopbackHosts[host] {
		return true
	}

	for _, allowed := range s.opts.ExtraHosts {
		if strings.EqualFold(strings.Trim(allowed, "[]"), host) {
			return true
		}
	}

	return false
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	if !s.guard(w, r) {
		return
	}

	// The page is embedded in the binary, so a rebuilt server ships a new one:
	// no-cache keeps a reload from reading the stale copy out of the browser.
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(indexPage)
}

// handleTaskAttachment serves one stored ticket file as a download. The bytes
// are never rendered inline on the page origin, whatever their MIME type is.
func (s *Server) handleTaskAttachment(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r) {
		return
	}
	if s.opts.Attachments == nil {
		http.Error(w, "task attachments are not available", http.StatusBadRequest)
		return
	}
	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "attachment id is required", http.StatusBadRequest)
		return
	}
	file, err := s.opts.Attachments.Attachment(r.Context(), id)
	if err != nil {
		http.Error(w, "attachment not found", http.StatusNotFound)
		return
	}
	contentType := strings.TrimSpace(file.MIME)
	if contentType == "" || strings.ContainsAny(contentType, "\r\n") {
		contentType = "application/octet-stream"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", attachmentDisposition(file.Name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(file.Data)))
	_, _ = w.Write(file.Data)
}

func attachmentDisposition(name string) string {
	if name == "" {
		return mime.FormatMediaType("attachment", map[string]string{"filename": "attachment"})
	}
	ascii := strings.Map(func(r rune) rune {
		if r < 0x20 || r > 0x7e || r == '"' || r == '\\' {
			return '_'
		}
		return r
	}, name)
	var encoded strings.Builder
	encoded.WriteString("UTF-8''")
	for i := 0; i < len(name); i++ {
		c := name[i]
		if isAttachmentAttrChar(c) {
			encoded.WriteByte(c)
		} else {
			fmt.Fprintf(&encoded, "%%%02X", c)
		}
	}
	return mime.FormatMediaType("attachment", map[string]string{
		"filename":  ascii,
		"filename*": encoded.String(),
	})
}

func isAttachmentAttrChar(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		strings.IndexByte("!#$&+-.^_`|~", c) >= 0
}

// handleCommand answers one protocol command and writes its response record.
// Commands run one per request, so a long one (bash, research) never blocks
// the client that sent it from sending abort.
func (s *Server) handleCommand(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r) {
		return
	}

	body := http.MaxBytesReader(w, r.Body, maxCommandBytes)
	var cmd protocol.Command
	if err := json.NewDecoder(body).Decode(&cmd); err != nil {
		writeRecord(w, protocol.NewErrorResponse(protocol.Command{Type: "command"}, "command_error", err.Error()))
		return
	}

	if cmd.Type == protocol.CmdBash && !s.opts.AllowBash {
		writeRecord(w, protocol.NewErrorResponse(cmd, "bash_disabled",
			"the bash command is off for web clients: start ksh serve with --allow-bash to enable it"))
		return
	}

	// A prompt starts a run that answers on the event stream, not in this
	// response: its context must outlive the request, or the run is cancelled
	// the moment the POST is answered and the client sees a prompt that never
	// replies. The commands that answer synchronously keep the request context,
	// so a client that hangs up stops the work.
	ctx := r.Context()
	if cmd.Type == protocol.CmdPrompt {
		ctx = context.WithoutCancel(ctx)
	}

	// The tail of a running command goes to every open stream, keyed by the
	// command id, so a page shows a moving output while the command writes. It
	// carries the project the command was addressed to, the way every event of
	// that project does.
	sink := s.sinkWriter()
	data, code, message := s.router.Dispatch(ctx, cmd, sink)
	if code != "" {
		writeRecord(w, protocol.NewErrorResponse(cmd, code, message))
		return
	}

	response, err := protocol.NewResponse(cmd, data)
	if err != nil {
		writeRecord(w, protocol.NewErrorResponse(cmd, "encode_error", err.Error()))
		return
	}
	writeRecord(w, response)
}

// handleEvents streams the agent events of one project as Server-Sent Events
// until the client disconnects. The project is the `project` query of the
// request, which is what lets two windows read two projects from one server; a
// stream that falls behind loses its oldest events and is told so: a silent gap
// reads as a stream that ended.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.guard(w, r) {
		return
	}

	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming is not supported", http.StatusInternalServerError)

		return
	}
	if r.URL.Query().Get("view") == "tasks" {
		s.handleTaskEvents(w, r, flusher)
		return
	}

	// The stream speaks for one project, and the root the router answers on is
	// the name of it: the spelling a client sent is not a name the server keeps.
	project := s.router.Resolve(r.URL.Query().Get("project"))
	agent, err := s.router.Subscribe(project)
	if err != nil {
		http.Error(w, "the project is not open", http.StatusBadRequest)

		return
	}
	defer agent.Close()
	sinks := s.sinks.Subscribe()
	defer sinks.Close()
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	// retry: is how long a browser waits before it reconnects on its own.
	_, _ = io.WriteString(w, "retry: 3000\n\n")
	flusher.Flush()

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	dropped := int64(0)

	for {
		select {
		case <-r.Context().Done():
			return
		case <-agent.Done():
			return
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case event := <-agent.Events():
			// The stream speaks for one project, so every event it carries is
			// stamped with it: a client that reads several streams sorts them.
			event.Project = project
			writeEvent(w, event)
			flusher.Flush()
		case event := <-sinks.Events():
			// The tail of a running command is broadcast to every open stream of
			// the process: a window reads the project it works on, not the run a
			// neighbour's window is watching.
			if event.Project != project {
				continue
			}

			writeEvent(w, event)
			flusher.Flush()
		}

		// Both queues are bounded, so a gap in either is the client's news.
		if lost := agent.Dropped() + sinks.Dropped(); lost > dropped {
			dropped = lost
			say(w, flusher, fmt.Sprintf("the stream dropped %d events: reload to resync", lost))
		}
	}
}

// handleTaskEvents streams task_update and task_delete events of every project to the board.
// Guards, framing, heartbeat and retry are the same as the project stream.
func (s *Server) handleTaskEvents(w http.ResponseWriter, r *http.Request, flusher http.Flusher) {
	if s.opts.TaskHub == nil {
		http.Error(w, "the tasks board is not available", http.StatusBadRequest)
		return
	}
	tasks := s.opts.TaskHub.Subscribe()
	defer tasks.Close()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	_, _ = io.WriteString(w, "retry: 3000\n\n")
	flusher.Flush()

	ticker := time.NewTicker(heartbeat)
	defer ticker.Stop()
	dropped := int64(0)
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tasks.Done():
			return
		case <-ticker.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			flusher.Flush()
		case event := <-tasks.Events():
			writeEvent(w, event)
			flusher.Flush()
		}
		if lost := tasks.Dropped(); lost > dropped {
			dropped = lost
			say(w, flusher, fmt.Sprintf("the tasks stream dropped %d events: reload to resync", lost))
		}
	}
}

// sinkWriter returns a sink that publishes command events to the event streams.
// A full queue drops them: the command answer itself is the record that matters.
func (s *Server) sinkWriter() transport.EventSink {
	return func(event protocol.Event) {
		select {
		case s.sinkSource <- event:
		default:
		}
	}
}

// say writes one log event on a stream, for a gap the client must see.
func say(w http.ResponseWriter, flusher http.Flusher, message string) {
	event, err := protocol.NewEvent(protocol.EventLog, protocol.LogData{Level: "warn", Message: message})
	if err != nil {
		return
	}
	writeEvent(w, *event)
	flusher.Flush()
}

// writeEvent writes one SSE record: the data is the record as it travels on
// stdio, and the type rides inside it. The record carries no SSE event name on
// purpose: a named record reaches only a listener registered under that name,
// so every client would have to keep a copy of the protocol event list, and a
// new event type would stay invisible until someone updated the copy.
func writeEvent(w io.Writer, event protocol.Event) {
	data, err := json.Marshal(event)
	if err != nil {
		return
	}
	_, _ = io.WriteString(w, "data: ")
	_, _ = w.Write(data)
	_, _ = io.WriteString(w, "\n\n")
}

func writeRecord(w http.ResponseWriter, record any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(record)
}
