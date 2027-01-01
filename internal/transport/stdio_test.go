package transport_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

// TestServeCommandsAdvertisesSlashCommands drives get_commands: a web client
// builds its command menu from the answer, so the table has to travel.
func TestServeCommandsAdvertisesSlashCommands(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)
	send(t, clientIn, `{"id":"1","type":"get_commands"}`)

	response := awaitResponse(t, records, "1")
	var data struct {
		Commands []string                    `json:"commands"`
		Slash    []protocol.SlashCommandSpec `json:"slash"`
	}
	if err := json.Unmarshal(response.Data, &data); err != nil {
		t.Fatalf("get_commands data = %s: %v", response.Data, err)
	}

	if len(data.Slash) == 0 {
		t.Fatal("slash commands = none, want the table every client lists")
	}
	for _, want := range []string{
		protocol.CmdListFiles, protocol.CmdGetMessages, protocol.CmdSetStyle,
		protocol.CmdCompact, protocol.CmdAdvisor,
		protocol.CmdListProjects, protocol.CmdSetProject, protocol.CmdForgetProject,
	} {
		if !slices.Contains(data.Commands, want) {
			t.Fatalf("commands = %v, want %s advertised", data.Commands, want)
		}
	}
	var hasProjectSlash bool
	for _, slash := range data.Slash {
		if slash.Name == "project" {
			hasProjectSlash = true
		}
	}
	if !hasProjectSlash {
		t.Fatalf("slash table = %+v, want /project listed", data.Slash)
	}
}

// TestServeListFilesNeedsALister keeps the command honest when the app gives no
// file index: the client is told, and nothing is invented.
func TestServeListFilesNeedsALister(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)
	send(t, clientIn, `{"id":"1","type":"list_files"}`)

	response := awaitResponse(t, records, "1")
	if response.Success {
		t.Fatalf("list_files without a lister = %+v, want a refusal", response)
	}
	if response.Error == nil || response.Error.Code != "unsupported" {
		t.Fatalf("error = %+v, want unsupported", response.Error)
	}
}

// TestServeMessagesPage bounds the snapshot: a client that asks for the tail gets
// it, and the total tells it how much sits above. The bound cases are what a
// hostile client sends: a limit at the integer ceiling must answer with a page,
// not with the server dying on a slice bound.
func TestServeMessagesPage(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, []([]provider.Event){
		provider.TextTurn("hello", provider.Usage{}),
	})
	send(t, clientIn, `{"id":"1","type":"prompt","params":{"message":"hi"}}`)
	for ev := range records {
		if ev.Event != nil && ev.Event.Type == protocol.EventAgentSettled {
			break
		}
	}

	total := len(sessions.agent.Messages())
	if total < 2 {
		t.Fatalf("messages = %d, want a user message and an answer", total)
	}

	tests := []struct {
		name       string
		params     string
		wantOffset int
		wantCount  int
		wantRole   string
		wantFailed bool
	}{
		{name: "whole history", wantCount: total},
		{name: "one message of the tail", params: `{"offset":1,"limit":1}`, wantOffset: 1, wantCount: 1, wantRole: provider.RoleAssistant},
		{name: "limit past the end", params: `{"offset":1,"limit":99}`, wantOffset: 1, wantCount: total - 1},
		{name: "offset past the end", params: `{"offset":99,"limit":1}`, wantOffset: 99},
		{name: "limit at the integer ceiling", params: `{"offset":1,"limit":9223372036854775807}`, wantOffset: 1, wantCount: total - 1},
		{name: "no limit reads the rest", params: `{"offset":1}`, wantOffset: 1, wantCount: total - 1},
		{name: "negative offset", params: `{"offset":-1}`, wantFailed: true},
	}

	for _, tc := range tests {
		id := "page-" + tc.name
		record := `{"id":"` + id + `","type":"get_messages"}`
		if tc.params != "" {
			record = `{"id":"` + id + `","type":"get_messages","params":` + tc.params + `}`
		}
		send(t, clientIn, record)
		response := awaitResponse(t, records, id)

		if tc.wantFailed {
			if response.Success {
				t.Fatalf("%s: page = %+v, want the bounds refused", tc.name, response)
			}

			continue
		}
		if !response.Success {
			t.Fatalf("%s: response = %+v, want a page", tc.name, response)
		}

		var page protocol.MessagesPage
		if err := json.Unmarshal(response.Data, &page); err != nil {
			t.Fatalf("%s: get_messages data = %s: %v", tc.name, response.Data, err)
		}
		if page.Total != total || page.Offset != tc.wantOffset || len(page.Messages) != tc.wantCount {
			t.Fatalf("%s: page = %+v, want %d messages of %d at offset %d", tc.name, page, tc.wantCount, total, tc.wantOffset)
		}
		if tc.wantRole != "" && page.Messages[0].Role != tc.wantRole {
			t.Fatalf("%s: role = %q, want the answer the model wrote", tc.name, page.Messages[0].Role)
		}
	}
}

