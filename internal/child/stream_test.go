package child

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestStreamEvents(t *testing.T) {
	t.Parallel()

	text := func(chunk string) protocol.Event {
		return event(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: chunk})
	}

	tests := []struct {
		name   string
		events []protocol.Event
		want   []string
	}{
		{
			name: "text deltas leave one line at the end of a message",
			events: []protocol.Event{
				text("hello\n"),
				text("world"),
				event(t, protocol.EventMessageEnd, nil),
			},
			want: []string{"| hello world"},
		},
		{
			name: "a tool call reports the call and its result",
			events: []protocol.Event{
				event(t, protocol.EventToolStart, protocol.ToolStartData{
					ID: "1", Name: "read", Args: json.RawMessage(`{"path":"a.go"}`),
				}),
				event(t, protocol.EventToolEnd, protocol.ToolEndData{
					ID: "1", Name: "read", Content: "0:abcde|package main",
				}),
			},
			want: []string{`> read {"path":"a.go"}`, "< read ok 20b"},
		},
		{
			name: "a failed tool says so",
			events: []protocol.Event{
				event(t, protocol.EventToolEnd, protocol.ToolEndData{
					ID: "1", Name: "grep", Content: "no matches", IsError: true,
				}),
			},
			want: []string{"< grep error 10b"},
		},
		{
			name: "a call flushes the text that came before it",
			events: []protocol.Event{
				text("reading"),
				event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "read"}),
			},
			want: []string{"| reading", "> read "},
		},
		{
			name:   "an event with no activity shape is dropped",
			events: []protocol.Event{event(t, protocol.EventLog, protocol.LogData{Level: "info", Message: "hi"})},
			want:   nil,
		},
		{
			name:   "a malformed payload is dropped",
			events: []protocol.Event{{Type: protocol.EventToolStart, Data: json.RawMessage("not json")}},
			want:   nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var got []string
			s := newStream(func(chunk string) { got = append(got, strings.TrimRight(chunk, "\n")) })
			for _, ev := range test.events {
				s.event(ev)
			}
			if strings.Join(got, "\n") != strings.Join(test.want, "\n") {
				t.Fatalf("stream = %q, want %q", got, test.want)
			}
		})
	}
}

func TestStreamHeadAndBudget(t *testing.T) {
	t.Parallel()

	var got strings.Builder
	s := newStream(func(chunk string) { got.WriteString(chunk) })
	s.head("todoist", ModeFresh)
	if !strings.HasPrefix(got.String(), "# subagent todoist fresh\n") {
		t.Fatalf("head = %q, want the subagent line a client keys on", got.String())
	}

	for i := 0; i < 2000; i++ {
		s.event(event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "read"}))
	}
	text := got.String()
	if !strings.HasSuffix(text, "# activity truncated\n") {
		t.Fatalf("stream past the budget = %q, want it to end on the cut", text)
	}
	if len(text) > activityMaxChars+len("# activity truncated\n") {
		t.Fatalf("stream is %d chars, want it bounded by %d", len(text), activityMaxChars)
	}
}

func TestStreamWithoutEmit(t *testing.T) {
	t.Parallel()

	s := newStream(nil)
	s.head("research", ModeFresh)
	s.event(event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "read"}))
}

func event(t *testing.T, typ string, data any) protocol.Event {
	t.Helper()

	ev, err := protocol.NewEvent(typ, data)
	if err != nil {
		t.Fatalf("NewEvent(%q) error = %v", typ, err)
	}

	return *ev
}
