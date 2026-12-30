package tui

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
)

// recvTimeout bounds every wait on a channel, so a read loop that never exits
// fails the test instead of hanging it.
const recvTimeout = 2 * time.Second

// harness is a Client wired to two pipes with a fake server on the far side.
type harness struct {
	client *Client
	// toClient writes records the client must read, the backend's stdout.
	toClient *io.PipeWriter
	// commands carries the command lines the client wrote, drained
	// continuously because an io.Pipe write blocks until its reader reads.
	commands chan string
}

// newHarness returns a harness whose client is closed with the test.
func newHarness(t *testing.T) *harness {
	t.Helper()

	toClientReader, toClientWriter := io.Pipe()
	fromClientReader, fromClientWriter := io.Pipe()

	commands := make(chan string, 64)
	go func() {
		defer close(commands)
		scanner := bufio.NewScanner(fromClientReader)
		for scanner.Scan() {
			commands <- scanner.Text()
		}
	}()

	client := NewClient(toClientReader, fromClientWriter)
	t.Cleanup(func() {
		_ = client.Close()
		_ = toClientWriter.Close()
	})

	return &harness{
		client:   client,
		toClient: toClientWriter,
		commands: commands,
	}
}

// writeRecord sends one raw record to the client.
func (h *harness) writeRecord(t *testing.T, record string) {
	t.Helper()

	if _, err := h.toClient.Write([]byte(record + "\n")); err != nil {
		t.Fatalf("writing record to client: %v", err)
	}
}

// writeEvent sends one encoded event to the client.
func (h *harness) writeEvent(t *testing.T, typ string, data any) {
	t.Helper()

	event, err := protocol.NewEvent(typ, data)
	if err != nil {
		t.Fatalf("encoding event: %v", err)
	}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("marshaling event: %v", err)
	}
	h.writeRecord(t, string(raw))
}

// writeResponse sends one encoded response to the client.
func (h *harness) writeResponse(t *testing.T, response protocol.Response) {
	t.Helper()

	raw, err := json.Marshal(response)
	if err != nil {
		t.Fatalf("marshaling response: %v", err)
	}
	h.writeRecord(t, string(raw))
}

// nextEvent waits for the next event, failing the test on timeout or closure.
func (h *harness) nextEvent(t *testing.T) protocol.Event {
	t.Helper()

	select {
	case event, ok := <-h.client.Events():
		if !ok {
			t.Fatal("events channel is closed")
		}
		return event
	case <-time.After(recvTimeout):
		t.Fatal("timed out waiting for an event")
		return protocol.Event{}
	}
}

// nextResponse waits for the next response, failing the test on timeout.
func (h *harness) nextResponse(t *testing.T) protocol.Response {
	t.Helper()

	select {
	case response, ok := <-h.client.Responses():
		if !ok {
			t.Fatal("responses channel is closed")
		}
		return response
	case <-time.After(recvTimeout):
		t.Fatal("timed out waiting for a response")
		return protocol.Response{}
	}
}

// nextCommand waits for one command line the client wrote.
func (h *harness) nextCommand(t *testing.T) string {
	t.Helper()

	select {
	case line, ok := <-h.commands:
		if !ok {
			t.Fatal("command stream is closed")
		}
		return line
	case <-time.After(recvTimeout):
		t.Fatal("timed out waiting for a command")
		return ""
	}
}

// nextCommandDecoded waits for a command and decodes it.
func (h *harness) nextCommandDecoded(t *testing.T) protocol.Command {
	t.Helper()

	var command protocol.Command
	if err := json.Unmarshal([]byte(h.nextCommand(t)), &command); err != nil {
		t.Fatalf("decoding command: %v", err)
	}
	return command
}

// requireStreamsClosed asserts both channels are closed within the timeout,
// which is how the read loop reports that it ended: closing them is its last
// act, so it also proves the loop returned.
func (h *harness) requireStreamsClosed(t *testing.T) {
	t.Helper()

	requireClosed(t, h.client.Events(), "events")
	requireClosed(t, h.client.Responses(), "responses")
}

