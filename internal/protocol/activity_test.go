package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestParseChildActivity(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		line   string
		want   protocol.ChildActivity
		parsed bool
	}{
		{
			name: "the head line a client keys the stream on",
			line: `{"kind":"head","role":"research","mode":"fresh","goal":"how is x built",` +
				`"scope":"internal/x","report_form":"short lines","bounds":"read-only tools, one report",` +
				`"timeout_ms":600000}`,
			want: protocol.ChildActivity{
				Kind: protocol.ActivityHead, Role: "research", Mode: "fresh",
				Goal: "how is x built", Scope: "internal/x", ReportForm: "short lines",
				Bounds: "read-only tools, one report", TimeoutMs: 600000,
			},
			parsed: true,
		},
		{
			name:   "the output of any other tool is not an activity",
			line:   "go build ./... 0.4s",
			parsed: false,
		},
		{
			name:   "json with no kind is not an activity",
			line:   `{"role":"research"}`,
			parsed: false,
		},
		{
			name:   "a broken line is not an activity",
			line:   `{"kind":"call","name":"read"`,
			parsed: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, ok := protocol.ParseChildActivity(test.line)
			if ok != test.parsed {
				t.Fatalf("ParseChildActivity(%q) ok = %v, want %v", test.line, ok, test.parsed)
			}
			if ok && got != test.want {
				t.Fatalf("ParseChildActivity(%q) = %+v, want %+v", test.line, got, test.want)
			}
		})
	}
}

func TestChildActivityLine(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		activity protocol.ChildActivity
		want     string
	}{
		{
			name:     "the head names the role and the mode",
			activity: protocol.ChildActivity{Kind: protocol.ActivityHead, Role: "todoist", Mode: "fresh"},
			want:     "subagent todoist fresh",
		},
		{
			name:     "a turn is one word",
			activity: protocol.ChildActivity{Kind: protocol.ActivityTurn},
			want:     "turn",
		},
		{
			name:     "a call names its tool and its arguments",
			activity: protocol.ChildActivity{Kind: protocol.ActivityCall, Name: "read", Args: `{"path":"a.go"}`},
			want:     `read {"path":"a.go"}`,
		},
		{
			name:     "a call with no name is still a call",
			activity: protocol.ChildActivity{Kind: protocol.ActivityCall},
			want:     "tool",
		},
		{
			name:     "a result states the size of the answer",
			activity: protocol.ChildActivity{Kind: protocol.ActivityResult, Name: "grep", Bytes: 10},
			want:     "grep ok 10b",
		},
		{
			name:     "a failed result says so",
			activity: protocol.ChildActivity{Kind: protocol.ActivityResult, Name: "bash", Bytes: 161, IsError: true},
			want:     "bash error 161b",
		},
		{
			name:     "text and notes print themselves",
			activity: protocol.ChildActivity{Kind: protocol.ActivityText, Text: "reading the file"},
			want:     "reading the file",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := test.activity.Line(); got != test.want {
				t.Fatalf("Line() = %q, want %q", got, test.want)
			}
		})
	}
}

// TestChildActivityWireShape pins the field names a client parses: a rename is a
// breaking change for the web page and the terminal alike.
func TestChildActivityWireShape(t *testing.T) {
	t.Parallel()

	data, err := json.Marshal(protocol.ChildActivity{
		Kind: protocol.ActivityResult, CallID: "c1", Name: "read",
		Content: "package main", Bytes: 12, IsError: true, Text: "note",
	})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	want := `{"kind":"result","call_id":"c1","name":"read","content":"package main",` +
		`"bytes":12,"is_error":true,"text":"note"}`
	if string(data) != want {
		t.Fatalf("marshal = %s, want %s", data, want)
	}

	// The head carries the brief of the run: the task, the scope, the report
	// form, the bounds and the wall-clock limit.
	data, err = json.Marshal(protocol.ChildActivity{
		Kind: protocol.ActivityHead, Role: "research", Mode: "fresh",
		Goal: "how is x built", Scope: "internal/x", ReportForm: "short lines",
		Bounds: "read-only tools, one report", TimeoutMs: 600000,
	})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	want = `{"kind":"head","role":"research","mode":"fresh","goal":"how is x built",` +
		`"scope":"internal/x","report_form":"short lines","bounds":"read-only tools, one report",` +
		`"timeout_ms":600000}`
	if string(data) != want {
		t.Fatalf("marshal = %s, want %s", data, want)
	}
}
