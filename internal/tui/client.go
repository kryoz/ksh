// Package tui is the ksh terminal client: it spawns the backend as a child
// process and talks the JSONL protocol to it over the child's stdio.
package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/kryoz/ksh/internal/protocol"
)

// Channel buffers keep the read loop ahead of a slow consumer. Once a buffer
// is full the loop blocks, and it always unblocks on Close.
const (
	eventsBuffer    = 256
	responsesBuffer = 64
)

// ErrClosed is returned by Send once Close has been called.
var ErrClosed = errors.New("tui: client is closed")

// Client speaks the ksh protocol with one backend over a byte pair: in is the
// backend's stdout, out is its stdin. One read loop decodes every record, so
// events keep their arrival order; responses are correlated by ID by the
// caller and never block Send.
type Client struct {
	in     io.Reader
	out    io.Writer
	reader *protocol.Reader
	writer *protocol.Writer

	events    chan protocol.Event
	responses chan protocol.Response

	closed    chan struct{}
	closeOnce sync.Once
	writeMu   sync.Mutex
	loopDone  sync.WaitGroup
}

// NewClient returns a Client reading records from in and writing commands to
// out. The read loop starts immediately and ends on EOF, on a frame error, or
// on Close.
func NewClient(in io.Reader, out io.Writer) *Client {
	client := &Client{
		in:        in,
		out:       out,
		reader:    protocol.NewReader(in),
		writer:    protocol.NewWriter(out),
		events:    make(chan protocol.Event, eventsBuffer),
		responses: make(chan protocol.Response, responsesBuffer),
		closed:    make(chan struct{}),
	}
	client.loopDone.Add(1)
	go client.readLoop()
	return client
}

// Events returns the stream of event records in arrival order. The channel is
// closed when the read loop ends.
func (c *Client) Events() <-chan protocol.Event {
	return c.events
}

// Responses returns the stream of response records. Responses arrive out of
// order, so callers match them to commands by Response.ID. The channel is
// closed when the read loop ends.
func (c *Client) Responses() <-chan protocol.Response {
	return c.responses
}

// Send writes one command and returns without waiting for its response.
func (c *Client) Send(cmd protocol.Command) error {
	select {
	case <-c.closed:
		return ErrClosed
	default:
	}

	c.writeMu.Lock()
	defer c.writeMu.Unlock()

	if err := c.writer.Write(cmd); err != nil {
		return fmt.Errorf("sending %q command: %w", cmd.Type, err)
	}
	return nil
}

// Close stops the read loop and closes both channels. It closes in and out
// when they are io.Closers, which is how a blocked read is interrupted and how
// the backend sees EOF on its stdin. Close is idempotent.
func (c *Client) Close() error {
	var err error
	c.closeOnce.Do(func() {
		close(c.closed)
		if closer, ok := c.in.(io.Closer); ok {
			err = errors.Join(err, closer.Close())
		}
		if closer, ok := c.out.(io.Closer); ok {
			err = errors.Join(err, closer.Close())
		}
	})
	c.loopDone.Wait()
	return err
}

// readLoop decodes records until the stream ends, routing responses and
// events to their channels. It exits on EOF, on an unrepairable frame, on a
// closed pipe, and on Close.
func (c *Client) readLoop() {
	defer c.loopDone.Done()
	defer close(c.responses)
	defer close(c.events)

	for {
		record, err := c.reader.Read()
		if err != nil {
			if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) {
				c.deliver(frameErrorEvent(err), nil)
			}
			return
		}
		c.dispatch(record)
	}
}

// dispatch routes one record: a response goes to Responses, everything else is
// treated as an event. Undecodable records surface as log events instead of
// killing the stream.
func (c *Client) dispatch(record json.RawMessage) {
	var header struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(record, &header); err != nil {
		c.deliver(frameErrorEvent(err), nil)
		return
	}

	if header.Type == protocol.ResponseType {
		var response protocol.Response
		if err := json.Unmarshal(record, &response); err != nil {
			c.deliver(frameErrorEvent(err), nil)
			return
		}
		c.deliver(nil, &response)
		return
	}

	var event protocol.Event
	if err := json.Unmarshal(record, &event); err != nil {
		c.deliver(frameErrorEvent(err), nil)
		return
	}
	c.deliver(&event, nil)
}

// deliver hands a record to its channel, giving up when the client closes so
// the read loop can never park forever on an unread channel.
func (c *Client) deliver(event *protocol.Event, response *protocol.Response) {
	if response != nil {
		select {
		case c.responses <- *response:
		case <-c.closed:
		}
		return
	}
	if event == nil {
		return
	}
	select {
	case c.events <- *event:
	case <-c.closed:
	}
}

// frameErrorEvent turns a decode failure into a log event the UI can show.
func frameErrorEvent(err error) *protocol.Event {
	event, marshalErr := protocol.NewEvent(protocol.EventLog, protocol.LogData{
		Level:   "error",
		Message: fmt.Sprintf("bad record: %v", err),
	})
	if marshalErr != nil {
		return nil
	}
	return event
}
