package protocol_test

import (
	"encoding/json"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestNewResponse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		cmd  protocol.Command
		data any
		want string
	}{
		{
			name: "with payload",
			cmd:  protocol.Command{ID: "7", Type: protocol.CmdPrompt},
			data: protocol.PromptParams{Message: "hi", Mode: protocol.ModeSteer},
			want: `{"id":"7","type":"response","command":"prompt","success":true,"data":{"message":"hi","mode":"steer"}}`,
		},
		{
			name: "without payload",
			cmd:  protocol.Command{ID: "8", Type: protocol.CmdAbort},
			data: nil,
			want: `{"id":"8","type":"response","command":"abort","success":true}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			resp, err := protocol.NewResponse(tt.cmd, tt.data)
			if err != nil {
				t.Fatalf("NewResponse() error = %v", err)
			}
			got, err := json.Marshal(resp)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("NewResponse() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestNewErrorResponse(t *testing.T) {
	t.Parallel()

	cmd := protocol.Command{ID: "3", Type: protocol.CmdSetModel}
	resp := protocol.NewErrorResponse(cmd, "unknown_model", "model not found")
	if resp.Success {
		t.Fatal("Success = true, want false")
	}
	if resp.Error == nil || resp.Error.Code != "unknown_model" {
		t.Fatalf("Error = %+v, want code unknown_model", resp.Error)
	}
	if resp.Command != protocol.CmdSetModel {
		t.Fatalf("Command = %q, want %q", resp.Command, protocol.CmdSetModel)
	}
}

func TestNewEvent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		typ  string
		data any
		want string
	}{
		{
			name: "text delta",
			typ:  protocol.EventTextDelta,
			data: protocol.TextDeltaData{Text: "hello"},
			want: `{"type":"text_delta","data":{"text":"hello"}}`,
		},
		{
			name: "settled without payload",
			typ:  protocol.EventAgentSettled,
			data: nil,
			want: `{"type":"agent_settled"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ev, err := protocol.NewEvent(tt.typ, tt.data)
			if err != nil {
				t.Fatalf("NewEvent() error = %v", err)
			}
			got, err := json.Marshal(ev)
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if string(got) != tt.want {
				t.Fatalf("NewEvent() = %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCommandDecode(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		raw       string
		wantID    string
		wantType  string
		wantField string
	}{
		{
			name:      "prompt",
			raw:       `{"id":"1","type":"prompt","params":{"message":"run tests"}}`,
			wantID:    "1",
			wantType:  protocol.CmdPrompt,
			wantField: "run tests",
		},
		{
			name:     "abort without params",
			raw:      `{"id":"2","type":"abort"}`,
			wantID:   "2",
			wantType: protocol.CmdAbort,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var cmd protocol.Command
			if err := json.Unmarshal([]byte(tt.raw), &cmd); err != nil {
				t.Fatalf("Unmarshal() error = %v", err)
			}
			if cmd.ID != tt.wantID || cmd.Type != tt.wantType {
				t.Fatalf("command = %+v, want id %q type %q", cmd, tt.wantID, tt.wantType)
			}
			if len(tt.wantField) == 0 {
				if len(cmd.Params) != 0 {
					t.Fatalf("Params = %s, want empty", cmd.Params)
				}
				return
			}
			var params protocol.PromptParams
			if err := json.Unmarshal(cmd.Params, &params); err != nil {
				t.Fatalf("Unmarshal(params) error = %v", err)
			}
			if params.Message != tt.wantField {
				t.Fatalf("Message = %q, want %q", params.Message, tt.wantField)
			}
		})
	}
}
func TestIsSlashCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		draft string
		want  bool
	}{
		{name: "bare command", draft: "/models", want: true},
		{name: "command with args", draft: "/model gpt-4o --default", want: true},
		{name: "unknown word", draft: "/frobnicate now", want: false},
		{name: "absolute path", draft: "/usr/local/bin/ksh -n ./x.sh", want: false},
		{name: "root only", draft: "/", want: false},
		{name: "double slash", draft: "//usr/bin", want: false},
		{name: "not a slash draft", draft: "models", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := protocol.IsSlashCommand(tt.draft); got != tt.want {
				t.Fatalf("IsSlashCommand(%q) = %v, want %v", tt.draft, got, tt.want)
			}
		})
	}
}