// awaitResponse returns the response of one command id, failing on the stream end.
func awaitResponse(t *testing.T, records chan decoded, id string) *protocol.Response {
	t.Helper()

	for ev := range records {
		if ev.Response != nil && ev.Response.ID == id {
			return ev.Response
		}
	}
	t.Fatalf("no response to command %s", id)

	return nil
}

func TestServePromptStream(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, []([]provider.Event){
		provider.TextTurn("hello", provider.Usage{PromptTokens: 5, CompletionTokens: 1}),
	})

	send(t, clientIn, `{"id":"1","type":"prompt","params":{"message":"hi"}}`)

	seen := map[string]bool{}
	var response *protocol.Response
	for ev := range records {
		if ev.Response != nil && ev.Response.ID == "1" {
			response = ev.Response
		}
		if ev.Event != nil {
			seen[ev.Event.Type] = true
			if ev.Event.Type == protocol.EventAgentSettled {
				break
			}
		}
	}

	if response == nil {
		t.Fatal("no response for prompt command")
	}
	if !response.Success {
		t.Fatalf("response = %+v, want success", response)
	}
	for _, typ := range []string{protocol.EventAgentStart, protocol.EventTextDelta, protocol.EventAgentEnd, protocol.EventAgentSettled} {
		if !seen[typ] {
			t.Fatalf("missing event %q, seen %v", typ, seen)
		}
	}
}

