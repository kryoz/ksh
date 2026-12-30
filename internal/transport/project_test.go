package transport_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/transport"
)

// stubProjects answers the project commands with the path it was given, so the
// dispatcher's wiring is covered without a second app in the transport tests: the
// echo is what a test reads back.
type stubProjects struct{}

func (s *stubProjects) ListProjects(path string) (json.RawMessage, error) {
	return json.RawMessage(`{"at":"` + path + `"}`), nil
}

func (s *stubProjects) SetProject(path string) (json.RawMessage, error) {
	return json.RawMessage(`{"root":"` + path + `"}`), nil
}

func (s *stubProjects) ForgetProject(path string) (json.RawMessage, error) {
	return json.RawMessage(`{"forgotten":"` + path + `"}`), nil
}

// TestServeSetProjectWhileTurnRuns pins the pick a second window makes while a
// turn of the addressed project runs: the server opens the picked directory
// beside the projects that work, so the running turn is no reason to refuse.
func TestServeSetProjectWhileTurnRuns(t *testing.T) {
	t.Parallel()

	stub := &stubProjects{}
	clientIn, records, _ := startServerWith(t, []([]provider.Event){
		provider.ToolTurn("working", provider.ToolCall{ID: "c1", Name: "bash",
			Args: json.RawMessage(`{"command":"sleep 1"}`)}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	}, func(d *transport.Deps) { d.Project = stub })

	send(t, clientIn, `{"id":"1","type":"prompt","params":{"message":"work"}}`)
	// The tool start is the moment the agent is running: the pick lands on it.
	for ev := range records {
		if ev.Event != nil && ev.Event.Type == protocol.EventToolStart {
			break
		}
	}

	send(t, clientIn, `{"id":"2","type":"set_project","params":{"path":"/tmp/beta"}}`)
	response := awaitResponse(t, records, "2")
	if !response.Success {
		t.Fatalf("set_project during a turn = %+v, want the pick to reach the switcher", response)
	}
	if !strings.Contains(string(response.Data), "/tmp/beta") {
		t.Fatalf("set_project data = %s, want the picked directory", response.Data)
	}
	// The turn still runs after the switch: wait for the agent to settle so
	// cleanup does not close the session under a running bash tool.
	for ev := range records {
		if ev.Event != nil && ev.Event.Type == protocol.EventAgentSettled {
			break
		}
	}
}

// TestServeProjectCommands covers the project commands on a server with a
// switcher wired in: the payload path reaches the app, and a switch without a
// directory is a protocol error, not a switch to nowhere.
func TestServeProjectCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		line string
		want string
		code string
	}{
		{name: "list opens on the default path", line: `{"id":"1","type":"list_projects"}`, want: `"at":""`},
		{name: "list carries the browsed path", line: `{"id":"1","type":"list_projects","params":{"path":"/tmp"}}`, want: `/tmp`},
		{name: "switch carries the directory", line: `{"id":"1","type":"set_project","params":{"path":"/tmp"}}`, want: `/tmp`},
		{name: "switch without a path is refused", line: `{"id":"1","type":"set_project"}`, code: "bad_params"},
		{name: "switch with a payload of the wrong shape is refused", line: `{"id":"1","type":"set_project","params":{"path":5}}`, code: "bad_params"},
		{name: "forget carries the directory", line: `{"id":"1","type":"forget_project","params":{"path":"/tmp"}}`, want: `/tmp`},
		{name: "forget without a path is refused", line: `{"id":"1","type":"forget_project"}`, code: "bad_params"},
		{name: "forget with a payload of the wrong shape is refused", line: `{"id":"1","type":"forget_project","params":{"path":5}}`, code: "bad_params"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			stub := &stubProjects{}
			clientIn, records, _ := startServerWith(t, nil, func(d *transport.Deps) { d.Project = stub })
			send(t, clientIn, test.line)

			for ev := range records {
				if ev.Response == nil {
					continue
				}
				if test.code != "" {
					if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != test.code {
						t.Fatalf("response = %+v, want the %q refusal", ev.Response, test.code)
					}

					return
				}
				if !ev.Response.Success {
					t.Fatalf("response = %+v, want success", ev.Response)
				}
				if !strings.Contains(string(ev.Response.Data), test.want) {
					t.Fatalf("response data = %s, want it to carry %q", ev.Response.Data, test.want)
				}

				return
			}
		})
	}
}

// TestServeProjectsUnsupported covers both project commands on a server with no
// switcher wired in: the refusal is a protocol error, not a silent no-op.
func TestServeProjectsUnsupported(t *testing.T) {
	t.Parallel()

	tests := []string{protocol.CmdListProjects, protocol.CmdSetProject, protocol.CmdForgetProject}

	for _, command := range tests {
		t.Run(command, func(t *testing.T) {
			t.Parallel()

			clientIn, records, _ := startServer(t, nil)
			send(t, clientIn, `{"id":"1","type":"`+command+`","params":{"path":"/tmp"}}`)

			for ev := range records {
				if ev.Response == nil {
					continue
				}
				if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "unsupported" {
					t.Fatalf("%s response = %+v, want an unsupported refusal", command, ev.Response)
				}

				return
			}
		})
	}
}

// TestServeAdvertisesProjectCommands pins the protocol surface: the commands
// clients can send are the ones get_commands lists.
func TestServeAdvertisesProjectCommands(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)
	send(t, clientIn, `{"id":"1","type":"get_commands"}`)

	for ev := range records {
		if ev.Response == nil {
			continue
		}
		for _, command := range []string{protocol.CmdListProjects, protocol.CmdSetProject, protocol.CmdForgetProject} {
			if !strings.Contains(string(ev.Response.Data), command) {
				t.Fatalf("get_commands = %s, want %q listed", ev.Response.Data, command)
			}
		}
		if !strings.Contains(string(ev.Response.Data), "project") {
			t.Fatalf("get_commands = %s, want the /project slash command listed", ev.Response.Data)
		}

		return
	}
}
