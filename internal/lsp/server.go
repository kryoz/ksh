package lsp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Server is one language server process bound to one workspace root, with the
// documents it has opened and the diagnostics it has published.
type Server struct {
	def      ServerDef
	root     string
	rootURI  string
	timeouts Timeouts
	// env is the environment of the project the server belongs to, as
	// KEY=value entries: a project that runs beside others keeps its env files
	// as data, so the process it starts gets them here and not from the process.
	env      []string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	conn     *conn
	language string

	mu        sync.Mutex
	open      map[string]int
	diags     map[string]*FileDiagnostics
	published map[string]time.Time
	lastUsed  time.Time
	closed    bool
}

// newServer prepares a server for one root, started with the environment of the
// project it belongs to. It does not start the process.
func newServer(def ServerDef, root, language string, timeouts Timeouts, env []string) *Server {
	return &Server{
		def:       def,
		root:      root,
		rootURI:   uriFromPath(root),
		timeouts:  timeouts,
		env:       env,
		language:  language,
		open:      map[string]int{},
		diags:     map[string]*FileDiagnostics{},
		published: map[string]time.Time{},
		lastUsed:  time.Now(),
	}
}

// Root returns the workspace root the server was started for.
func (s *Server) Root() string { return s.root }

// Name returns the configured server name.
func (s *Server) Name() string { return s.def.Name }