// requireClosed waits for a channel to be closed.
func requireClosed[T any](t *testing.T, ch <-chan T, name string) {
	t.Helper()

	select {
	case _, ok := <-ch:
		if ok {
			t.Fatalf("%s channel must be closed, got a record", name)
		}
	case <-time.After(recvTimeout):
		t.Fatalf("timed out waiting for the %s channel to close", name)
	}
}

// requireWithin runs fn and fails when it does not finish in the timeout, so a
// loop that never exits is a failure and not a hang.
func requireWithin(t *testing.T, name string, fn func()) {
	t.Helper()

	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()

	select {
	case <-done:
	case <-time.After(recvTimeout):
		t.Fatalf("%s did not finish within %s", name, recvTimeout)
	}
}

func TestSendWritesOneLFTerminatedRecord(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		id     string
		typ    string
		params any
	}{
		{name: "prompt with params", id: "prompt-1", typ: protocol.CmdPrompt, params: protocol.PromptParams{Message: "hello"}},
		{name: "abort without params", id: "abort-1", typ: protocol.CmdAbort},
		{name: "analyze with dry run", id: "analyze-1", typ: protocol.CmdAnalyzeRequest, params: protocol.AnalyzeParams{DryRun: true}},
		{name: "bash with command", id: "bash-1", typ: protocol.CmdBash, params: protocol.BashParams{Command: "ls"}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			toClientReader, toClientWriter := io.Pipe()
			fromClientReader, fromClientWriter := io.Pipe()

			client := NewClient(toClientReader, fromClientWriter)
			t.Cleanup(func() {
				_ = client.Close()
				_ = toClientWriter.Close()
			})

			command := protocol.Command{ID: test.id, Type: test.typ}
			if test.params != nil {
				raw, err := json.Marshal(test.params)
				if err != nil {
					t.Fatalf("encoding params: %v", err)
				}
				command.Params = raw
			}

			// The pipe write blocks until the fake server reads, so Send runs
			// concurrently with the read below.
			sent := make(chan error, 1)
			go func() { sent <- client.Send(command) }()

			line, err := bufio.NewReader(fromClientReader).ReadString('\n')
			if err != nil {
				t.Fatalf("reading a record from the client: %v", err)
			}
			if !strings.HasSuffix(line, "\n") {
				t.Fatalf("record %q is not LF terminated", line)
			}
			if strings.Contains(strings.TrimSuffix(line, "\n"), "\n") {
				t.Fatalf("record %q holds more than one line", line)
			}
			if err := <-sent; err != nil {
				t.Fatalf("send: %v", err)
			}

			var got protocol.Command
			if err := json.Unmarshal([]byte(strings.TrimSuffix(line, "\n")), &got); err != nil {
				t.Fatalf("decoding record %q: %v", line, err)
			}
			if got.ID != test.id || got.Type != test.typ {
				t.Fatalf("command = %+v, want id %q type %q", got, test.id, test.typ)
			}
			if test.params == nil {
				if len(got.Params) != 0 {
					t.Fatalf("params = %s, want none", got.Params)
				}
				return
			}
			if string(got.Params) != string(command.Params) {
				t.Fatalf("params = %s, want %s", got.Params, command.Params)
			}
		})
	}
}

func TestRecordsAreRoutedByKind(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		record   string
		wantKind string
		want     string
	}{
		{
			name:     "text delta is an event",
			record:   `{"type":"text_delta","data":{"text":"hi"}}`,
			wantKind: "event",
			want:     protocol.EventTextDelta,
		},
		{
			name:     "thinking delta is an event",
			record:   `{"type":"thinking_delta","data":{"thinking":"hm"}}`,
			wantKind: "event",
			want:     protocol.EventThinkingDelta,
		},
		{
			name:     "response goes to responses",
			record:   `{"id":"prompt-1","type":"response","command":"prompt","success":true,"data":{"accepted":true}}`,
			wantKind: "response",
			want:     "prompt-1",
		},
		{
			name:     "failed response keeps its error",
			record:   `{"id":"model-1","type":"response","command":"set_model","success":false,"error":{"code":"unknown_model","message":"nope"}}`,
			wantKind: "response",
			want:     "model-1",
		},
		{
			name:     "unknown record type falls back to event",
			record:   `{"type":"extension_log","data":{"text":"x"}}`,
			wantKind: "event",
			want:     "extension_log",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			h := newHarness(t)
			h.writeRecord(t, test.record)

			switch test.wantKind {
			case "event":
				if event := h.nextEvent(t); event.Type != test.want {
					t.Fatalf("event type = %q, want %q", event.Type, test.want)
				}
			default:
				if response := h.nextResponse(t); response.ID != test.want {
					t.Fatalf("response id = %q, want %q", response.ID, test.want)
				}
			}
		})
	}
}

