package child

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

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
		want   []protocol.ChildActivity
	}{
		{
			name: "text deltas leave one event at the end of a message",
			events: []protocol.Event{
				text("hello\n"),
				text("world"),
				event(t, protocol.EventMessageEnd, nil),
			},
			want: []protocol.ChildActivity{{Kind: protocol.ActivityText, Text: "hello\nworld"}},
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
			want: []protocol.ChildActivity{
				{Kind: protocol.ActivityCall, CallID: "1", Name: "read", Args: `{"path":"a.go"}`},
				{Kind: protocol.ActivityResult, CallID: "1", Name: "read", Content: "0:abcde|package main", Bytes: 20},
			},
		},
		{
			name: "a failed tool says so",
			events: []protocol.Event{
				event(t, protocol.EventToolEnd, protocol.ToolEndData{
					ID: "1", Name: "grep", Content: "no matches", IsError: true,
				}),
			},
			want: []protocol.ChildActivity{
				{Kind: protocol.ActivityResult, CallID: "1", Name: "grep", Content: "no matches", Bytes: 10, IsError: true},
			},
		},
		{
			name: "a request report reaches the client as one ctx line",
			events: []protocol.Event{
				event(t, protocol.EventRequestReport, protocol.RequestReportData{
					Report: json.RawMessage(`{"totals":{"prompt_tokens":1200,"context_window":4096,"window_used":0.29}}`),
				}),
			},
			want: []protocol.ChildActivity{
				{Kind: protocol.ActivityCtx, PromptTokens: 1200, ContextWindow: 4096, WindowUsed: 0.29},
			},
		},
		{
			name:   "a report with no priced request is dropped",
			events: []protocol.Event{event(t, protocol.EventRequestReport, protocol.RequestReportData{Report: json.RawMessage(`{"totals":{"context_window":4096}}`)})},
			want:   nil,
		},
		{
			name: "a call flushes the text that came before it",
			events: []protocol.Event{
				text("reading"),
				event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "read"}),
			},
			want: []protocol.ChildActivity{
				{Kind: protocol.ActivityText, Text: "reading"},
				{Kind: protocol.ActivityCall, CallID: "1", Name: "read"},
			},
		},
		{
			name: "a long result travels clipped, with its true size",
			events: []protocol.Event{
				event(t, protocol.EventToolEnd, protocol.ToolEndData{
					ID: "1", Name: "read", Content: strings.Repeat("x", activityResultClip+10),
				}),
			},
			want: []protocol.ChildActivity{
				{
					Kind:    protocol.ActivityResult,
					CallID:  "1",
					Name:    "read",
					Content: strings.Repeat("x", activityResultClip) + "...",
					Bytes:   activityResultClip + 10,
				},
			},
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

			var got []protocol.ChildActivity
			s := newStream(func(chunk string) {
				activity, ok := protocol.ParseChildActivity(chunk)
				if !ok {
					t.Fatalf("line %q is not an activity record", chunk)
				}
				got = append(got, activity)
			})
			for _, ev := range test.events {
				s.event(ev)
			}
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("stream = %+v, want %+v", got, test.want)
			}
		})
	}
}

