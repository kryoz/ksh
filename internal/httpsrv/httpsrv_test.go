package httpsrv_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/httpsrv"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

const testToken = "0123456789abcdef"

// newServer wires an HTTP server over a real agent with a fake provider, so a
// command reaches the same dispatcher the stdio transport drives.
func newServer(t *testing.T, opts httpsrv.Options) (*httptest.Server, chan protocol.Event) {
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
	sess, err := session.Open(filepath.Join(dir, "session.jsonl"))
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	compiler := prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model})
	agent := core.New(core.Config{
		Model:    model,
		Provider: provider.NewFake(provider.TextTurn("hello", provider.Usage{})),
		Session:  sess,
		Tools:    tools.NewRegistry(),
		Compiler: compiler,
	})

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	events := make(chan protocol.Event, 16)
	hub := transport.NewHub(ctx, events)
	deps := transport.Deps{Agent: agent, Catalog: catalog}
	server := httpsrv.New(ctx, transport.NewDispatcher(deps), hub, opts)

	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	return httpServer, events
}

func post(t *testing.T, url, token, origin, host, body string) (int, protocol.Response) {
	t.Helper()

	req, err := http.NewRequest(http.MethodPost, url+"/command", strings.NewReader(body))
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	if token != "" {
		req.Header.Set("X-Ksh-Token", token)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	if host != "" {
		req.Host = host
	}

	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	var record protocol.Response
	if len(raw) > 0 && raw[0] == '{' {
		if err := json.Unmarshal(raw, &record); err != nil {
			t.Fatalf("Unmarshal(%s) error = %v", raw, err)
		}
	}

	return response.StatusCode, record
}

func TestGuard(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		token      string
		origin     string
		originSelf bool
		host       string
		anyHost    bool
		want       int
	}{
		{name: "token and loopback host", token: testToken, want: http.StatusOK},
		{name: "no token", want: http.StatusUnauthorized},
		{name: "wrong token", token: "nope", want: http.StatusUnauthorized},
		{name: "cross origin page", token: testToken, origin: "http://evil.example", want: http.StatusForbidden},
		{name: "same origin page", token: testToken, originSelf: true, want: http.StatusOK},
		{name: "rebound host", token: testToken, host: "evil.example", want: http.StatusMisdirectedRequest},
		{name: "any host bind accepts a rebound name", token: testToken, host: "evil.example", anyHost: true, want: http.StatusOK},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newServer(t, httpsrv.Options{Token: testToken, AnyHost: test.anyHost})
			origin := test.origin
			if test.originSelf {
				// A browser sends its own origin, port included.
				origin = server.URL
			}
			status, _ := post(t, server.URL, test.token, origin, test.host,
				`{"id":"1","type":"get_state"}`)
			if status != test.want {
				t.Fatalf("status = %d, want %d", status, test.want)
			}
		})
	}
}

func TestCommandRoundTrip(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	status, record := post(t, server.URL, testToken, "", "", `{"id":"7","type":"get_state"}`)

	if status != http.StatusOK {
		t.Fatalf("status = %d, want 200", status)
	}
	if !record.Success || record.ID != "7" || record.Command != protocol.CmdGetState {
		t.Fatalf("record = %+v, want a successful get_state answer", record)
	}
	var state core.State
	if err := json.Unmarshal(record.Data, &state); err != nil {
		t.Fatalf("state data = %s: %v", record.Data, err)
	}
	if state.Model != "test-model" {
		t.Fatalf("model = %q, want test-model", state.Model)
	}
}

func TestBashGate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		allowBash bool
		wantCode  string
	}{
		{name: "off by default", wantCode: "bash_disabled"},
		{name: "on by option", allowBash: true, wantCode: "no_bash"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			server, _ := newServer(t, httpsrv.Options{Token: testToken, AllowBash: test.allowBash})
			_, record := post(t, server.URL, testToken, "", "",
				`{"id":"1","type":"bash","params":{"command":"echo hi"}}`)

			if record.Success {
				t.Fatalf("record = %+v, want a refused bash command", record)
			}
			if record.Error == nil || record.Error.Code != test.wantCode {
				t.Fatalf("error = %+v, want code %s", record.Error, test.wantCode)
			}
		})
	}
}