func TestEventsArriveInOrderWithPayloads(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	h.writeEvent(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "hel"})
	h.writeEvent(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "lo"})
	h.writeEvent(t, protocol.EventToolStart, protocol.ToolStartData{ID: "t1", Name: "read"})
	h.writeEvent(t, protocol.EventQueueUpdate, protocol.QueueUpdateData{Steer: 2, FollowUp: 1})
	h.writeEvent(t, protocol.EventAgentSettled, nil)

	tests := []struct {
		name     string
		wantType string
		check    func(t *testing.T, data json.RawMessage)
	}{
		{
			name:     "first delta",
			wantType: protocol.EventTextDelta,
			check: func(t *testing.T, data json.RawMessage) {
				var payload protocol.TextDeltaData
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatalf("decoding text delta: %v", err)
				}
				if payload.Text != "hel" {
					t.Fatalf("text = %q, want %q", payload.Text, "hel")
				}
			},
		},
		{
			name:     "second delta",
			wantType: protocol.EventTextDelta,
			check: func(t *testing.T, data json.RawMessage) {
				var payload protocol.TextDeltaData
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatalf("decoding text delta: %v", err)
				}
				if payload.Text != "lo" {
					t.Fatalf("text = %q, want %q", payload.Text, "lo")
				}
			},
		},
		{
			name:     "tool start",
			wantType: protocol.EventToolStart,
			check: func(t *testing.T, data json.RawMessage) {
				var payload protocol.ToolStartData
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatalf("decoding tool start: %v", err)
				}
				if payload.ID != "t1" || payload.Name != "read" {
					t.Fatalf("payload = %+v, want id t1 name read", payload)
				}
			},
		},
		{
			name:     "queue update",
			wantType: protocol.EventQueueUpdate,
			check: func(t *testing.T, data json.RawMessage) {
				var payload protocol.QueueUpdateData
				if err := json.Unmarshal(data, &payload); err != nil {
					t.Fatalf("decoding queue update: %v", err)
				}
				if payload.Steer != 2 || payload.FollowUp != 1 {
					t.Fatalf("payload = %+v, want steer 2 follow_up 1", payload)
				}
			},
		},
		{
			name:     "agent settled",
			wantType: protocol.EventAgentSettled,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			event := h.nextEvent(t)
			if event.Type != test.wantType {
				t.Fatalf("event type = %q, want %q", event.Type, test.wantType)
			}
			if test.check != nil {
				test.check(t, event.Data)
			}
		})
	}
}

func TestResponsesCorrelateByIDOutOfOrder(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	// The backend answers the slow command first: only the id matches a
	// response to its command, so the client must hand them over untouched.
	h.writeResponse(t, protocol.Response{
		ID: "slow-2", Type: protocol.ResponseType, Command: protocol.CmdBash, Success: true,
		Data: json.RawMessage(`{"output":"done"}`),
	})
	h.writeResponse(t, protocol.Response{
		ID: "fast-1", Type: protocol.ResponseType, Command: protocol.CmdSetModel, Success: true,
	})
	h.writeResponse(t, protocol.Response{
		ID: "failed-3", Type: protocol.ResponseType, Command: protocol.CmdPrompt, Success: false,
		Error: &protocol.Error{Code: "prompt_failed", Message: "boom"},
	})

	tests := []struct {
		name        string
		wantID      string
		wantCommand string
		wantSuccess bool
		wantCode    string
	}{
		{name: "bash answered first", wantID: "slow-2", wantCommand: protocol.CmdBash, wantSuccess: true},
		{name: "set model second", wantID: "fast-1", wantCommand: protocol.CmdSetModel, wantSuccess: true},
		{name: "failed prompt last", wantID: "failed-3", wantCommand: protocol.CmdPrompt, wantCode: "prompt_failed"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			response := h.nextResponse(t)
			if response.ID != test.wantID {
				t.Fatalf("response id = %q, want %q", response.ID, test.wantID)
			}
			if response.Command != test.wantCommand {
				t.Fatalf("command = %q, want %q", response.Command, test.wantCommand)
			}
			if response.Success != test.wantSuccess {
				t.Fatalf("success = %v, want %v", response.Success, test.wantSuccess)
			}
			if test.wantCode == "" {
				return
			}
			if response.Error == nil || response.Error.Code != test.wantCode {
				t.Fatalf("error = %+v, want code %q", response.Error, test.wantCode)
			}
		})
	}
}

