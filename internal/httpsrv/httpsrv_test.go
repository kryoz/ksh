package httpsrv_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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

// tailTool is a bash tool that streams one line while it runs: the moving tail a
// long command publishes to the event streams, keyed by the command id.
type tailTool struct{ line string }

func (t tailTool) Name() string { return "bash" }

func (t tailTool) Description() string { return "run one command" }

func (t tailTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }

func (t tailTool) Execute(_ context.Context, _ json.RawMessage, emit func(string)) (tools.Result, error) {
	if emit != nil {
		emit(t.line)
	}

	return tools.Result{Content: "done"}, nil
}

// newServer wires an HTTP server over a real agent with a fake provider, so a
// command reaches the same dispatcher the stdio transport drives.
func newServer(t *testing.T, opts httpsrv.Options) (*httptest.Server, chan protocol.Event) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	proj, events := testProject(t, ctx, "test-model")
	router := transport.NewRouter(ctx, proj.Root, func(context.Context, string) (*transport.Project, error) {
		return nil, errors.New("no other project is open")
	})
	router.Seed(proj)

	return serve(t, ctx, router, opts), events
}

// newTwoProjectServer wires one HTTP server over two projects, so a command can
// be addressed to the one it names and the stream of one can be read beside the
// other. The second project is what the opener returns.
func newTwoProjectServer(t *testing.T, opts httpsrv.Options) (*httptest.Server, *transport.Project, chan protocol.Event) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	alpha, _ := testProject(t, ctx, "alpha-model")
	beta, betaEvents := testProject(t, ctx, "beta-model")
	router := transport.NewRouter(ctx, alpha.Root, func(_ context.Context, root string) (*transport.Project, error) {
		if root != beta.Root {
			return nil, errors.New("no such project: " + root)
		}

		return beta, nil
	})
	router.Seed(alpha)

	return serve(t, ctx, router, opts), beta, betaEvents
}

// newTwoProjectServerWithBash is the two-project server whose second project runs
// a bash command that streams a line: the tail of a long command, which the server
// broadcasts to every open stream of the process.
func newTwoProjectServerWithBash(t *testing.T, opts httpsrv.Options, line string) (*httptest.Server, *transport.Project) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	alpha, _ := testProject(t, ctx, "alpha-model")
	beta, _ := testProject(t, ctx, "beta-model", tailTool{line: line})
	router := transport.NewRouter(ctx, alpha.Root, func(_ context.Context, root string) (*transport.Project, error) {
		if root != beta.Root {
			return nil, errors.New("no such project: " + root)
		}

		return beta, nil
	})
	router.Seed(alpha)

	return serve(t, ctx, router, opts), beta
}

// testProject wires one project of a test server: an agent on a fake provider,
// the dispatcher of its app, and the channel its events arrive on. The extra
// tools join the registry the agent runs on.
func testProject(t *testing.T, ctx context.Context, modelID string, extra ...tools.Tool) (*transport.Project, chan protocol.Event) {
	t.Helper()

	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "SYSTEM.md"), []byte("system"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	catalogPath := filepath.Join(dir, "models.json")
	catalogJSON := `{"default":"` + modelID + `","models":[{"id":"` + modelID +
		`","provider":"fake","contextWindow":4096,"maxOutput":128}]}`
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
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	compiler := prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model})
	agent := core.New(core.Config{
		Model:    model,
		Provider: provider.NewFake(provider.TextTurn("hello", provider.Usage{})),
		Session:  sess,
		Tools:    tools.NewRegistry(extra...),
		Compiler: compiler,
	})

	events := make(chan protocol.Event, 16)

	return &transport.Project{
		Root:       dir,
		Dispatcher: transport.NewDispatcher(transport.Deps{Agent: agent, Catalog: catalog}),
		Hub:        transport.NewHub(ctx, events),
	}, events
}

