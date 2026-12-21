package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"sync"
)

// Errors of the transport. They reach the model inside a tool refusal.
var (
	// ErrClosed means the server process is gone: no request can be served.
	ErrClosed = errors.New("mcp connection closed")
	// ErrNoHandler is the answer to a server request this client cannot serve:
	// the harness speaks the tools subset only.
	ErrNoHandler = errors.New("no handler for server request")
)

// maxMessageBytes bounds one framed message, so a chatty server cannot make
// the client allocate without limit.
const maxMessageBytes = 32 << 20

// method names of the tools subset.
const (
	methodInitialize  = "initialize"
	methodInitialized = "notifications/initialized"
	methodToolsList   = "tools/list"
	methodToolsCall   = "tools/call"
)

// rpcError is the JSON-RPC error object.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("mcp server error %d: %s", e.Code, e.Message)
}

// envelope is one JSON-RPC message in either direction. An MCP id is a number
// or a string, so it travels as raw bytes and is used as a map key verbatim.
type envelope struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func (e *envelope) isResponse() bool {
	return len(e.ID) > 0 && (len(e.Result) > 0 || e.Error != nil)
}

func (e *envelope) isRequest() bool {
	return len(e.ID) > 0 && e.Method != ""
}

// response carries a server reply to the caller that issued the request.
type response struct {
	result json.RawMessage
	err    error
}

// conn is a JSON-RPC connection over an io pipe with the MCP stdio framing:
// one message per line, no headers. One reader goroutine dispatches responses
// to waiting callers and server requests to the refusal answer; writes are
// serialized because the server reads a single stream.
type conn struct {
	w       io.Writer
	writeMu sync.Mutex

	idMu    sync.Mutex
	nextID  int
	pending map[string]chan response

	closed  chan struct{}
	close   sync.Once
	closeEr error
}

// serve reads messages until the stream ends, the connection closes, or the
// reader fails. It returns the read error; EOF is a normal end of stream.
func (c *conn) serve(r io.Reader, closer io.Closer) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil && len(line) == 0 {
			c.shutdown(closer, err)
			if errors.Is(err, io.EOF) {
				return nil
			}

			return err
		}
		if len(line) > maxMessageBytes {
			c.shutdown(closer, fmt.Errorf("message of %d bytes exceeds the %d byte limit", len(line), maxMessageBytes))

			return errors.New("mcp message too large")
		}

		var env envelope
		if err := json.Unmarshal(line, &env); err != nil {
			continue
		}
		switch {
		case env.isResponse():
			c.deliver(env)
		case env.isRequest():
			go c.answer(&env)
		default:
			// Notifications (log lines, list_changed) need no answer, and the
			// tool set of a session is fixed at start, so they are dropped.
		}
	}
}

// writeMessage sends one message, terminated by the newline that frames it.
func (c *conn) writeMessage(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encoding mcp message: %w", err)
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.isClosed() {
		return ErrClosed
	}
	if _, err := c.w.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("writing mcp message: %w", err)
	}

	return nil
}

// call sends a request and waits for the reply into out, which may be nil.
func (c *conn) call(ctx context.Context, method string, params any, out any) error {
	c.idMu.Lock()
	c.nextID++
	id := strconv.Itoa(c.nextID)
	c.idMu.Unlock()

	ch := make(chan response, 1)
	c.pending[id] = ch
	defer delete(c.pending, id)

	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encoding params for %s: %w", method, err)
	}
	if err := c.writeMessage(&envelope{
		JSONRPC: "2.0",
		ID:      json.RawMessage(id),
		Method:  method,
		Params:  raw,
	}); err != nil {
		return err
	}

	select {
	case res := <-ch:
		if res.err != nil {
			return res.err
		}
		if out != nil && len(res.result) > 0 {
			if err := json.Unmarshal(res.result, out); err != nil {
				return fmt.Errorf("decoding result of %s: %w", method, err)
			}
		}

		return nil
	case <-ctx.Done():
		return fmt.Errorf("%s: %w", method, ctx.Err())
	case <-c.closed:
		return ErrClosed
	}
}

// notify sends a notification to the server, which expects no reply.
func (c *conn) notify(method string, params any) error {
	raw, err := json.Marshal(params)
	if err != nil {
		return fmt.Errorf("encoding params for %s: %w", method, err)
	}

	return c.writeMessage(&envelope{JSONRPC: "2.0", Method: method, Params: raw})
}

// deliver routes a response to the caller waiting on its id.
func (c *conn) deliver(env envelope) {
	ch, ok := c.pending[string(env.ID)]
	if !ok {
		return
	}

	res := response{result: env.Result}
	if env.Error != nil {
		res.err = env.Error
	}
	ch <- res
}

// answer replies to a server-initiated request. Servers block on these, so an
// unhandled method is refused with the protocol code rather than left hanging:
// roots, sampling and elicitation are outside the subset the harness speaks.
func (c *conn) answer(env *envelope) {
	reply := &envelope{JSONRPC: "2.0", ID: env.ID, Error: &rpcError{Code: -32601, Message: ErrNoHandler.Error()}}
	if err := c.writeMessage(reply); err != nil && !errors.Is(err, ErrClosed) {
		return
	}
}

// shutdown fails every waiting caller and closes the stream once.
func (c *conn) shutdown(closer io.Closer, cause error) {
	c.close.Do(func() {
		c.closeEr = cause
		if closer != nil {
			_ = closer.Close()
		}
		close(c.closed)

		for _, ch := range c.pending {
			ch <- response{err: ErrClosed}
		}
	})
}

func (c *conn) isClosed() bool {
	select {
	case <-c.closed:
		return true
	default:
		return false
	}
}
