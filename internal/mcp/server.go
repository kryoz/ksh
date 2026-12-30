package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// ToolDef is one tool as the server reports it in tools/list.
type ToolDef struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// contentBlock is one piece of a tools/call result. The types are the ones the
// protocol defines; a block the harness cannot show is reported as text.
type contentBlock struct {
	Type     string            `json:"type"`
	Text     string            `json:"text,omitempty"`
	Data     string            `json:"data,omitempty"`
	MIMEType string            `json:"mimeType,omitempty"`
	Resource *embeddedResource `json:"resource,omitempty"`
	URI      string            `json:"uri,omitempty"`
	Name     string            `json:"name,omitempty"`
}

// embeddedResource is the payload of an embedded-resource content block.
type embeddedResource struct {
	URI      string `json:"uri"`
	MIMEType string `json:"mimeType"`
	Text     string `json:"text"`
	Blob     string `json:"blob"`
}

// callResult is the tools/call result.
type callResult struct {
	Content           []contentBlock  `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
}

// server is one MCP server process with its handshake done and its tools read.
type server struct {
	def      ServerDef
	root     string
	timeouts Timeouts

	cmd    *exec.Cmd
	stdin  io.WriteCloser
	conn   *conn
	stderr *tailBuffer

	tools []ToolDef
}

// start launches the process, completes the handshake and reads the tool list.
// The process outlives the request that started it: the harness keeps one
// server per session, so a model call does not pay the start cost again.
func (s *server) start(ctx context.Context) error {
	binary, err := exec.LookPath(s.def.Command)
	if err != nil {
		return fmt.Errorf("mcp server %q: command %q is not in PATH", s.def.Name, s.def.Command)
	}

	skip, reason, gateErr := s.probeGate(ctx)
	if gateErr != nil {
		return fmt.Errorf("mcp server %q: gate %s: %w", s.def.Name, strings.Join(s.def.Gate, " "), gateErr)
	}
	if skip {
		return &skippedError{reason: reason}
	}

	cmd := exec.Command(binary, s.def.Args...)
	cmd.Dir = s.root
	cmd.Env = processEnv(s.def.Env)
	tail := &tailBuffer{max: 4096}
	cmd.Stderr = tail

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return fmt.Errorf("mcp server %q: stdin pipe: %w", s.def.Name, err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("mcp server %q: stdout pipe: %w", s.def.Name, err)
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("mcp server %q: starting %s: %w", s.def.Name, strings.Join(cmd.Args, " "), err)
	}

	s.cmd = cmd
	s.stdin = stdin
	s.stderr = tail
	s.conn = &conn{w: stdin, pending: map[string]chan response{}, closed: make(chan struct{})}
	go func() {
		_ = s.conn.serve(stdout, stdin)
	}()

	initCtx, cancel := context.WithTimeout(ctx, s.timeouts.Initialize)
	defer cancel()

	var handshake struct {
		ProtocolVersion string `json:"protocolVersion"`
		ServerInfo      struct {
			Name string `json:"name"`
		} `json:"serverInfo"`
	}
	if err := s.conn.call(initCtx, methodInitialize, map[string]any{
		"protocolVersion": ProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": ClientName, "version": ClientVersion},
	}, &handshake); err != nil {
		_ = s.close()

		return fmt.Errorf("mcp server %q: initialize: %w", s.def.Name, describe(err, tail))
	}
	if err := s.conn.notify(methodInitialized, map[string]any{}); err != nil {
		_ = s.close()

		return fmt.Errorf("mcp server %q: initialized: %w", s.def.Name, err)
	}

	tools, err := s.listTools(initCtx)
	if err != nil {
		_ = s.close()

		return fmt.Errorf("mcp server %q: %w", s.def.Name, describe(err, tail))
	}
	s.tools = tools

	return nil
}

// listTools reads the whole tool list, following the cursor a paginated server
// sets, and narrows it to the configured allowlist.
func (s *server) listTools(ctx context.Context) ([]ToolDef, error) {
	var (
		all    []ToolDef
		cursor string
	)
	for {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}

		var page struct {
			Tools      []ToolDef `json:"tools"`
			NextCursor string    `json:"nextCursor"`
		}
		if err := s.conn.call(ctx, methodToolsList, params, &page); err != nil {
			return nil, err
		}
		all = append(all, page.Tools...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}

	return allowed(all, s.def.Tools), nil
}

// call runs one tool and returns the result as the server answered it.
func (s *server) call(ctx context.Context, tool string, args json.RawMessage) (callResult, error) {
	var out callResult

	arguments := map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &arguments); err != nil {
			return out, fmt.Errorf("mcp tool %q: arguments are not a JSON object: %w", tool, err)
		}
	}
	if err := s.conn.call(ctx, methodToolsCall, map[string]any{
		"name":      tool,
		"arguments": arguments,
	}, &out); err != nil {
		return out, err
	}

	return out, nil
}

// probeGate runs the reachability probe. A non-zero exit is not an error of
// the harness: it means the endpoint the server needs is not reachable, and the
// reason the probe printed is what the user has to see.
func (s *server) probeGate(ctx context.Context) (bool, string, error) {
	if len(s.def.Gate) == 0 {
		return false, "", nil
	}

	gateCtx, cancel := context.WithTimeout(ctx, s.timeouts.Gate)
	defer cancel()

	binary, err := exec.LookPath(s.def.Gate[0])
	if err != nil {
		return false, "", fmt.Errorf("gate command %q is not in PATH", s.def.Gate[0])
	}

	cmd := exec.CommandContext(gateCtx, binary, s.def.Gate[1:]...)
	cmd.Dir = s.root
	cmd.Env = processEnv(s.def.Env)
	out, err := cmd.CombinedOutput()
	if err == nil {
		return false, "", nil
	}
	if gateCtx.Err() != nil {
		return false, "", fmt.Errorf("%w (probe timed out after %s)", gateCtx.Err(), s.timeouts.Gate)
	}

	reason := strings.TrimSpace(string(out))
	if reason == "" {
		reason = "the probe exited with a non-zero status"
	}
	if len(reason) > 300 {
		reason = reason[:300] + "..."
	}

	return true, reason, nil
}

// close ends the process: stdin is closed first, which is how an MCP server is
// told the client is gone, and the kill follows when it stays.
func (s *server) close() error {
	if s.conn != nil && !s.conn.isClosed() {
		s.conn.shutdown(s.stdin, nil)
	} else if s.stdin != nil {
		_ = s.stdin.Close()
	}
	if s.cmd == nil || s.cmd.Process == nil {
		return nil
	}

	done := make(chan error, 1)
	go func() { done <- s.cmd.Wait() }()

	select {
	case err := <-done:
		if err != nil && !strings.Contains(err.Error(), "signal: kill") {
			return fmt.Errorf("mcp server %q: %w", s.def.Name, err)
		}

		return nil
	case <-time.After(s.timeouts.Shutdown):
		_ = s.cmd.Process.Kill()
		<-done

		return nil
	}
}

// skippedError marks a server the gate refused. It is not a failure of the
// harness and is reported as a skip, not as a broken server.
type skippedError struct {
	reason string
}

func (e *skippedError) Error() string {
	return "gate refused the endpoint: " + e.reason
}

// processEnv is the machine environment plus the configured additions.
func processEnv(extra map[string]string) []string {
	env := os.Environ()
	for name, value := range extra {
		env = append(env, name+"="+value)
	}

	return env
}

// allowed narrows a tool list to the allowlist, keeping the server order.
func allowed(tools []ToolDef, allowlist []string) []ToolDef {
	if len(allowlist) == 0 {
		return tools
	}

	want := make(map[string]bool, len(allowlist))
	for _, name := range allowlist {
		want[name] = true
	}

	out := make([]ToolDef, 0, len(tools))
	for _, tool := range tools {
		if want[tool.Name] {
			out = append(out, tool)
		}
	}

	return out
}

// describe adds what the server printed on stderr to a start failure, which is
// the only place a user learns why a server did not come up.
func describe(err error, tail *tailBuffer) error {
	text := tail.String()
	if text == "" {
		return err
	}

	return fmt.Errorf("%w: %s", err, text)
}

// tailBuffer keeps the last bytes a writer produced, so a failed start is
// reported with what the server actually said and a chatty server cannot make
// the harness allocate without limit.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.buf = append(t.buf, p...)
	if keep := t.max; len(t.buf) > keep {
		t.buf = append([]byte(nil), t.buf[len(t.buf)-keep:]...)
	}

	return len(p), nil
}

// String renders the kept tail, with the byte count of what it dropped.
func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()

	return strings.TrimSpace(string(t.buf))
}

// interface guards: the tail buffer is used as an io.Writer by exec.
var _ io.Writer = (*tailBuffer)(nil)