// serve puts a router behind an HTTP test server.
func serve(t *testing.T, ctx context.Context, router *transport.Router, opts httpsrv.Options) *httptest.Server {
	t.Helper()

	httpServer := httptest.NewServer(httpsrv.New(ctx, router, opts).Handler())
	t.Cleanup(httpServer.Close)

	return httpServer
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

	line := readSSE(t, response.Body, protocol.EventLog)
	if !strings.Contains(line, "from the agent") {
		t.Fatalf("data = %q, want the agent event", line)
	}
}

// readSSE reads stream records until one carries the wanted event type and
// returns its data line. The stream names no SSE record: the type rides inside
// the payload, so that is where the read looks for it.
func readSSE(t *testing.T, body io.Reader, want string) string {
	t.Helper()

	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
	for scanner.Scan() {
		if strings.Contains(scanner.Text(), `"type":"`+want+`"`) {
			return scanner.Text()
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("stream read: %v", err)
	}

	return ""
}

// TestEventRecordsCarryNoSSEName guards the framing of the stream: a record names
// no SSE event and carries its type inside the payload, so a client that listens
// on the default channel sees every event. A named record needs a client that
// keeps a copy of the protocol event list, and a type the copy omits goes unseen:
// the header readout of the endpoint rates was lost exactly that way.
func TestEventRecordsCarryNoSSEName(t *testing.T) {
	t.Parallel()

	server, events := newServer(t, httpsrv.Options{Token: testToken})
	stream := openEvents(t, server.URL, "")
	defer func() { _ = stream.Body.Close() }()

	go func() {
		events <- protocol.Event{Type: protocol.EventSpeedReport,
			Data: json.RawMessage(`{"model":"fake","prefill_tok_s":1800,"decode_tok_s":41.5,"source":"live"}`)}
	}()

	line := firstEvent(t, stream.Body, protocol.EventSpeedReport, 5*time.Second)
	if !strings.HasPrefix(line, "data: ") {
		t.Fatalf("record = %q, want a data line with no SSE event name", line)
	}
	if !strings.Contains(line, `"prefill_tok_s":1800`) {
		t.Fatalf("data = %q, want the rates the endpoint reported", line)
	}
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
		`<button id="new" class="icon" title="new session"`,
		`<button id="sessions" class="icon" title="session history"`,
		`$("new").appendChild(icon("plus"));`,
		`$("sessions").appendChild(icon("history"));`,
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

// TestPageShipsTheStickyTail guards the scroll of the transcript while a run
// streams: the page follows the tail only while the reader stands on it, so a
// call, a log line or an answer that lands under a raised reader moves nothing.
// The reader's own acts, a prompt and a slash echo, still pull the page down.
func TestPageShipsTheStickyTail(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	wants := []string{
		"function atEdge(box)",
		"const stick = atBottom();",
		"if (stick) scrollDown();",
		"const pin = atEdge(box);",
		"if (pin) box.scrollTop = box.scrollHeight;",
		"  // The prompt is the reader's own act: it pulls the page to the tail from any height.\n  scrollDown();",
		"  // The echo is the reader's own act: it pulls the page to the tail from any height.\n  scrollDown();",
	}
	for _, want := range wants {
		if !strings.Contains(pg, want) {
			t.Fatalf("the page is missing %q", want)
		}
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
		`"Проекты в " + data.at`,
		`"project-search"`,
		"search.oninput = filter;",
		"function fuzzyScore(",
		"function fuzzyProjectScore(",
		"font-size: 15px; font-weight: 700;",
		"#modal .body [hidden] { display: none; }",
		"function upRow(",
		"function setProject(",
		"function branchMark(",
		`"branch: " + branch`,
		`command("set_project"`,
		"function forgetProject(",
		`command("forget_project"`,
		`case "project": (args ? setProject(args) : showProjects()); break;`,
		`$("projects").onclick = () => showProjects();`,
		"function showProject(",
		`button.appendChild(icon("folder"));`,
		// The name of the project is the part that clips: the branch the button ends
		// with keeps its room, so the checkout a window edits stays read.
		`const named = mk("span", "name");`,
		"#projects .name { min-width: 0; overflow: hidden; text-overflow: ellipsis; }",
		"flex: 0 0 auto; max-width: 14ch;",
		"showProject(s.project, s.branch);",
		`document.title = titleFor(name);`,
		`case "project_change":`,
		// The stream names no SSE record: the page listens on one channel and
		// keeps no copy of the protocol event list to fall out of step with.
		`source.onmessage = (event) => apply(JSON.parse(event.data));`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	// A row of the picker opens its project while a turn runs: the server opens the
	// picked directory beside the projects that work, so a turn of this window is no
	// reason to refuse the pick, and a disabled row is a click that answers nothing.
	// The session picker keeps its rows shut during a turn, so the row is read on the
	// project row alone.
	start := strings.Index(page, "function projectRow(")
	end := strings.Index(page, "function forgetProject(")
	if start < 0 || end <= start {
		t.Fatal("the project row must sit before the forget helper")
	}
	if strings.Contains(page[start:end], "disabled") {
		t.Fatal("a project row must stay openable while a turn runs")
	}
	// A project switch re-reads the rail: the system prompt pick and the style
	// mark are project config, so the switch must refresh them for the new root.
	start = strings.Index(page, "function setProject(")
	end = strings.Index(page, "function newWindowURL(")
	if start < 0 || end <= start {
		t.Fatal("setProject must sit before newWindowURL")
	}
	if !strings.Contains(page[start:end], "refreshRail();") {
		t.Fatal("setProject must refresh the rail for the new project")
	}
	if strings.Contains(page, "templateLoaded") || strings.Contains(page, "styleLoaded") {
		t.Fatal("the rail refresh must not be one-shot: a project switch needs a re-read")
	}
}

// TestPageAddressesItsProject guards the addressing a server that runs many
// projects needs from the browser side: every command names the project of the
// window, its event stream is opened for that project, the address keeps it
// across a reload, and a switch moves the window and nothing else.
func TestPageAddressesItsProject(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`const projectParam = new URLSearchParams(location.search).get("project") || "";`,
		"let projectRoot = projectParam;",
		"if (projectRoot) body.project = projectRoot;",
		`if (projectRoot) url += "&project=" + encodeURIComponent(projectRoot);`,
		"function keepProjectInUrl(",
		"keepProjectInUrl();",
		"listen();",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestPageShipsTheSettingsSheet guards the settings surface of the web
// client: the model pick and the effort pick live in the header block
// id="model", while the system prompt pick and the style toggle live in the rail.
func TestPageShipsTheSettingsSheet(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`<div id="model">`,
		`<select id="modelSelect" aria-label="model">`,
		`<select id="effortSelect" aria-label="reasoning effort">`,
		`<button id="modelSave"`,
		`id="style" class="icon"`,
		`id="langPick"`,
		"function fillModelSelect(",
		"function fillEffortSelect(",
		"function templateRow(",
		"function paintStyle(",
		"function refreshRail(",
		`command("get_settings"`,
		`command("list_models"`,
		`command("set_model"`,
		`command("set_lang"`,
		`command("set_style"`,
		`command("set_effort"`,
		`command("set_model", { model: $("modelSelect").value, save: true })`,
		`case "effort":`,
		`case "lang":`,
		`case "style":`,
		`$("modelSave").onclick`,
		`icon(currentStyle === "creative" ? "spark" : "stone")`,
		`$("style").onclick`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, "detect_lang") || strings.Contains(page, "detectRow") {
		t.Fatal("the language scan is gone from the page")
	}
	if strings.Contains(page, `id="menu"`) || strings.Contains(page, "showMenu") {
		t.Fatal("the settings sheet is gone: the picks live in the header block")
	}
	if strings.Contains(page, `<button id="lang">`) {
		t.Fatal("the language pick belongs to the rail, not to a header button")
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
		// The working mark is a line of the stream the page builds and rides at the
		// tail: the transcript is emptied when a session opens, and a node of the
		// markup would be emptied with it.
		"spinLine.className = \"spinline\";",
		"function spinMark(",
		"function rideTail(",
		"if (box.lastChild !== spinLine) box.appendChild(spinLine);",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	if strings.Contains(page, `subLine(ev.kind === "turn"`) {
		t.Fatal("a turn of a child run must not print a line of its own")
	}
	// The header carries no working mark of its own: the run is stated by the line
	// that rides the tail of the stream.
	if strings.Contains(page, `<span class="state spin"`) {
		t.Fatal("the working mark rides the stream, not the header readout")
	}
	// And the mark is built by the page, not shipped in the markup of the stream:
	// opening a session empties the transcript, and a node of the markup would be
	// emptied with it, leaving the run with no mark and the page with no element.
	if strings.Contains(page, `id="spin"`) {
		t.Fatal("the working mark must be built by the page: a node of the markup dies with the emptied transcript")
	}
}

// TestPageShipsTheSubagentCtx guards the header readout of a child run: the metric
// of the child's own request paints it, and the numbers of this window's request go
// back when the run ends, so a share of a finished run never stays on screen.
func TestPageShipsTheSubagentCtx(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		`if (ev.kind === "ctx") { if (live) showChildCtx(ev); return; }`,
		"function subFeed(box, chunk, live) {",
		"function showChildCtx(",
		"function parentCtx(",
		"function paintCtx(",
		"if (card.sub) parentCtx();",
		`if (type === "research") parentCtx();`,
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
	// A line of the child stream that paints the header is not a block of the run:
	// the ctx line leaves before the chip row is opened.
	ctx := strings.Index(page, `if (ev.kind === "ctx")`)
	call := strings.Index(page, `if (ev.kind === "call")`)
	if ctx < 0 || call < 0 || ctx > call {
		t.Fatal("the ctx line of a child run must be read before the calls are drawn")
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
		// The model is picked in the header block id="model": the select carries the
		// catalog of the open project and the mark beside it stores the pick as the
		// default of the global catalog.
		"function fillModelSelect(",
		`$("modelSave").appendChild(icon("check"));`,
		`command("set_model", { model: $("modelSelect").value, save: true })`,
		`if (currentModel) select.value = currentModel;`,
		// A mark of the modal head that carries no glyph reads as a label, so the
		// control that empties the session family is drawn like every other mark.
		`$("sessionsDeleteAll").appendChild(icon("trash"));`,
		// The layout of the reading page: the text stops at the measure and centres,
		// a narrow window stacks its rails, the draft box shows focus.
		"#transcript > * { max-width: var(--measure); margin-inline: auto; }",
		// A chip that carries a label takes the free width of the line: the row of a
		// run is justified, not a line of loose pills.
		".chip.labeled { flex: 1 1 auto; }",
		".chip.labeled .label { flex: 1 1 auto; max-width: none; }",
		"@media (max-width: 720px) {",
		"height: 100vh; height: 100dvh;",
		"#input:focus-visible { outline: 2px solid var(--accent); outline-offset: -2px; border-color: var(--accent); }",
		// The plan strip of a narrow window: the handle is a real button carrying the
		// aria state, the list hides behind it, and the strip sits over the transcript.
		`<button id="planToggle" type="button" aria-expanded="false" aria-controls="todo"`,
		"#dock.open #todo {",
		"order: -1; flex: 0 0 auto; min-width: 0; padding: 0;",
		"function paintPlanStrip(",
		// The header of a wide window is a rail on the left: the page is a grid of
		// rail and stream, and the header groups unfold from one bar into groups.
		`grid-template-areas: "nav rail main" "nav rail sfoot" "nav rail foot";`,
		`#splitRail { grid-area: rail; margin: 0; }`,
		`splitter("splitRail", "rail");`,
		`key: "ksh.rail-width"`,
		"header .brand, header .tools, header .readout { display: flex; }",
		`<div class="readout">`,
		// The session block of the rail is two lines: the bordered project field takes
		// the first one, the three session marks sit under it.
		"#projects { flex: 1 1 auto; max-width: 100%; min-width: 0; }",
		"header .brand-marks { display: flex; gap: 6px; }",
		// The session block stands off the tools under it by more than the rail gap.
		"margin: 8px 0 16px;",
		// A meta line is a note of the page: it rides the same column as the blocks
		// and pays for the rule a block carries, so its text starts on their level.
		".block.meta { color: var(--dim); font: 12px/1.5 var(--mono); background: none; border: none; padding: 0 10px 0 13px; }",
		// The rail starts the project at its edge and puts the agent's own marks -
		// the request and the sheet - on a line under the sheets of the window.
		"header .brand .dot { display: none; }",
		// The model pick shrinks inside the rail instead of sticking past it:
		// a long model id clips in the field and the tooltip carries it whole.
		"#model select { flex: 1 1 auto; min-width: 0; max-width: none; font: 12px/1.5 var(--mono); padding: 2px 6px; text-overflow: ellipsis; }",
		"header #model { width: 100%; }",
		`select.title = select.value || "";`,
		// The header groups are clamped to the rail: a flex item sized by its
		// content (a long model id, a project name) must not push past the
		// rail edge, the way the project field used to.
		"flex-direction: column; align-items: stretch; gap: 6px; min-width: 0; max-width: 100%;",
		"header .brand-title { display: flex; align-items: center; min-width: 0; max-width: 100%; }",
		"header .tools-main, header .tools-aux { display: flex; gap: 6px; }",
		`<span class="tools-aux">`,
		// Both voices of the transcript wash by a gradient, each in its own hue.
		".block.assistant { border-left-color: var(--ok); --tint: linear-gradient(90deg, var(--wash-answer), var(--wash-answer-soft)); }",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}

	// The first line of the rail is the session: the project title and the three
	// marks that act on the session share the brand group, in the order the rail
	// reads them - where it runs, a new one, the list, a second window.
	brand := strings.Index(page, `<div class="brand">`)
	if brand < 0 {
		t.Fatal("the rail has no session block")
	}
	title := strings.Index(page, `<button id="projects">`)
	fresh := strings.Index(page, `<button id="new"`)
	list := strings.Index(page, `<button id="sessions"`)
	window := strings.Index(page, `<button id="tab"`)
	brandEnd := brand + strings.Index(page[brand:], "</div>")
	if title < brand || fresh < title || list < fresh || window < list || window > brandEnd {
		t.Fatal("the project title and the session marks must share the brand line, in order")
	}

	// The tools are two lines as well: the sheets the window opens, and the marks
	// that look at the work - the changed files, the request and the theme - under
	// them.
	aux := strings.Index(page, `<span class="tools-aux">`)
	if aux < 0 {
		t.Fatal("the tools have no second line")
	}
	changed := strings.Index(page, `<button id="changedBtn"`)
	bug := strings.Index(page, `<button id="inspector"`)
	sheetMark := strings.Index(page, `<button id="theme"`)
	auxEnd := aux + strings.Index(page[aux:], "</span>")
	if changed < aux || bug < changed || sheetMark < bug || sheetMark > auxEnd {
		t.Fatal("the changed files, the request inspector and the theme must share the second tools line, in order")
	}

	// The three marks of the draft ride the footer to the right of the box they
	// act on, and the header carries no rtk button: the optimizer is a slash
	// command. The model is picked in the header block id="model", so the status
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
	// The model leads the readout on its own line, above the rates and the
	// context share: the status line names the run, the model block names the model.
	model := strings.Index(page, `<div id="model">`)
	ctx := strings.Index(page, `<span class="state" id="ctx"`)
	if model < 0 || ctx < 0 || model > ctx {
		t.Fatal("the model must ride its own readout line above the context share")
	}
	if strings.Contains(page, "s.model,") {
		t.Fatal("the model belongs to its own readout line, not to the status line")
	}
	// A voice of the transcript is a left rule and a wash, not a framed card: the
	// box around every block is the noise this sheet dropped, and a rule that
	// brings it back is the bug this guard closes.
	if strings.Contains(page, ".block { --tint: var(--panel)") {
		t.Fatal("a transcript block must not frame itself in a box: a voice is a left rule and a wash")
	}
	// A note of the page rides the reading column like the blocks it sits between:
	// a rule that hands it the edge of the window is the misalignment this guard
	// closes.
	if strings.Contains(page, ".block.meta { max-width: none") {
		t.Fatal("a meta line rides the reading column, not the edge of the window")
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
		"{ ts: m.ts, entryId: m.entry_id, text: () => m.content }",
		"function forkMark(",
		"fork_session",
		"if (atBottom()) loadHistory();",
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

// TestPageShipsTheInspectorPanel is the guard of the request inspector: the report
// is drawn as a panel of the dialog - a window gauge, the parts of the prompt, the
// signals - and its JSON never lands in the transcript, where it buried the
// conversation the reader was in the middle of.
func TestPageShipsTheInspectorPanel(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	tests := []struct {
		name     string
		fragment string
		want     bool
	}{
		{name: "the inspector draws a panel", fragment: "function showInspector()", want: true},
		{name: "the header mark opens it", fragment: `$("inspector").onclick = showInspector;`, want: true},
		{name: "the slash command opens it", fragment: `case "inspector": showInspector(); break;`, want: true},
		{name: "the window gauge is drawn", fragment: `mk("div", "insp-gauge"`, want: true},
		{name: "the raw report stays folded in the dialog", fragment: "function inspRaw(", want: true},
		{name: "no JSON dump into the transcript", fragment: `report("verdict " + r.data.verdict, JSON.stringify(r.data.report`, want: false},
		{name: "the tools panel lists the whole catalog", fragment: "function toolRow(", want: true},
		{name: "a tool row opens its description", fragment: "insp-desc", want: true},
		{name: "a layer row opens its text", fragment: "function layerRow(", want: true},
		{name: "the layer text sits under the row", fragment: "insp-layer-text", want: true},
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
		// A row is labelled by the typed directory and never by a counted cut of it:
		// the first character of a path is the mark the draft has not typed yet.
		"label: mentionLabel(row.path, dir),",
		"return dir && path.startsWith(dir) ? path.slice(dir.length) : path;",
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

// TestPageShipsTheWindowGuard guards what a window owes the user around a run: the
// state of the agent rides the colored disc of the tab, a run that ends in a
// background tab makes that disc blink until the reader returns, closing the tab of
// a running agent goes through the leave dialog of the browser, and one control
// opens a second window that picks a project of its own.
func TestPageShipsTheWindowGuard(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	pg := page(t, server.URL)

	wants := []string{
		// The title of the window names the project and nothing else.
		"function titleFor(",
		"document.title = titleFor(name);",
		// The state of the agent rides the disc of the tab in color, and the disc is
		// an inline SVG: the page ships no image file and asks the server for none.
		`<link rel="icon" id="favicon" href="data:image/svg+xml,`,
		"%238b94a3",
		"function paintFavicon(",
		`$("favicon").href = "data:image/svg+xml," + encodeURIComponent(`,
		"paintFavicon();",
		// A run that ends while the tab is in the background leaves the disc of the
		// tab blinking until the reader comes back; the reader arriving ends the blink.
		"function markUnseen(",
		"function clearUnseen(",
		"if (document.hidden) markUnseen();",
		`document.addEventListener("visibilitychange"`,
		"if (!document.hidden) clearUnseen();",
		`const TAB_HUE = { work: "#9ece6a", rest: "#8b94a3", news: "#e0af68" };`,
		// A new window is opened as a new agent: the address carries the mark that
		// sends the new window to the project picker, so it does not land as a second
		// pair of eyes on the session of the window that opened it.
		`<button id="tab"`,
		`$("tab").onclick = () => window.open(newWindowURL(), "_blank");`,
		"function newWindowURL(",
		`url.searchParams.set("new", "1");`,
		"function startNewWindow(",
		"if (newWindowParam) startNewWindow();",
	}
	for _, want := range wants {
		if !strings.Contains(pg, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}

	// The leave guard speaks only while a turn runs: a window whose agent rests
	// closes without a question.
	guard := strings.Index(pg, `window.addEventListener("beforeunload"`)
	idle := strings.Index(pg, "if (!running) return;")
	if guard < 0 || idle < guard {
		t.Fatal("the leave guard must return while the agent is idle")
	}

	// The disc is painted from the sheet of the running theme, so the tab and the
	// dot of the header carry the same hue.
	if !strings.Contains(pg, `getPropertyValue(running ? "--ok" : (news ? "--warn" : "--dim"))`) {
		t.Fatal("the tab disc must take its hue from the sheet of the theme")
	}

	// One indicator, not two: the state of the run is the color of the tab disc, so
	// the title keeps the name of the project alone.
	if strings.Contains(pg, "TITLE_WORK") || strings.Contains(pg, `\u25cf`) {
		t.Fatal("the window title must not carry a second mark of the run")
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

// TestCommandsCarryTheirProject covers the addressing of a server that runs many
// projects: a command that names one is answered by that project's agent, and a
// command that names none is answered by the project the server started on.
func TestCommandsCarryTheirProject(t *testing.T) {
	t.Parallel()

	server, beta, _ := newTwoProjectServer(t, httpsrv.Options{Token: testToken})

	tests := []struct {
		name string
		body string
		want string
	}{
		{name: "no field is the project the server started on", body: `{"id":"1","type":"get_state"}`, want: "alpha-model"},
		{name: "the named project answers for itself", body: `{"id":"1","type":"get_state","project":"` + beta.Root + `"}`, want: "beta-model"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status, record := post(t, server.URL, testToken, "", "", test.body)
			if status != http.StatusOK {
				t.Fatalf("status = %d, want 200", status)
			}
			if !record.Success {
				t.Fatalf("record = %+v, want a successful get_state answer", record)
			}
			var state core.State
			if err := json.Unmarshal(record.Data, &state); err != nil {
				t.Fatalf("state data = %s: %v", record.Data, err)
			}
			if state.Model != test.want {
				t.Fatalf("model = %q, want the catalog of %s", state.Model, test.want)
			}
		})
	}
}

// TestEventsStreamCarriesItsProject covers the event side of the addressing: a
// stream opened for one project speaks for it alone, and every record it carries
// names that project, so a client that reads two streams of two projects never
// mixes them.
func TestEventsStreamCarriesItsProject(t *testing.T) {
	t.Parallel()

	server, beta, betaEvents := newTwoProjectServer(t, httpsrv.Options{Token: testToken})

	request, err := http.NewRequest(http.MethodGet,
		server.URL+"/events?token="+testToken+"&project="+url.QueryEscape(beta.Root), nil)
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

	go func() {
		betaEvents <- protocol.Event{Type: protocol.EventLog, Data: json.RawMessage(`{"level":"info","message":"from beta"}`)}
	}()

	line := readSSE(t, response.Body, protocol.EventLog)
	if !strings.Contains(line, `"project":"`+beta.Root+`"`) {
		t.Fatalf("data = %q, want the event stamped with the project of the stream", line)
	}
}

// TestProjectOpenedByACommandKeepsStreaming covers the life of a project a command
// opened: the request that named the project ends, and the event fan-out of that
// project must outlive it, or a window that opens later reads a stream of a
// project nobody is broadcasting on.
func TestProjectOpenedByACommandKeepsStreaming(t *testing.T) {
	t.Parallel()

	server, beta, betaEvents := newTwoProjectServer(t, httpsrv.Options{Token: testToken})

	// The command that names beta opens it, and its request is over.
	status, record := post(t, server.URL, testToken, "", "",
		`{"id":"1","type":"get_state","project":"`+beta.Root+`"}`)
	if status != http.StatusOK || !record.Success {
		t.Fatalf("status = %d, record = %+v, want the opened project to answer", status, record)
	}

	request, err := http.NewRequest(http.MethodGet,
		server.URL+"/events?token="+testToken+"&project="+url.QueryEscape(beta.Root), nil)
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

	go func() {
		betaEvents <- protocol.Event{Type: protocol.EventLog, Data: json.RawMessage(`{"level":"info","message":"after the opening request"}`)}
	}()

	line := readSSE(t, response.Body, protocol.EventLog)
	if !strings.Contains(line, "after the opening request") {
		t.Fatalf("data = %q, want the event of a project whose opening request is over", line)
	}
}

// TestCommandEventsStayOnTheirProject covers the tail a long command streams: the
// queue that carries it is one for the whole process, so a window must read it only
// for the project the command ran on, and the record must name that project.
func TestCommandEventsStayOnTheirProject(t *testing.T) {
	t.Parallel()

	server, beta := newTwoProjectServerWithBash(t, httpsrv.Options{Token: testToken, AllowBash: true}, "from the beta run")

	neighbour := openEvents(t, server.URL, "")
	own := openEvents(t, server.URL, beta.Root)

	status, record := post(t, server.URL, testToken, "", "",
		`{"id":"w1","type":"bash","params":{"command":"sleep 1"},"project":"`+beta.Root+`"}`)
	if status != http.StatusOK || !record.Success {
		t.Fatalf("status = %d, record = %+v, want the bash command to run", status, record)
	}

	line := firstEvent(t, own.Body, protocol.EventToolUpdate, 5*time.Second)
	if !strings.Contains(line, "from the beta run") {
		t.Fatalf("data = %q, want the tail of the command that ran", line)
	}
	if !strings.Contains(line, `"project":"`+beta.Root+`"`) {
		t.Fatalf("data = %q, want the record stamped with the project that ran the command", line)
	}
	if leaked := firstEvent(t, neighbour.Body, protocol.EventToolUpdate, time.Second); leaked != "" {
		t.Fatalf("the stream of a project that ran nothing read %q", leaked)
	}
}

// openEvents opens the event stream of one project; an empty root names the project
// the server started on.
func openEvents(t *testing.T, base, project string) *http.Response {
	t.Helper()

	target := base + "/events?token=" + testToken
	if project != "" {
		target += "&project=" + url.QueryEscape(project)
	}

	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	request = request.WithContext(ctx)

	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("Do() error = %v", err)
	}
	t.Cleanup(func() { _ = response.Body.Close() })

	return response
}

// firstEvent reads the data line of the first record of the wanted event type,
// answering an empty string when the stream stays silent for the whole window.
func firstEvent(t *testing.T, body io.Reader, want string, window time.Duration) string {
	t.Helper()

	found := make(chan string, 1)
	go func() {
		scanner := bufio.NewScanner(body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)
		for scanner.Scan() {
			if !strings.Contains(scanner.Text(), `"type":"`+want+`"`) {
				continue
			}
			found <- scanner.Text()

			return
		}
		found <- ""
	}()

	select {
	case data := <-found:
		return data
	case <-time.After(window):
		return ""
	}
}