func TestSendDoesNotBlockOnUnreadResponses(t *testing.T) {
	t.Parallel()

	h := newHarness(t)

	// Overflow both channel buffers so the read loop parks on delivery, then
	// check that a command still goes out.
	var records strings.Builder
	for i := range eventsBuffer + responsesBuffer + 8 {
		record, err := json.Marshal(protocol.Response{
			ID:      "flood-" + strconv.Itoa(i),
			Type:    protocol.ResponseType,
			Command: protocol.CmdPrompt,
			Success: true,
		})
		if err != nil {
			t.Fatalf("encoding flood record: %v", err)
		}
		records.WriteString(string(record))
		records.WriteString("\n")
	}

	var writes sync.WaitGroup
	writes.Add(1)
	go func() {
		defer writes.Done()
		_, _ = h.toClient.Write([]byte(records.String()))
	}()

	requireWithin(t, "send against a full response channel", func() {
		if err := h.client.Send(protocol.Command{ID: "abort-1", Type: protocol.CmdAbort}); err != nil {
			t.Fatalf("send: %v", err)
		}
	})

	command := h.nextCommandDecoded(t)
	if command.ID != "abort-1" || command.Type != protocol.CmdAbort {
		t.Fatalf("command = %+v, want the abort command", command)
	}

	_ = h.client.Close()
	writes.Wait()
}

func TestReadLoopsExitOnEOF(t *testing.T) {
	t.Parallel()

	toClientReader, toClientWriter := io.Pipe()
	_, fromClientWriter := io.Pipe()

	client := NewClient(toClientReader, fromClientWriter)
	if err := toClientWriter.Close(); err != nil {
		t.Fatalf("closing the record stream: %v", err)
	}

	requireWithin(t, "read loops after EOF", func() {
		requireClosed(t, client.Events(), "events")
		requireClosed(t, client.Responses(), "responses")
	})
	if err := client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
}

func TestCloseStopsReadLoops(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.writeEvent(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "x"})
	h.nextEvent(t)

	requireWithin(t, "Close", func() {
		if err := h.client.Close(); err != nil {
			t.Fatalf("close: %v", err)
		}
	})
	h.requireStreamsClosed(t)
}

func TestSendAfterCloseReportsClosed(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	if err := h.client.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}

	if err := h.client.Send(protocol.Command{ID: "late-1", Type: protocol.CmdAbort}); !errors.Is(err, ErrClosed) {
		t.Fatalf("send after close = %v, want ErrClosed", err)
	}
}

func TestUndecodableRecordBecomesLogEvent(t *testing.T) {
	t.Parallel()

	h := newHarness(t)
	h.writeRecord(t, "this is not a json object")

	event := h.nextEvent(t)
	if event.Type != protocol.EventLog {
		t.Fatalf("event type = %q, want %q", event.Type, protocol.EventLog)
	}
	var data protocol.LogData
	if err := json.Unmarshal(event.Data, &data); err != nil {
		t.Fatalf("decoding log event: %v", err)
	}
	if data.Level != "error" || !strings.Contains(data.Message, "bad record") {
		t.Fatalf("log = %+v, want an error about a bad record", data)
	}

	// An unrepairable frame ends the loop, which closes both streams.
	h.requireStreamsClosed(t)
}
