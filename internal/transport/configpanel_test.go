package transport_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

type stubConfigPanel struct {
	last  protocol.SetConfigParams
	reads int
}

func (s *stubConfigPanel) ConfigPanelFor(scope string) (json.RawMessage, error) {
	s.reads++
	return json.RawMessage(`{"scope":"` + scope + `","sections":[]}`), nil
}

func (s *stubConfigPanel) SetConfigPanel(params protocol.SetConfigParams) (json.RawMessage, error) {
	s.last = params
	allow := false
	for _, change := range params.Changes {
		if change.Section == "permissions" && change.Key == "allowAll" {
			_ = json.Unmarshal(change.Value, &allow)
		}
	}
	return json.RawMessage(`{"scope":"` + params.Scope + `","sections":[{"key":"permissions","live":true,"fields":[{"key":"allowAll","value":` + strconv.FormatBool(allow) + `}]}]}`), nil
}

func TestConfigPanelCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		deps    transport.Deps
		cmd     protocol.Command
		want    string
		wantErr string
	}{
		{
			name: "get_config reports the panel schema",
			deps: transport.Deps{ConfigPanel: &stubConfigPanel{}},
			cmd:  protocol.Command{Type: protocol.CmdGetConfig},
			want: `"sections":[]`,
		},
		{
			name: "get_config carries the requested scope",
			deps: transport.Deps{ConfigPanel: &stubConfigPanel{}},
			cmd:  protocol.Command{Type: protocol.CmdGetConfig, Params: json.RawMessage(`{"scope":"global"}`)},
			want: `"scope":"global"`,
		},
		{
			name:    "get_config rejects broken params",
			deps:    transport.Deps{ConfigPanel: &stubConfigPanel{}},
			cmd:     protocol.Command{Type: protocol.CmdGetConfig, Params: json.RawMessage(`{`)},
			wantErr: "bad_params",
		},
		{
			name: "set_config carries changes",
			deps: transport.Deps{ConfigPanel: &stubConfigPanel{}},
			cmd: protocol.Command{Type: protocol.CmdSetConfig,
				Params: json.RawMessage(`{"changes":[{"section":"research","key":"enabled","value":true}]}`)},
			want: `"sections":`,
		},
		{
			name:    "set_config rejects broken params",
			deps:    transport.Deps{ConfigPanel: &stubConfigPanel{}},
			cmd:     protocol.Command{Type: protocol.CmdSetConfig, Params: json.RawMessage(`{`)},
			wantErr: "bad_params",
		},
		{
			deps:    transport.Deps{},
			cmd:     protocol.Command{Type: protocol.CmdGetConfig},
			wantErr: "unsupported",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			data, code, message := transport.NewDispatcher(tc.deps).Dispatch(context.Background(), tc.cmd, nil)
			if tc.wantErr != "" {
				if code != tc.wantErr {
					t.Fatalf("Dispatch() code = %q (%s), want %q", code, message, tc.wantErr)
				}
				return
			}
			if code != "" {
				t.Fatalf("Dispatch() error = %q: %s", code, message)
			}
			raw, err := json.Marshal(data)
			if err != nil {
				t.Fatalf("Marshal: %v", err)
			}
			if !strings.Contains(string(raw), tc.want) {
				t.Fatalf("Dispatch() = %s, want %q", raw, tc.want)
			}
		})
	}
}

type panelGateTool struct{}

func (panelGateTool) Name() string        { return "write" }
func (panelGateTool) Description() string { return "probe" }
func (panelGateTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (panelGateTool) Execute(context.Context, json.RawMessage, func(string)) (tools.Result, error) {
	return tools.Result{Content: "ran"}, nil
}

func TestConfigPanelUpdatesPermissionsGate(t *testing.T) {
	t.Parallel()

	panel := &stubConfigPanel{}
	gate := transport.NewPermissions()
	d := transport.NewDispatcher(transport.Deps{ConfigPanel: panel, Permissions: gate})
	tool := gate.Decorate(panelGateTool{})
	args := json.RawMessage(`{"path":"` + filepath.Join(t.TempDir(), "outside.txt") + `"}`)
	before, err := tool.Execute(context.Background(), args, nil)
	if err != nil || !before.IsError {
		t.Fatalf("a gated tool ran before allow_all was granted: %+v, err = %v", before, err)
	}
	cmd := protocol.Command{Type: protocol.CmdSetConfig,
		Params: json.RawMessage(`{"changes":[{"section":"permissions","key":"allowAll","value":true}]}`)}
	data, code, message := d.Dispatch(context.Background(), cmd, nil)
	if code != "" {
		t.Fatalf("Dispatch() error = %q: %s", code, message)
	}
	if len(panel.last.Changes) != 1 || panel.last.Changes[0].Section != "permissions" {
		t.Fatalf("panel received %+v", panel.last)
	}
	after, err := tool.Execute(context.Background(), args, nil)
	if err != nil || after.IsError || after.Content != "ran" {
		t.Fatalf("a gated tool was still refused after allowAll was enabled: %+v, err = %v", after, err)
	}
	if raw, err := json.Marshal(data); err != nil || !strings.Contains(string(raw), "sections") {
		t.Fatalf("Dispatch() = %s, err = %v", raw, err)
	}
}

func TestConfigPanelGlobalDoesNotOpenPermissionsGate(t *testing.T) {
	t.Parallel()

	panel := &stubConfigPanel{}
	gate := transport.NewPermissions()
	d := transport.NewDispatcher(transport.Deps{ConfigPanel: panel, Permissions: gate})
	tool := gate.Decorate(panelGateTool{})
	args := json.RawMessage(`{"path":"` + filepath.Join(t.TempDir(), "outside.txt") + `"}`)

	cmd := protocol.Command{Type: protocol.CmdSetConfig,
		Params: json.RawMessage(`{"scope":"global","changes":[{"section":"permissions","key":"allowAll","value":true}]}`)}
	_, code, message := d.Dispatch(context.Background(), cmd, nil)
	if code != "" {
		t.Fatalf("Dispatch() error = %q: %s", code, message)
	}
	if panel.last.Scope != "global" {
		t.Fatalf("panel received scope %q, want global", panel.last.Scope)
	}
	after, err := tool.Execute(context.Background(), args, nil)
	if err != nil || !after.IsError {
		t.Fatalf("a global allowAll write opened the live gate: %+v, err = %v", after, err)
	}
}