// TestPromptOutlivesItsRequest is the whole point of the web transport: the
// command answer comes back at once, and the run keeps going after the request
// is done, reporting on the event stream. A run tied to the request context dies
// with the POST, and the client sees a prompt that never answers.
func TestPromptOutlivesItsRequest(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	_, record := post(t, server.URL, testToken, "", "",
		`{"id":"1","type":"prompt","params":{"message":"hi"}}`)
	if !record.Success {
		t.Fatalf("prompt record = %+v, want it accepted", record)
	}

	deadline := time.After(5 * time.Second)
	for {
		_, page := post(t, server.URL, testToken, "", "", `{"id":"2","type":"get_messages"}`)
		var snapshot protocol.MessagesPage
		if err := json.Unmarshal(page.Data, &snapshot); err != nil {
			t.Fatalf("get_messages data = %s: %v", page.Data, err)
		}
		if snapshot.Total >= 2 {
			return
		}

		select {
		case <-deadline:
			t.Fatalf("the run stopped with %d messages, want the answer the model wrote", snapshot.Total)
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func TestEventsStreamCarriesAgentEvents(t *testing.T) {
	t.Parallel()

	server, events := newServer(t, httpsrv.Options{Token: testToken})

	request, err := http.NewRequest(http.MethodGet, server.URL+"/events?token="+testToken, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request = request.WithContext(ctx)

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	if got := response.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/event-stream") {
		t.Fatalf("content type = %q, want an event stream", got)
	}

	// The stream is open, so the next agent event must reach it.
	go func() {
		events <- protocol.Event{Type: protocol.EventLog, Data: json.RawMessage(`{"level":"info","message":"from the agent"}`)}
	}()

	line := readSSE(t, response.Body, "event: log")
	if !strings.Contains(line, "from the agent") {
		t.Fatalf("data = %q, want the agent event", line)
	}
}

// readSSE reads stream records until one starts with the wanted event name and
// returns its data line.
func readSSE(t *testing.T, body io.Reader, want string) string {
	t.Helper()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		if scanner.Text() != want {
			continue
		}
		if !scanner.Scan() {
			break
		}
		return scanner.Text()
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("stream read: %v", err)
	}

	return ""
}

func TestIndexPageNeedsAToken(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})

	noToken, err := http.Get(server.URL + "/")
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	_ = noToken.Body.Close()
	if noToken.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", noToken.StatusCode)
	}

	withToken, err := http.Get(server.URL + "/?token=" + testToken)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = withToken.Body.Close() }()
	if withToken.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", withToken.StatusCode)
	}
	body, err := io.ReadAll(withToken.Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if !strings.Contains(string(body), "ksh") {
		t.Fatal("the page is not the ksh client")
	}
}