func TestServeCommands(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"list_models"}`)
	send(t, clientIn, `{"id":"2","type":"get_state"}`)
	send(t, clientIn, `{"id":"3","type":"analyze_request"}`)
	send(t, clientIn, `{"id":"4","type":"set_model","params":{"model":"missing"}}`)
	send(t, clientIn, `{"id":"5","type":"nope"}`)

	got := map[string]*protocol.Response{}
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		got[ev.Response.ID] = ev.Response
		if len(got) == 5 {
			break
		}
	}

	if resp := got["1"]; resp == nil || !resp.Success || !strings.Contains(string(resp.Data), "test-model") {
		t.Fatalf("list_models response = %+v", resp)
	}
	if resp := got["2"]; resp == nil || !resp.Success || !strings.Contains(string(resp.Data), "session_path") {
		t.Fatalf("get_state response = %+v", resp)
	}
	if resp := got["3"]; resp == nil || !resp.Success || !strings.Contains(string(resp.Data), "verdict") {
		t.Fatalf("analyze_request response = %+v", resp)
	}
	if resp := got["4"]; resp == nil || resp.Success || resp.Error == nil || resp.Error.Code != "unknown_model" {
		t.Fatalf("set_model response = %+v", resp)
	}
	if resp := got["5"]; resp == nil || resp.Success || resp.Error == nil || resp.Error.Code != "unknown_command" {
		t.Fatalf("unknown command response = %+v", resp)
	}
}

// TestServeStateCarriesBranch drives the project fact a header shows: the state a
// client polls names the branch of the working tree, and the field is there with no
// reader wired, so a client never reads a missing key as a moved branch.
func TestServeStateCarriesBranch(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		wire func(*transport.Deps)
		want string
	}{
		{name: "no git wiring answers an empty branch", wire: nil, want: ""},
		{
			name: "the working tree answers its branch",
			wire: func(d *transport.Deps) { d.Git = stubBranch("feature/state") },
			want: "feature/state",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			clientIn, records, _ := startServerWith(t, nil, test.wire)
			send(t, clientIn, `{"id":"1","type":"get_state"}`)

			var state struct {
				Project string `json:"project"`
				Branch  string `json:"branch"`
			}
			response := awaitResponse(t, records, "1")
			if !response.Success {
				t.Fatalf("get_state response = %+v, want success", response)
			}
			if err := json.Unmarshal(response.Data, &state); err != nil {
				t.Fatalf("get_state data = %s: %v", response.Data, err)
			}
			if state.Branch != test.want {
				t.Fatalf("branch = %q, want %q", state.Branch, test.want)
			}
		})
	}
}

// stubBranch is a BranchReader fixed on one answer.
type stubBranch string

func (b stubBranch) Branch(context.Context) string { return string(b) }

func (stubBranch) ChangedFiles(context.Context) ([]protocol.ChangedFile, error) {
	return nil, nil
}

func (stubBranch) FileDiff(context.Context, string) (string, bool, error) {
	return "", false, nil
}

// TestServeFollowUpOnIdleAgent pins the fallback: a follow-up has no run to
// queue behind while the agent is idle, so the message starts a run instead of
// sitting in the queue forever.
func TestServeFollowUpOnIdleAgent(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, []([]provider.Event){
		provider.TextTurn("queued answer", provider.Usage{}),
	})

	send(t, clientIn, `{"id":"1","type":"prompt","params":{"message":"later","mode":"follow_up"}}`)

	seen := map[string]bool{}
	for ev := range records {
		if ev.Event != nil {
			seen[ev.Event.Type] = true
			if ev.Event.Type == protocol.EventAgentSettled {
				break
			}
		}
	}

	if !seen[protocol.EventTextDelta] {
		t.Fatalf("events = %v, want the follow-up to run on an idle agent", seen)
	}
}

func TestServeBash(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"bash","params":{"command":"echo from-bash"}}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if !ev.Response.Success {
			t.Fatalf("bash response = %+v", ev.Response)
		}
		if !strings.Contains(string(ev.Response.Data), "from-bash") {
			t.Fatalf("bash data = %s", ev.Response.Data)
		}
		break
	}
}

// TestServeResearch covers the command on a server that has no researcher wired:
// the answer is a refusal in words, not a clean result.
func TestServeResearchUnsupported(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"research","params":{"goal":"why"}}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "unsupported" {
			t.Fatalf("research response = %+v, want an unsupported refusal", ev.Response)
		}

		break
	}
}

// TestServeDoctorUnsupported covers the command on a server with no doctor wired
// in: a client must hear that the report is unavailable, not read an empty one.
func TestServeDoctorUnsupported(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"doctor","params":{"action":"show"}}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "unsupported" {
			t.Fatalf("doctor response = %+v, want an unsupported refusal", ev.Response)
		}

		break
	}
}

// TestServeCompactUnsupported covers the command on a server with no compaction
// wired in: the refusal is a protocol error, not a silent no-op.
func TestServeCompactUnsupported(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"compact"}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "unsupported" {
			t.Fatalf("compact response = %+v, want an unsupported refusal", ev.Response)
		}

		break
	}
}

// TestServeCompactReports drives the command with a compactor wired in: the
// report the feature rendered reaches the client as the response data.
func TestServeCompactReports(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, func(d *transport.Deps) {
		d.Compact = &stubCompactor{text: "compacted 12 entries"}
	})

	send(t, clientIn, `{"id":"1","type":"compact"}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if !ev.Response.Success {
			t.Fatalf("compact response = %+v, want success", ev.Response)
		}
		if !strings.Contains(string(ev.Response.Data), "compacted 12 entries") {
			t.Fatalf("compact data = %s, want the report the feature rendered", ev.Response.Data)
		}

		break
	}
}

// stubCompactor is a compactor that answers with a fixed report.
type stubCompactor struct {
	text string
}

// Compact implements transport.Compactor.
func (s *stubCompactor) Compact(_ context.Context) (json.RawMessage, error) {
	return json.Marshal(map[string]any{"text": s.text, "messages": 12})
}

