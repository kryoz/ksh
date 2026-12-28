package transport

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
)

type advisorStub struct{ calls [][2]string }

func (s *advisorStub) Advisor(action, model string) (json.RawMessage, error) {
	s.calls = append(s.calls, [2]string{action, model})
	if action == "off" {
		return json.Marshal(map[string]any{"enabled": false, "state": "disabled"})
	}
	return json.Marshal(map[string]any{"enabled": true, "state": "running", "model": "review-model"})
}

func TestDispatchAdvisorToggle(t *testing.T) {
	stub := &advisorStub{}
	d := NewDispatcher(Deps{Advisor: stub})
	data, code, msg := d.Dispatch(context.Background(), protocol.Command{Type: protocol.CmdAdvisor, Params: json.RawMessage(`{"action":"toggle"}`)}, nil)
	if code != "" {
		t.Fatalf("Dispatch() = %s: %s", code, msg)
	}
	if len(stub.calls) != 1 || stub.calls[0][0] != "toggle" {
		t.Fatalf("calls = %v", stub.calls)
	}
	if _, ok := data.(json.RawMessage); !ok {
		t.Fatalf("data type = %T", data)
	}
}

func TestDispatchAdvisorEmptyActionToggles(t *testing.T) {
	stub := &advisorStub{}
	d := NewDispatcher(Deps{Advisor: stub})
	if _, code, msg := d.Dispatch(context.Background(), protocol.Command{Type: protocol.CmdAdvisor}, nil); code != "" {
		t.Fatalf("Dispatch() = %s: %s", code, msg)
	}
	if len(stub.calls) != 1 || stub.calls[0][0] != "" {
		t.Fatalf("calls = %v", stub.calls)
	}
}

func TestDispatchAdvisorUnsupported(t *testing.T) {
	d := NewDispatcher(Deps{})
	if _, code, _ := d.Dispatch(context.Background(), protocol.Command{Type: protocol.CmdAdvisor, Params: json.RawMessage(`{"action":"status"}`)}, nil); code != "unsupported" {
		t.Fatalf("code = %q, want unsupported", code)
	}
}

func TestCommandsIncludeAdvisor(t *testing.T) {
	d := NewDispatcher(Deps{})
	data, code, msg := d.Dispatch(context.Background(), protocol.Command{Type: protocol.CmdGetCommands}, nil)
	if code != "" {
		t.Fatalf("Dispatch() = %s: %s", code, msg)
	}
	raw, _ := json.Marshal(data)
	var decoded struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal commands: %v", err)
	}
	for _, cmd := range decoded.Commands {
		if cmd == protocol.CmdAdvisor {
			return
		}
	}
	t.Fatalf("commands %v missing %q", decoded.Commands, protocol.CmdAdvisor)
}