// TestPageShipsTheSessionPicker guards the session surface of the web client: the
// picker, the switch, the removal and the history read are all in the page the
// server ships, so a client that lists sessions also opens one and deletes one.
func TestPageShipsTheSessionPicker(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		"function showSessions(",
		"function sessionRow(",
		`command("resume_session"`,
		`command("delete_session"`,
		`command("delete_all_sessions"`,
		"function deleteAllSessions(",
		"function loadHistory(",
		"function startSession(",
		`case "resume": resumeSlash(args); break;`,
		`case "delete": deleteSlash(args); break;`,
		`case "delete-all": deleteAllSessions(); break;`,
		"function deleteSlash(",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestPageShipsHistoryPaging guards the walk up the history of the web client: a
// session longer than the window answers with its tail, and the page must offer
// the reader the messages above it instead of hiding them. The page above is
// drawn into a box of its own and put over the transcript, so a run that streams
// keeps what it has, and the scroll follows the height the page gained.
func TestPageShipsHistoryPaging(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	wants := []string{
		"function showMore(",
		"function loadMoreHistory(",
		"function drawMessages(messages, into)",
		"if (loadingMore || historyTop <= 0) return;",
		"if (gen !== historyGen) return;",
		"command(\"get_messages\", { offset: offset, limit: HISTORY_WINDOW })",
		"toolChip(call.id, call.name, call.args, strip(into))",
		"box.insertBefore(built, moreRow ? moreRow.nextSibling : box.firstChild);",
		"box.scrollTop = top + (box.scrollHeight - height);",
	}
	for _, want := range wants {
		if !strings.Contains(pg, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	// The todo dock reads the plan of the newest result of the history: a page
	// loaded above the window must not put an older plan back on the rail.
	if n := strings.Count(pg, "hydrateTodo(messages);"); n != 1 {
		t.Fatalf("the todo plan is read %d times, want once", n)
	}
}

// TestPageShipsTheProjectPicker guards the project surface of the web client: the
// picker, the walk into a directory, the way back up and the switch are all in the
// page the server ships, so a client that lists projects can also open one.
func TestPageShipsTheProjectPicker(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`<button id="projects">Project</button>`,
		"function showProjects(",
		"function projectRow(",
		"function upRow(",
		"function setProject(",
		`command("list_projects"`,
		`command("set_project"`,
		`case "project": (args ? setProject(args) : showProjects()); break;`,
		`$("projects").onclick = () => showProjects();`,
		"function showProject(",
		`button.appendChild(icon("folder"));`,
		"showProject(s.project);",
		"s.project,",
		`case "project_change":`,
		`"model_change", "project_change", "log"]`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestPageShipsTheSettingsSheet guards the settings surface of the web client: the
// system prompt preset, the reasoning effort and the language scan are in the sheet
// the Menu button opens, and the scan is no longer a button of the header.
func TestPageShipsTheSettingsSheet(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`<button id="menu" class="icon"`,
		"function showMenu(",
		"function pickRow(",
		"function templateRow(",
		"function effortRow(",
		"function detectRow(",
		`command("get_settings"`,
		`command("set_lang"`,
		`command("set_effort"`,
		`case "effort":`,
		`case "lang":`,
		`$("menu").onclick = showMenu;`,
		"Определить",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, `<button id="lang">`) {
		t.Fatal("the language scan belongs to the settings sheet, not to the header")
	}
}

// TestPageShipsTheLiveRunMarks guards how a running call reads on screen: a call
// that runs long breathes, and a turn of a child run opens the next row of calls
// without printing a word of its own over the chips.
func TestPageShipsTheLiveRunMarks(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		".chip.running.slow { animation: chipBreath",
		"function tickSlow(",
		"setInterval(tickSlow, 1000);",
		"runningSince()",
		`if (ev.kind === "turn") return;`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, `subLine(ev.kind === "turn"`) {
		t.Fatal("a turn of a child run must not print a line of its own")
	}
}

// TestPageShipsTheSheet guards the chrome of the page: the sheet is a list of
// variables a theme replaces, and the controls of the footer and of the modal are
// drawn marks, not the browser's own widgets.
func TestPageShipsTheSheet(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`html[data-theme="light"] {`,
		`localStorage.getItem("ksh.theme")`,
		"function cycleTheme(",
		`<button id="attach"`,
		`<button id="modalClose" title="close"`,
		`icon("close")`,
		`function showAttachCount(`,
		`<button id="modelsDefault"`,
		`command("set_model", { model: $("models").value, save: true })`,
		`if (currentModel) select.value = currentModel;`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}

	// The three marks of the draft ride the footer to the right of the box they
	// act on, and the header carries no rtk button: the optimizer is a slash
	// command. The model is picked by the select of the header, so the status
	// line names the project and the run, not the model a second time.
	input := strings.Index(page, `<textarea id="input"`)
	attach := strings.Index(page, `<button id="attach"`)
	stop := strings.Index(page, `<button id="abort"`)
	if input < 0 || attach < input || stop < attach {
		t.Fatal("the footer buttons must sit to the right of the input box, in order")
	}
	if strings.Contains(page, `<button id="rtk">`) {
		t.Fatal("rtk is a slash command, not a button of the header")
	}
	if strings.Contains(page, "s.model,") {
		t.Fatal("the model belongs to the select of the header, not to the status line")
	}
}

// TestPageShipsAttachmentRendering guards how a prompt attachment reaches the
// screen: the picture is drawn from its own bytes, and only a type the page names
// as an image is allowed into an element address.
func TestPageShipsAttachmentRendering(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		"function imageTags(",
		`if (!/^image\//.test(mime) || !data) {`,
		"imageTags(entry.body, images)",
		`imageTags(userBlock(draft), images)`,
		`const entry = block("user", "user", { ts: Date.now(), text: () => text });`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestPageShipsBlockHead guards the head of a transcript block: the time the
// message was made and the mark that copies it. A replayed block names its own
// time, so the head is not a clock the page invented at load.
func TestPageShipsBlockHead(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		"function blockHead(",
		"function clock(",
		"navigator.clipboard.writeText(text)",
		"{ ts: m.ts, text: () => m.content }",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestPageReplayDrawsNoEmptyBlock pins the rule the live run already keeps: an
// answer block opens on its first delta, so a replayed message that only carries
// tool calls gets the chips and no box. The box is for text.
func TestPageReplayDrawsNoEmptyBlock(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	const guard = `if (String(m.content || "").trim() || images.length) {`
	if !strings.Contains(page, guard) {
		t.Fatalf("the page replay is missing the empty-message guard %q", guard)
	}
}

// TestPageRendersAnswersAsData is the guard of the markdown renderer: model text
// becomes DOM nodes built out of text, so an answer that carries markup cannot
// script the client that shows it. A markup sink in the page is the hole this
// guard closes, and the renderer being shipped is the thing it guards.
func TestPageRendersAnswersAsData(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	tests := []struct {
		name     string
		fragment string
		want     bool
	}{
		{name: "markdown renderer is shipped", fragment: "function mdRender(", want: true},
		{name: "a closed answer is laid out", fragment: "mdRender(stream.body, stream.made.raw)", want: true},
		{name: "no innerHTML sink", fragment: "innerHTML", want: false},
		{name: "no outerHTML sink", fragment: "outerHTML", want: false},
		{name: "no injected markup", fragment: "insertAdjacentHTML", want: false},
		{name: "no document.write", fragment: "document.write", want: false},
		{name: "no eval", fragment: "eval(", want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := strings.Contains(page, test.fragment); got != test.want {
				t.Fatalf("the page contains %q = %v, want %v", test.fragment, got, test.want)
			}
		})
	}
}

// TestPageParsesTheTodoSummary guards the todo panel of the web client: the tool
// answers with a text summary, not JSON, so the page reads the plan out of that
// text on a live result and out of the history on a reload.
func TestPageParsesTheTodoSummary(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		"function carriesTodoPlan(",
		"function todoPlan(",
		"function todoRow(",
		"/^ {2}- \\[( |X)\\] (.+)$/",
		`if (data.name === "todo" && carriesTodoPlan(data.content)) setTodo(todoPlan(data.content));`,
		`if (m.role !== "tool" || m.name !== "todo" || !carriesTodoPlan(m.content)) continue;`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, "JSON.parse(content)") {
		t.Fatal("the todo plan is parsed as JSON: the tool writes a text summary")
	}
}

// TestPageShipsChipArgumentsAsText guards the face of a replayed call: the
// history hands the arguments as a decoded object while a live run hands them
// as text, and the face reads them as text. An object that reaches the face
// shows as its shape name, so the page turns it into text at the chip.
func TestPageShipsChipArgumentsAsText(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	const guard = `const argsText = typeof args === "string" ? args : (args ? JSON.stringify(args) : "");`
	if !strings.Contains(pg, guard) {
		t.Fatalf("the page is missing the chip arguments normalizer %q", guard)
	}
}

// TestPagePacksChildChips guards the chip row of a subagent block: the calls of
// consecutive turns stack into the open row and only the text of the child breaks
// it, so the row packs as tight as the strip of the main transcript.
func TestPagePacksChildChips(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	turn := strings.Index(pg, `if (ev.kind === "turn") return;`)
	brk := strings.Index(pg, "subRow(box, null);")
	if turn < 0 || brk < 0 {
		t.Fatal("the subagent block must break the chip row on the text of the child")
	}
	if turn > brk {
		t.Fatal("a turn of a child run must not close the chip row: only the text closes it")
	}
}

// TestPageShipsMentionCompletion guards the @ completion of the web client: the
// popup reads the project listing, the draft owns the keys while it is shut, and
// sending a draft closes it, so a submitted message never leaves rows on screen.
func TestPageShipsMentionCompletion(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	wants := []string{
		`<div id="mentions" role="listbox"`,
		"function mentionToken(",
		"function refreshMention(",
		"function rankMention(",
		"function applyMention(",
		"function mentionKey(",
		`command("list_files")`,
		// A prefix that reaches out of the project asks for that one directory, and
		// the way up is a row of its own.
		`command("list_files", { path: dir })`,
		"function mentionUp(",
		"label: \"..\"",
		`$("input").addEventListener("input", refreshMention);`,
		`if (mentionKey(e)) return;`,
		// The @ marks the path as a file: the pick writes it back, it does not eat it.
		"const value = MENTION_MARK + row.value;",
	}
	for _, want := range wants {
		if !strings.Contains(pg, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}

	// The popup is a window of the draft: a key the popup does not answer belongs
	// to the draft, and the arrow keys of the popup must not reach the submit.
	owner := strings.Index(pg, "if (mentionKey(e)) return;")
	send := strings.Index(pg, `if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); submit(); }`)
	if owner < 0 || send < 0 || owner > send {
		t.Fatal("the popup must take a key before the draft submits on enter")
	}

	// A listing that lands after a project switch names the files of the project
	// that is gone, so the answer is checked against the project it was asked for.
	if !strings.Contains(pg, "if (asked !== projectRoot)") {
		t.Fatal("the file listing must be dropped when the project changed under it")
	}
}

// page is the web client as the server ships it.
func page(t *testing.T, url string) string {
	t.Helper()

	response, err := http.Get(url + "/?token=" + testToken)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}

	return string(raw)
}