func TestStreamProgress(t *testing.T) {
	t.Parallel()

	later := time.Now().Add(progressInterval + time.Second)
	turn := event(t, protocol.EventTurnStart, nil)
	thinking := event(t, protocol.EventThinkingDelta, protocol.ThinkingDeltaData{Thinking: "reasoning"})
	writing := event(t, protocol.EventTextDelta, protocol.TextDeltaData{Text: "hello"})
	arguments := event(t, protocol.EventToolCallDelta, protocol.ToolCallDeltaData{Name: "read", Bytes: 512, Args: `{"path":"a.go"}`})
	call := event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "bash"})
	result := event(t, protocol.EventToolEnd, protocol.ToolEndData{ID: "1", Name: "bash", Content: "ok"})

	tests := []struct {
		name   string
		events []protocol.Event
		at     time.Time
		spent  int
		want   string
	}{
		{"waiting for the model", []protocol.Event{turn}, later, 0, "thinking"},
		{"reasoning counts bytes", []protocol.Event{turn, thinking}, later, 0, "thinking 9 B"},
		{"writing counts bytes", []protocol.Event{turn, writing}, later, 0, "writing 5 B"},
		{"written arguments count bytes", []protocol.Event{turn, arguments}, later, 0, "arguments 512 B"},
		{"a running tool names itself", []protocol.Event{turn, call}, later, 0, "running bash"},
		{"after a tool the model thinks again", []protocol.Event{turn, call, result}, later, 0, "thinking"},
		{"no note before the interval", []protocol.Event{turn}, time.Now().Add(progressInterval / 2), 0, ""},
		{"no note before the turn starts", nil, later, 0, ""},
		{"past the budget the stream stays quiet", []protocol.Event{turn}, later, activityMaxChars, ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			var notes []string
			s := newStream(func(chunk string) {
				activity, ok := protocol.ParseChildActivity(chunk)
				if !ok {
					t.Fatalf("line %q is not an activity record", chunk)
				}
				if activity.Kind == protocol.ActivityNote {
					notes = append(notes, activity.Text)
				}
			})
			s.head(brief{role: "todoist", mode: ModeFresh})
			for _, ev := range test.events {
				s.event(ev)
			}
			s.spent = test.spent
			s.progress(test.at)

			var want []string
			if test.want != "" {
				want = []string{test.want}
			}
			if !reflect.DeepEqual(notes, want) {
				t.Fatalf("progress notes = %q, want %q", notes, want)
			}
		})
	}
}

func TestStreamHeadAndBudget(t *testing.T) {
	t.Parallel()

	var got []protocol.ChildActivity
	s := newStream(func(chunk string) {
		activity, ok := protocol.ParseChildActivity(chunk)
		if !ok {
			t.Fatalf("line %q is not an activity record", chunk)
		}
		got = append(got, activity)
	})
	s.head(brief{
		role: "todoist", mode: ModeFresh, goal: "fix the thing",
		scope: "internal/x", bounds: "the parent's tools, one task", timeoutMs: 600000,
	})
	if len(got) != 1 || got[0].Kind != protocol.ActivityHead ||
		got[0].Role != "todoist" || got[0].Mode != ModeFresh ||
		got[0].Goal != "fix the thing" || got[0].Scope != "internal/x" ||
		got[0].Bounds != "the parent's tools, one task" || got[0].TimeoutMs != 600000 {
		t.Fatalf("head = %+v, want the head line a client keys on with the brief", got)
	}

	// A long goal rides the head clipped: the brief is a caption, the first
	// user message of the run holds the whole words.
	long := strings.Repeat("word ", 1000)
	s.head(brief{role: "todoist", mode: ModeFresh, goal: long})
	clipped := got[len(got)-1]
	if clipped.Goal != clipText(long, activityTextClip) || len([]rune(clipped.Goal)) != activityTextClip+3 {
		t.Fatalf("head goal = %d runes, want it clipped to %d", len([]rune(clipped.Goal)), activityTextClip)
	}

	for i := 0; i < 8000; i++ {
		s.event(event(t, protocol.EventToolStart, protocol.ToolStartData{ID: "1", Name: "read"}))
	}
	last := got[len(got)-1]
	if last.Kind != protocol.ActivityNote || last.Text != activityDone {
		t.Fatalf("stream past the budget ends on %+v, want the cut note", last)
	}
	total := 0
	for _, activity := range got {
		data, err := json.Marshal(activity)
		if err != nil {
			t.Fatalf("marshalling the stream: %v", err)
		}
		total += len(data) + 1
	}
	if total > activityMaxChars+len(activityDone)+120 {
		t.Fatalf("stream is %d chars, want it bounded by %d", total, activityMaxChars)
	}
}

func TestStreamWithoutEmit(t *testing.T) {
	t.Parallel()

	s := newStream(nil)
	s.head(brief{role: "research", mode: ModeFresh})
}

func event(t *testing.T, typ string, data any) protocol.Event {
	t.Helper()

	ev, err := protocol.NewEvent(typ, data)
	if err != nil {
		t.Fatalf("NewEvent(%q) error = %v", typ, err)
	}

	return *ev
}