// TestServeResearchRequiresGoal pins the argument check: a command without a
// goal never reaches the runner.
func TestServeResearchRequiresGoal(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, func(d *transport.Deps) { d.Research = &stubResearcher{} })

	send(t, clientIn, `{"id":"1","type":"research","params":{}}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "bad_params" {
			t.Fatalf("research response = %+v, want a bad_params refusal", ev.Response)
		}

		break
	}
}

// TestServeResearchReports covers the command with a researcher wired in: the
// report is text the server renders.
func TestServeResearchReports(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, func(d *transport.Deps) { d.Research = &stubResearcher{} })

	send(t, clientIn, `{"id":"1","type":"research","params":{"goal":"how is x built"}}`)
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		if !ev.Response.Success {
			t.Fatalf("research response = %+v", ev.Response)
		}
		if !strings.Contains(string(ev.Response.Data), "child report") {
			t.Fatalf("research data = %s", ev.Response.Data)
		}

		break
	}
}

// stubResearcher is the app's research method for the transport tests.
type stubResearcher struct{}

func (s *stubResearcher) Research(ctx context.Context, goal, scope, report string, emit func(string)) (json.RawMessage, error) {
	if emit != nil {
		emit(`{"kind":"head","role":"research","mode":"fresh"}` + "\n")
	}

	return json.Marshal(map[string]string{"mode": "fresh", "text": "child report for " + goal})
}

// TestServeBashStreamsProgress covers a long command from the client: its newest
// output line arrives as tool_update keyed by the command id, so a client can
// show movement while the command still runs.
func TestServeBashStreamsProgress(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServer(t, nil)

	send(t, clientIn, `{"id":"7","type":"bash","params":{"command":"for i in 1 2 3; do echo step-$i; sleep 0.4; done"}}`)

	progress := 0
	for ev := range records {
		if ev.Event != nil && ev.Event.Type == protocol.EventToolUpdate {
			var data protocol.ToolUpdateData
			if err := json.Unmarshal(ev.Event.Data, &data); err != nil {
				t.Fatalf("decoding tool_update: %v", err)
			}
			if data.ID != "7" {
				t.Fatalf("tool_update id = %q, want the command id", data.ID)
			}
			progress++
			continue
		}
		if ev.Response == nil {
			continue
		}
		if progress == 0 {
			t.Fatal("bash response arrived with no progress event")
		}
		break
	}
}

func TestServeNewSession(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, nil)

	send(t, clientIn, `{"id":"1","type":"new_session"}`)
	send(t, clientIn, `{"id":"2","type":"get_state"}`)

	got := map[string]*protocol.Response{}
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		got[ev.Response.ID] = ev.Response
		if len(got) == 2 {
			break
		}
	}

	newHandle := sessions.agent.Session().Handle()
	resp := got["1"]
	if resp == nil || !resp.Success || !strings.Contains(string(resp.Data), newHandle) {
		t.Fatalf("new_session response = %+v, want %s", resp, newHandle)
	}
	if sessions.count != 1 {
		t.Fatalf("rotator calls = %d, want one", sessions.count)
	}
	state := got["2"]
	if state == nil || !state.Success || !strings.Contains(string(state.Data), newHandle) {
		t.Fatalf("get_state after new_session = %+v, want the new session reported", state)
	}
}

// TestServeForkSession rewinds the open session to its first message: the
// history after it is deleted, and the session file stays the same.
func TestServeForkSession(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, nil)
	sess := sessions.agent.Session()
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "keep"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "drop"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	first := sess.Messages()[0].EntryID
	if first == "" {
		t.Fatal("first message has no entry_id")
	}

	send(t, clientIn, fmt.Sprintf(`{"id":"1","type":"fork_session","params":{"entry_id":%q}}`, first))
	send(t, clientIn, `{"id":"2","type":"get_messages"}`)

	got := map[string]*protocol.Response{}
	for ev := range records {
		if ev.Response == nil {
			continue
		}
		got[ev.Response.ID] = ev.Response
		if len(got) == 2 {
			break
		}
	}
	resp := got["1"]
	if resp == nil || !resp.Success {
		t.Fatalf("fork_session response = %+v", resp)
	}
	var page protocol.MessagesPage
	if err := json.Unmarshal(got["2"].Data, &page); err != nil {
		t.Fatalf("get_messages data = %s: %v", got["2"].Data, err)
	}
	if page.Total != 1 || len(page.Messages) != 1 || page.Messages[0].Content != "keep" {
		t.Fatalf("history after fork = %+v, want only the kept message", page)
	}
}

// TestServeListAndResumeSessions drives the picker round trip: rotate to a new
// session, list them with the active one marked, move the agent back to the
// first one, and reject a resume with no path.
func TestServeListAndResumeSessions(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, nil)
	first := sessions.agent.Session().Handle()
	if _, err := sessions.agent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "kept"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	send(t, clientIn, `{"id":"1","type":"new_session"}`)
	if resp := awaitResponse(t, records, "1"); resp == nil || !resp.Success {
		t.Fatalf("new_session response = %+v", resp)
	}
	fresh := sessions.agent.Session().Handle()
	if _, err := sessions.agent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "fresh"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	send(t, clientIn, `{"id":"2","type":"list_sessions"}`)
	list := awaitResponse(t, records, "2")
	if list == nil || !list.Success {
		t.Fatalf("list_sessions response = %+v", list)
	}
	var data struct {
		Sessions []session.Summary `json:"sessions"`
	}
	if err := json.Unmarshal(list.Data, &data); err != nil {
		t.Fatalf("list_sessions data = %s: %v", list.Data, err)
	}
	if len(data.Sessions) != 2 {
		t.Fatalf("sessions = %+v, want the first session and the rotated one", data.Sessions)
	}
	if newest := data.Sessions[0]; !newest.Active || newest.Path != fresh {
		t.Fatalf("newest session = %+v, want %s marked active", newest, fresh)
	}

	send(t, clientIn, `{"id":"6","type":"list_sessions","params":{"offset":0,"limit":1}}`)
	paged := awaitResponse(t, records, "6")
	var page struct {
		Sessions []session.Summary `json:"sessions"`
		Total    int               `json:"total"`
		Offset   int               `json:"offset"`
	}
	if paged == nil || !paged.Success || json.Unmarshal(paged.Data, &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].Path != fresh || page.Total != 2 || page.Offset != 0 {
		t.Fatalf("paged list_sessions = %+v, want the newest alone with total 2", paged)
	}
	send(t, clientIn, `{"id":"7","type":"list_sessions","params":{"offset":1,"limit":1}}`)
	paged = awaitResponse(t, records, "7")
	if paged == nil || !paged.Success || json.Unmarshal(paged.Data, &page) != nil || len(page.Sessions) != 1 || page.Sessions[0].Path != first || page.Total != 2 || page.Offset != 1 {
		t.Fatalf("paged list_sessions at offset 1 = %+v, want the first session alone", paged)
	}
	send(t, clientIn, `{"id":"8","type":"list_sessions","params":{"limit":-1}}`)
	if bad := awaitResponse(t, records, "8"); bad == nil || bad.Success || bad.Error == nil || bad.Error.Code != "bad_params" {
		t.Fatalf("list_sessions with negative limit = %+v, want bad_params", bad)
	}

	send(t, clientIn, fmt.Sprintf(`{"id":"3","type":"resume_session","params":{"path":%q}}`, first))
	resumed := awaitResponse(t, records, "3")
	if resumed == nil || !resumed.Success || !strings.Contains(string(resumed.Data), first) {
		t.Fatalf("resume_session response = %+v", resumed)
	}
	if got := sessions.agent.Session().Handle(); got != first {
		t.Fatalf("agent session = %s, want %s", got, first)
	}

	send(t, clientIn, `{"id":"4","type":"resume_session","params":{}}`)
	if bad := awaitResponse(t, records, "4"); bad == nil || bad.Success || bad.Error == nil || bad.Error.Code != "bad_params" {
		t.Fatalf("resume_session with no path = %+v, want bad_params", bad)
	}

	send(t, clientIn, `{"id":"5","type":"get_state"}`)
	state := awaitResponse(t, records, "5")
	if state == nil || !state.Success || !strings.Contains(string(state.Data), first) {
		t.Fatalf("get_state after resume = %+v, want the resumed session reported", state)
	}
}

// TestServeDeleteSessions drives the removal round trip: one session of the
// picker goes, the open session is refused, and delete_all leaves it alone.
func TestServeDeleteSessions(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, nil)
	active := sessions.agent.Session().Handle()
	if _, err := sessions.agent.Session().AppendMessage(provider.Message{Role: provider.RoleUser, Content: "kept"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	picked := writeSessionFile(t, sessions.dbPath(), "gone")

	send(t, clientIn, fmt.Sprintf(`{"id":"1","type":"delete_session","params":{"path":%q}}`, picked))
	deleted := awaitResponse(t, records, "1")
	if deleted == nil || !deleted.Success || !strings.Contains(string(deleted.Data), picked) {
		t.Fatalf("delete_session response = %+v", deleted)
	}

	send(t, clientIn, `{"id":"2","type":"delete_session","params":{}}`)
	if noPath := awaitResponse(t, records, "2"); noPath == nil || noPath.Success || noPath.Error == nil || noPath.Error.Code != "bad_params" {
		t.Fatalf("delete_session with no path = %+v, want bad_params", noPath)
	}

	send(t, clientIn, fmt.Sprintf(`{"id":"3","type":"delete_session","params":{"path":%q}}`, active))
	if open := awaitResponse(t, records, "3"); open == nil || open.Success || open.Error == nil || open.Error.Code != "delete_session_failed" {
		t.Fatalf("delete_session of the open session = %+v, want it refused", open)
	}

	send(t, clientIn, `{"id":"4","type":"delete_all_sessions"}`)
	if all := awaitResponse(t, records, "4"); all == nil || !all.Success || !strings.Contains(string(all.Data), `"removed":0`) {
		t.Fatalf("delete_all_sessions response = %+v, want nothing removed", all)
	}

	send(t, clientIn, `{"id":"5","type":"list_sessions"}`)
	list := awaitResponse(t, records, "5")
	if list == nil || !list.Success || !strings.Contains(string(list.Data), active) || strings.Contains(string(list.Data), picked) {
		t.Fatalf("list_sessions after the removals = %+v, want the open session alone", list)
	}
}

// decoded is one protocol record from the server.
type decoded struct {
	Event    *protocol.Event
	Response *protocol.Response
}

// rotator is a SessionRotator that opens fresh files in the test directory, so
// a test can watch new_session move the agent to a new file.
type rotator struct {
	agent *core.Agent
	dir   string
	count int
}

func (r *rotator) dbPath() string {
	return filepath.Join(r.dir, "project.db")
}

// NewSession implements transport.SessionRotator.
func (r *rotator) NewSession() (string, error) {
	r.count++
	sess, err := session.New(r.dbPath(), session.KindMain)
	if err != nil {
		return "", err
	}
	previous, ok := r.agent.TrySetSession(sess)
	if !ok {
		_ = sess.Close()

		return "", errors.New("a turn is running")
	}
	if previous != nil {
		_ = previous.Close()
	}

	return sess.Handle(), nil
}

// ListSessions implements transport.SessionRotator: it reports the sessions of
// the test project database, so a test can pick one for resume_session.
func (r *rotator) ListSessions() ([]session.Summary, error) {
	return session.List(r.dbPath(), r.activeHandle())
}

// ListSessionsPage implements transport.SessionRotator.
func (r *rotator) ListSessionsPage(offset, limit int) ([]session.Summary, int, error) {
	return session.ListPage(r.dbPath(), r.activeHandle(), offset, limit)
}

// ResumeSession implements transport.SessionRotator: it moves the agent to an
// existing session.
func (r *rotator) ResumeSession(path string) (string, error) {
	canonical, err := session.Resolve(r.dbPath(), path)
	if err != nil {
		return "", err
	}
	sess, err := session.Open(canonical)
	if err != nil {
		return "", err
	}
	previous, ok := r.agent.TrySetSession(sess)
	if !ok {
		_ = sess.Close()

		return "", errors.New("a turn is running")
	}
	if previous != nil {
		_ = previous.Close()
	}

	return canonical, nil
}

// DeleteSession implements transport.SessionRotator: it removes one session of
// the test project database, the open one refused.
func (r *rotator) DeleteSession(path string) (string, error) {
	return session.Delete(r.dbPath(), path, r.activeHandle())
}

// DeleteSessions implements transport.SessionRotator: it removes every main
// session of the test database except the open one.
func (r *rotator) DeleteSessions() (int, error) {
	return session.DeleteAll(r.dbPath(), r.activeHandle())
}

// ForkSession implements transport.SessionRotator: it rewinds the open session
// to the entry, deleting the history after it.
func (r *rotator) ForkSession(entryID string) (int, error) {
	return r.agent.Session().TruncateTo(entryID)
}

// activeHandle is the session the agent writes to, which List marks as active.
func (r *rotator) activeHandle() string {
	if sess := r.agent.Session(); sess != nil {
		return sess.Handle()
	}

	return ""
}

// writeSessionFile creates one session with its first entry and returns its
// handle.
func writeSessionFile(t *testing.T, dbPath, text string) string {
	t.Helper()

	sess, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New(%s) error = %v", dbPath, err)
	}
	defer func() { _ = sess.Close() }()

	msg := provider.Message{Role: provider.RoleUser, Content: text}
	if _, err := sess.AppendMessage(msg); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	return sess.Handle()
}

func startServer(t *testing.T, turns []([]provider.Event)) (io.Writer, chan decoded, *rotator) {
	t.Helper()

	return startServerWith(t, turns, nil)
}

// startServerWith wires a server and lets the caller fill the optional
// dependencies, so a feature command can be driven with and without its feature.
func startServerWith(t *testing.T, turns []([]provider.Event), wire func(*transport.Deps)) (io.Writer, chan decoded, *rotator) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SYSTEM.md"), []byte("system"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	catalogPath := filepath.Join(dir, "models.json")
	catalogJSON := `{"default":"test-model","models":[{"id":"test-model","provider":"fake","contextWindow":4096,"maxOutput":128}]}`
	if err := os.WriteFile(catalogPath, []byte(catalogJSON), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	catalog, err := config.LoadCatalog(catalogPath)
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}
	model, ok := catalog.Default()
	if !ok {
		t.Fatal("catalog.Default() not found")
	}

	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.New() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	compiler := prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model})
	agent := core.New(core.Config{
		Model:    model,
		Provider: provider.NewFake(turns...),
		Session:  sess,
		Tools:    tools.NewRegistry(tools.NewBash(dir, "/bin/sh", 5*time.Second)),
		Compiler: compiler,
	})

	serverIn, clientToServer := io.Pipe()
	clientOut, serverToClient := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		_ = clientToServer.Close()
		_ = serverIn.Close()
		_ = serverToClient.Close()
		_ = clientOut.Close()
		<-served
	})

	sessions := &rotator{agent: agent, dir: dir}
	deps := transport.Deps{Agent: agent, Catalog: catalog, Sessions: sessions}
	if wire != nil {
		wire(&deps)
	}
	hub := transport.NewHub(ctx, agent.Events())
	server := transport.NewServer(deps, hub, serverIn, serverToClient)
	go func() {
		defer close(served)
		_ = server.Serve(ctx)
	}()

	records := make(chan decoded, 64)
	go func() {
		defer close(records)
		reader := protocol.NewReader(clientOut)
		for {
			record, err := reader.Read()
			if err != nil {
				return
			}
			var item decoded
			var event protocol.Event
			if json.Unmarshal(record, &event) == nil && event.Type != "" && event.Type != protocol.ResponseType {
				item.Event = &event
			}
			var response protocol.Response
			if json.Unmarshal(record, &response) == nil && response.Type == protocol.ResponseType {
				item.Response = &response
			}
			select {
			case records <- item:
			case <-ctx.Done():
				return
			}
		}
	}()

	return clientToServer, records, sessions
}

func send(t *testing.T, w io.Writer, line string) {
	t.Helper()

	if _, err := fmt.Fprintln(w, line); err != nil {
		t.Fatalf("send() error = %v", err)
	}
}