// start launches the process and completes the initialize handshake.
func (s *Server) start(ctx context.Context) error {
	if s.conn != nil {
		return nil
	}

	binary, err := exec.LookPath(s.def.Command)
	if err != nil {
		return fmt.Errorf("language server %q: command %q is not in PATH", s.def.Name, s.def.Command)
	}

	// The process outlives the request that started it: the caller's context
	// is a single tool call, and killing the server when the model moves on
	// would pay the initialize cost on every edit.
	cmd := exec.Command(binary, s.def.Args...)
	cmd.Dir = s.root
	if len(s.env) > 0 {
		cmd.Env = append(os.Environ(), s.env...)
	}
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("language server %q: stdin pipe: %w", s.def.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("language server %q: stdout pipe: %w", s.def.Name, err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("language server %q: starting %s: %w", s.def.Name, strings.Join(cmd.Args, " "), err)
	}

	s.cmd = cmd
	s.stdin = stdin
	s.conn = &conn{
		w:              stdin,
		pending:        map[int]chan response{},
		closed:         make(chan struct{}),
		onNotification: s.handleNotification,
		onRequest:      s.handleRequest,
	}
	go func() {
		_ = s.conn.serve(stdout, stdin)
	}()

	initCtx, cancel := context.WithTimeout(ctx, s.timeouts.Initialize)
	defer cancel()

	var result initializeResult
	if err := s.conn.call(initCtx, methodInitialize, clientCapabilities(s.rootURI, os.Getpid()), &result); err != nil {
		_ = s.stop()

		return fmt.Errorf("language server %q: initialize: %w", s.def.Name, s.describe(err, &stderr))
	}
	if err := s.conn.notify(methodInitialized, map[string]any{}); err != nil {
		_ = s.stop()

		return fmt.Errorf("language server %q: initialized: %w", s.def.Name, err)
	}

	return nil
}

// describe adds the server's own words to a failure: language servers explain
// themselves on stderr, and that text is the only diagnosis the user gets.
func (s *Server) describe(err error, stderr *bytes.Buffer) error {
	tail := strings.TrimSpace(stderr.String())
	if tail == "" {
		return err
	}
	if len(tail) > 400 {
		tail = tail[len(tail)-400:]
	}

	return fmt.Errorf("%w; server stderr: %s", err, tail)
}

// handleNotification records published diagnostics. The stamp is what the
// readiness loop watches: it advances only when the server republished.
func (s *Server) handleNotification(method string, params json.RawMessage) {
	if method != methodPublish {
		return
	}

	var payload publishDiagnosticsParams
	if err := json.Unmarshal(params, &payload); err != nil {
		return
	}

	path := filepath.Clean(pathFromURI(payload.URI))

	s.mu.Lock()
	defer s.mu.Unlock()

	items := payload.Diagnostics
	if items == nil {
		items = []Diagnostic{}
	}

	// The report is stamped with the version of the document the server has,
	// which is the client's own record: publishDiagnostics carries no version
	// of its own, so this is the best available stamp.
	version := 1
	for uri, known := range s.open {
		if filepath.Clean(pathFromURI(uri)) == path {
			version = known

			break
		}
	}

	s.diags[path] = &FileDiagnostics{
		Version:   version,
		CheckedAt: time.Now(),
		Items:     items,
	}
	s.published[path] = time.Now()
}

// handleRequest answers the server-initiated requests that must not hang the
// server. Everything is refused politely: the harness never accepts edits,
// configuration requests get nulls, progress creation is acknowledged.
func (s *Server) handleRequest(method string, params json.RawMessage) (any, error) {
	switch method {
	case methodConfiguration:
		var request struct {
			Items []json.RawMessage `json:"items"`
		}
		_ = json.Unmarshal(params, &request)

		return make([]any, len(request.Items)), nil
	case "client/registerCapability", "window/workDoneProgress/create", "window/showMessageRequest":
		return nil, nil
	case "workspace/applyEdit":
		return map[string]any{"applied": false}, nil
	default:
		return nil, ErrNoHandler
	}
}

// Open syncs one file to the server: didOpen the first time, didChange with
// the current disk text afterwards. The harness has no document mirror, the
// file is the source of truth.
func (s *Server) Open(ctx context.Context, path, text string) (int, error) {
	uri := uriFromPath(path)

	s.mu.Lock()
	version, seen := s.open[uri], false
	for key, value := range s.open {
		if filepath.Clean(pathFromURI(key)) == filepath.Clean(path) {
			uri, version, seen = key, value, true

			break
		}
	}
	s.mu.Unlock()

	if !seen {
		version = 1
	} else {
		version++
	}

	var err error
	if !seen {
		err = s.conn.notify(methodDidOpen, didOpenParams{TextDocument: textDocumentItem{
			URI:        uri,
			LanguageID: s.language,
			Version:    version,
			Text:       text,
		}})
	} else {
		err = s.conn.notify(methodDidChange, didChangeParams{
			TextDocument: versionedTextDocumentIdentifier{URI: uri, Version: version},
			ContentChanges: []struct {
				Text string `json:"text"`
			}{{Text: text}},
		})
	}
	if err != nil {
		return 0, fmt.Errorf("syncing %s to %s: %w", path, s.def.Name, err)
	}

	s.mu.Lock()
	s.open[uri] = version
	s.lastUsed = time.Now()
	s.mu.Unlock()

	return version, nil
}

// Ready waits until the server has settled on the diagnostics of one document
// and returns what it holds.
//
// Readiness is a settle window, not a protocol signal: publishDiagnostics
// carries no request id, so the loop watches the publish stamp. Any
// republish resets the quiet timer; the wait ends when the server has been
// silent for the window, when the deadline passes, or when the absolute bound
// is hit. A report is never older than the sync: the version of the cached
// report must have reached the version passed in.
func (s *Server) Ready(ctx context.Context, path string, version int, budget Settle) (*FileDiagnostics, bool) {
	s.mu.Lock()
	stamp, hadReport := s.published[filepath.Clean(path)]
	s.mu.Unlock()

	started := time.Now()
	quietSince := started
	ticker := time.NewTicker(budget.Poll)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			s.mu.Lock()
			cached := s.diags[filepath.Clean(path)]
			s.mu.Unlock()

			return cached, cached != nil && cached.Version >= version
		case <-ticker.C:
		}

		s.mu.Lock()
		report := s.diags[filepath.Clean(path)]
		nowStamp := s.published[filepath.Clean(path)]
		s.mu.Unlock()

		if nowStamp.After(stamp) || (!hadReport && !nowStamp.IsZero()) {
			stamp, hadReport = nowStamp, true
			quietSince = time.Now()
		}

		elapsed := time.Since(started)
		quiet := time.Since(quietSince)
		done := (report != nil && report.Version >= version && quiet >= budget.Window) ||
			elapsed >= budget.Deadline || elapsed >= budget.Absolute
		if done {
			return report, report != nil && report.Version >= version
		}

	}
}

// Cached returns the diagnostics the server published for a path, if any.
func (s *Server) Cached(path string) (*FileDiagnostics, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	report, ok := s.diags[filepath.Clean(path)]

	return report, ok
}

// Idle reports whether the server has been unused for longer than the bound.
func (s *Server) Idle(bound time.Duration) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return time.Since(s.lastUsed) > bound
}

// Close shuts the server down: shutdown request, exit notification, then a
// kill if the process ignores the protocol.
func (s *Server) Close() error {
	s.mu.Lock()
	already := s.closed
	s.closed = true
	s.mu.Unlock()
	if already {
		return nil
	}

	if s.conn != nil && !s.conn.isClosed() {
		ctx, cancel := context.WithTimeout(context.Background(), s.timeouts.Shutdown)
		err := s.conn.call(ctx, methodShutdown, nil, nil)
		cancel()
		if err == nil {
			_ = s.conn.notify(methodExit, nil)
		}
	}

	return s.stop()
}

// stop ends the process, gently then not.
func (s *Server) stop() error {
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}
	if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.conn != nil {
		s.conn.shutdown(nil, ErrClosed)
	}

	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()

	select {
	case <-done:
		return nil
	case <-time.After(s.timeouts.Shutdown):
		_ = s.cmd.Process.Kill()
		<-done

		return nil
	}
}
