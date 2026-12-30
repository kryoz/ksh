// Package lsp speaks the Language Server Protocol over stdio and keeps the
// diagnostics a server publishes. The harness uses it to check a file right
// after the model edits it.
package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
)

// Errors of the transport. They reach the model as part of a tool refusal.
var (
	// ErrClosed means the server process is gone: no request can be served.
	ErrClosed = errors.New("lsp connection closed")
	// ErrNoHandler means the server sent a request this client cannot answer.
	ErrNoHandler = errors.New("no handler for server request")
)

// maxMessageBytes bounds one framed message, so a broken server cannot make
// the client allocate without limit.
const maxMessageBytes = 64 << 20

// rpcError is the JSON-RPC error object. Code is a protocol number; 404 means
// "method not found" in LSP.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string {
	return fmt.Sprintf("lsp server error %d: %s", e.Code, e.Message)
}

// envelope is one JSON-RPC message in either direction. A message is a
// response when it carries id plus result or error, and a request when it
// carries a method plus id.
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

// conn is a JSON-RPC connection over an io pipe with LSP message framing.
// One reader goroutine dispatches responses to waiting callers and server
// requests to a handler; writes are serialized because the server reads a
// single stream.
type conn struct {
	w       io.Writer
	writeMu sync.Mutex

	idMu    sync.Mutex
	nextID  int
	pending map[int]chan response

	// onNotification receives server notifications, onRequest server requests.
	onNotification func(method string, params json.RawMessage)
	onRequest      func(method string, params json.RawMessage) (any, error)

	closed  chan struct{}
	close   sync.Once
	closeEr error
}

// serve reads messages until the stream ends, the connection closes, or the
// reader fails. It returns the read error; EOF is a normal end of stream.
func (c *conn) serve(r io.Reader, closer io.Closer) error {
	br := bufio.NewReader(r)
	for {
		msg, err := readMessage(br)
		if err != nil {
			c.shutdown(closer, err)
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}

		var env envelope
		if err := json.Unmarshal(msg, &env); err != nil {
			continue
		}
		switch {
		case env.isResponse():
			c.deliver(env)
		case env.isRequest():
			go c.answer(&env)
		default:
			c.handleNotification(&env)
		}
	}
}

// readMessage reads one framed message: headers to the blank line, then the
// body of Content-Length bytes.
func readMessage(br *bufio.Reader) ([]byte, error) {
	length := -1
	for {
		line, err := br.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			break
		}
		name, value, found := strings.Cut(trimmed, ":")
		if !found {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(name), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return nil, fmt.Errorf("bad Content-Length %q", value)
			}
			if n > maxMessageBytes {
				return nil, fmt.Errorf("message of %d bytes exceeds the %d byte limit", n, maxMessageBytes)
			}
			length = n
		}
	}
	if length < 0 {
		return nil, errors.New("message has no Content-Length header")
	}

	body := make([]byte, length)
	if _, err := io.ReadFull(br, body); err != nil {
		return nil, err
	}

	return body, nil
}

// writeMessage frames one message for the server.
func (c *conn) writeMessage(msg any) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return fmt.Errorf("encoding lsp message: %w", err)
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if c.isClosed() {
		return ErrClosed
	}
	header := "Content-Length: " + strconv.Itoa(len(data)) + "\r\n\r\n"
	if _, err := io.WriteString(c.w, header); err != nil {
		return fmt.Errorf("writing lsp header: %w", err)
	}
	if _, err := c.w.Write(data); err != nil {
		return fmt.Errorf("writing lsp body: %w", err)
	}

	return nil
}

// call sends a request and waits for the reply into out, which may be nil.
func (c *conn) call(ctx context.Context, method string, params any, out any) error {
	c.idMu.Lock()
	c.nextID++
	id := c.nextID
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
		ID:      json.RawMessage(strconv.Itoa(id)),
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
	id, err := strconv.Atoi(string(env.ID))
	if err != nil {
		return
	}
	ch, ok := c.pending[id]
	if !ok {
		return
	}

	res := response{result: env.Result}
	if env.Error != nil {
		res.err = env.Error
	}
	ch <- res
}

// handleNotification hands a server notification to the handler.
func (c *conn) handleNotification(env *envelope) {
	if c.onNotification == nil {
		return
	}
	c.onNotification(env.Method, env.Params)
}

// answer replies to a server-initiated request. Servers block on these, so an
// unhandled method is refused with the protocol code rather than left hanging.
func (c *conn) answer(env *envelope) {
	var (
		result any
		err    error
	)
	if c.onRequest != nil {
		result, err = c.onRequest(env.Method, env.Params)
	} else {
		err = ErrNoHandler
	}

	reply := &envelope{JSONRPC: "2.0", ID: env.ID}
	switch {
	case err != nil:
		reply.Error = &rpcError{Code: -32601, Message: err.Error()}
	default:
		encoded, merr := json.Marshal(result)
		if merr != nil {
			reply.Error = &rpcError{Code: -32603, Message: merr.Error()}
		} else {
			reply.Result = encoded
		}
	}

	if werr := c.writeMessage(reply); werr != nil && !errors.Is(werr, ErrClosed) {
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
