package child_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// TestRunBuildsAChildRequestOnTheParentPrefix is the acceptance test of the
// work role: the child system prompt is the parent's byte for byte, the role
// rides in the first user message, the tool schema is the parent's, the
// history is empty, and the pinned boundary is the system message.
func TestRunBuildsAChildRequestOnTheParentPrefix(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	turns := []([]provider.Event){
		provider.TextTurn("FINDINGS\na.txt:1", provider.Usage{PromptTokens: 40, CompletionTokens: 5}),
	}
	parent, fake := newParent(t, root, turns)
	runner := child.New(parent, child.TodoistRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "how is a.txt built?", "internal/tools", "short lines")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("provider calls = %d, want the child run only", len(calls))
	}
	run := calls[0]

	if want := parentSystem(t, parent); run.System != want {
		t.Fatalf("child system prompt differs from the parent's:\n%q\n%q", run.System, want)
	}
	if !strings.HasPrefix(run.Messages[0].Content, prompt.TodoistHead) {
		t.Fatal("the work role is not the first thing the child is told")
	}
	if !strings.Contains(run.Messages[0].Content, "how is a.txt built?") {
		t.Fatalf("goal missing from the first message: %q", run.Messages[0].Content)
	}
	if !strings.Contains(run.Messages[0].Content, "internal/tools") ||
		!strings.Contains(run.Messages[0].Content, "short lines") {
		t.Fatalf("scope and report form missing: %q", run.Messages[0].Content)
	}
	if len(run.Messages) != 1 {
		t.Fatalf("child history = %d messages, want the goal alone", len(run.Messages))
	}
	if !equalSpecs(run.Tools, parent.Tools().Specs()) {
		t.Fatalf("child tool schema differs from the parent's")
	}
	if run.PrefixMessages != 1 {
		t.Fatalf("PrefixMessages = %d, want the system message pinned", run.PrefixMessages)
	}

	if result.Mode != child.ModeFresh {
		t.Fatalf("Mode = %q, want %q", result.Mode, child.ModeFresh)
	}
	if result.Role != "todoist" {
		t.Fatalf("Role = %q, want todoist", result.Role)
	}
	if result.Report == "" || !strings.Contains(result.Report, "a.txt:1") {
		t.Fatalf("Report = %q", result.Report)
	}
	if result.Requests != 1 {
		t.Fatalf("Requests = %d, want 1", result.Requests)
	}
	if result.PromptTokens != 40 || result.CompletionTokens != 5 {
		t.Fatalf("tokens = %d/%d", result.PromptTokens, result.CompletionTokens)
	}
	if result.PrefixPinned {
		t.Fatal("PrefixPinned = true, want the fake provider to report no pin")
	}
	if !strings.Contains(result.PrefixReason, "fake") {
		t.Fatalf("PrefixReason = %q, want the reason in words", result.PrefixReason)
	}
}

// TestResearchRunOwnsItsContext is the acceptance test of the investigation
// role: the run reads its own system prompt instead of the parent's, is offered
// only the tools it may run, is told the goal without the role text repeated,
// and reports its own context rather than a missed shared pin.
func TestResearchRunOwnsItsContext(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	turns := []([]provider.Event){
		provider.TextTurn("FINDINGS\na.txt:1", provider.Usage{PromptTokens: 10, CompletionTokens: 5}),
	}
	parent, fake := newParent(t, root, turns)
	runner := child.New(parent, child.ResearchRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "how is a.txt built?", "root", "short lines")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("provider calls = %d, want the child run only", len(calls))
	}
	run := calls[0]

	if !strings.Contains(run.System, prompt.ResearchHead) {
		t.Fatal("the researcher role is not the system prompt of the run")
	}
	if strings.Contains(run.System, "project system prompt") {
		t.Fatal("the parent's system prompt rode into an own-context run")
	}
	if run.System == parentSystem(t, parent) {
		t.Fatal("child system prompt equals the parent's")
	}
	if !strings.HasPrefix(run.Messages[0].Content, "GOAL\n") {
		t.Fatalf("first message = %q, want the goal alone, without the role text", run.Messages[0].Content)
	}
	if !strings.Contains(run.Messages[0].Content, "how is a.txt built?") ||
		!strings.Contains(run.Messages[0].Content, "root") ||
		!strings.Contains(run.Messages[0].Content, "short lines") {
		t.Fatalf("goal, scope or report form missing: %q", run.Messages[0].Content)
	}

	want := map[string]bool{"read": true, "grep": true, "find": true, "memory_search": true, "memory_get": true}
	if len(run.Tools) != len(want) {
		t.Fatalf("child schema = %d tools, want the %d tools of the role", len(run.Tools), len(want))
	}
	for _, spec := range run.Tools {
		if !want[spec.Name] {
			t.Fatalf("child schema carries %q, want only the tools the role may run", spec.Name)
		}
	}

	if !result.OwnContext {
		t.Fatal("OwnContext = false, want the research role to report its own context")
	}
	if result.PrefixPinned {
		t.Fatal("PrefixPinned = true, want no shared boundary of an own-context run")
	}
	if !strings.Contains(result.PrefixReason, "own context") {
		t.Fatalf("PrefixReason = %q, want the own context stated in words", result.PrefixReason)
	}
}

// TestTodoistRunExecutesWork pins the difference of the work role: the write
// tool of a todoist run lands in the project, and the transcript goes to the
// role's own directory.
func TestTodoistRunExecutesWork(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	call := provider.ToolCall{
		ID:   "c1",
		Name: "write",
		Args: json.RawMessage(`{"path":"a.txt","content":"two\n"}`),
	}
	turns := []([]provider.Event){
		provider.ToolTurn("writing", call, provider.Usage{PromptTokens: 30, CompletionTokens: 4}),
		provider.TextTurn("CHANGES\na.txt: rewritten\nCHECKS\nnone\nGAPS\nnone", provider.Usage{}),
	}
	parent, fake := newParent(t, root, turns)
	runner := child.New(parent, child.TodoistRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "rewrite a.txt to say two", "Tasks", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	body, readErr := os.ReadFile(filepath.Join(root, "a.txt"))
	if readErr != nil {
		t.Fatalf("reading a.txt: %v", readErr)
	}
	if string(body) != "two\n" {
		t.Fatalf("a.txt = %q, want the edit of the child run", body)
	}
	if len(fake.Calls()) != 2 {
		t.Fatalf("provider calls = %d, want the edit turn and the report turn", len(fake.Calls()))
	}
	if !strings.Contains(result.Report, "CHANGES") {
		t.Fatalf("Report = %q, want the report headings", result.Report)
	}
	transcriptSess, err := session.Open(result.SessionPath)
	if err != nil {
		t.Fatalf("opening the child session: %v", err)
	}
	defer func() { _ = transcriptSess.Close() }()
	if transcriptSess.Kind() != "todoist" {
		t.Fatalf("child session kind = %q, want todoist", transcriptSess.Kind())
	}
}

// TestTodoistChildKeepsTheParentSchemaAndRefuses pins the schema rule for the
// work role: the todo list and the research tool stay in the schema and refuse
// to run.
func TestTodoistChildKeepsTheParentSchemaAndRefuses(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	todoCall := provider.ToolCall{
		ID:   "c1",
		Name: "todo",
		Args: json.RawMessage(`{"op":"done","task":"rewrite a.txt"}`),
	}
	turns := []([]provider.Event){
		provider.ToolTurn("trying the list", todoCall, provider.Usage{}),
		provider.TextTurn("CHANGES\nNo changes\nCHECKS\nnone\nGAPS\nthe list refused", provider.Usage{}),
	}
	parent, fake := newParent(t, root, turns)
	runner := child.New(parent, child.TodoistRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "rewrite a.txt to say two", "", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want the refusal turn and the report turn", len(calls))
	}
	if !equalSpecs(calls[0].Tools, parent.Tools().Specs()) {
		t.Fatalf("child tool schema differs from the parent's")
	}
	// The refusal is a tool result of the child transcript, not the report.
	transcriptSess, openErr := session.Open(result.SessionPath)
	if openErr != nil {
		t.Fatalf("opening the child session: %v", openErr)
	}
	defer func() { _ = transcriptSess.Close() }()
	var transcript strings.Builder
	for _, msg := range transcriptSess.Messages() {
		transcript.WriteString(msg.Content)
		transcript.WriteString("\n")
	}
	if !strings.Contains(transcript.String(), "E_PARENT_STATE") {
		t.Fatal("the todo refusal is missing from the child transcript")
	}
	if !strings.Contains(result.Report, "No changes") {
		t.Fatalf("Report = %q, want the run to finish after the refusal", result.Report)
	}
}

// TestRunKeepsTheParentSessionClean pins the boundary of the result: the
// transcript of the child lives in its own file, and the parent history is
// untouched.
func TestRunKeepsTheParentSessionClean(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	turns := []([]provider.Event){
		provider.TextTurn("report", provider.Usage{}),
	}
	parent, _ := newParent(t, root, turns)
	runner := child.New(parent, child.ResearchRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "goal", "", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if len(parent.Messages()) != 0 {
		t.Fatalf("parent messages = %+v, want the transcript kept out of it", parent.Messages())
	}
	childSess, openErr := session.Open(result.SessionPath)
	if openErr != nil {
		t.Fatalf("opening the child session %s: %v", result.SessionPath, openErr)
	}
	defer func() { _ = childSess.Close() }()
	if childSess.Kind() != "research" {
		t.Fatalf("child session kind = %q, want research", childSess.Kind())
	}
	if len(childSess.Branch()) == 0 {
		t.Fatal("the child session holds no entries")
	}
}

// TestWriteRefusesToExecute pins the limit of the investigation role: the tool
// stays in the schema, and the refusal is the tool result.
func TestWriteRefusesToExecute(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	call := provider.ToolCall{
		ID:   "c1",
		Name: "write",
		Args: json.RawMessage(`{"path":"a.txt","content":"overwritten\n"}`),
	}
	turns := []([]provider.Event){
		provider.ToolTurn("writing", call, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	}
	parent, _ := newParent(t, root, turns)
	runner := child.New(parent, child.ResearchRole(), testConfig(), testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "goal", "", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	body, readErr := os.ReadFile(filepath.Join(root, "a.txt"))
	if readErr != nil {
		t.Fatalf("reading a.txt: %v", readErr)
	}
	if string(body) != "one\n" {
		t.Fatalf("a.txt = %q, want the file untouched", body)
	}
	if !strings.Contains(result.Report, "done") {
		t.Fatalf("Report = %q, want the run to finish after the refusal", result.Report)
	}
}

// TestBudgetStopsTheRun pins the budget: the run stops on its limit and hands
// back what it collected, marked as partial.
func TestBudgetStopsTheRun(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	turns := []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{PromptTokens: 10}),
		provider.ToolTurn("reading again", call, provider.Usage{PromptTokens: 10}),
		provider.ToolTurn("and again", call, provider.Usage{PromptTokens: 10}),
	}
	parent, fake := newParent(t, root, turns)

	cfg := testConfig()
	cfg.BudgetRequests = 1
	runner := child.New(parent, child.ResearchRole(), cfg, testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "goal", "", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if !result.BudgetExhausted {
		t.Fatal("BudgetExhausted = false, want the run to report a spent budget")
	}
	if result.Requests != 1 {
		t.Fatalf("Requests = %d, want 1", result.Requests)
	}
	if len(fake.Calls()) != 1 {
		t.Fatalf("provider calls = %d, want the run to stop at its budget", len(fake.Calls()))
	}
}

// TestRunCancelsWithTheParent pins ctx: a parent that goes away kills the child.
// The run is parked on the provider gate, so the cancel lands mid-run instead of
// racing a sleep: the fake streams back-to-back, and a 20ms sleep wins the race
// on a slow box, leaving the run settled and Cancelled false.
func TestRunCancelsWithTheParent(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	turns := []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{}),
		provider.ToolTurn("reading again", call, provider.Usage{}),
	}
	parent, fake := newParent(t, root, turns)
	gate := make(chan struct{})
	fake.Gate = gate

	runner := child.New(parent, child.ResearchRole(), testConfig(), testOptions(root, parent), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var cancelled bool
	var report string
	done := make(chan struct{})
	go func() {
		result, _ := runner.Run(ctx, "goal", "", "")
		cancelled = result.Cancelled
		report = result.Report
		close(done)
	}()

	// The run is parked at the gate, so the cancel lands mid-run, not after it,
	// whatever the machine speed is.
	<-gate
	cancel()
	<-done
	<-done

	if !cancelled {
		t.Fatal("Cancelled = false, want the cancelled run to declare its report partial")
	}
	if report == "" {
		t.Fatal("Report is empty, want the run to say it produced no report")
	}
	if calls := len(fake.Calls()); calls > 1 {
		t.Fatalf("provider calls = %d, want the cancelled run to stop at its first", calls)
	}
}

// TestCloneModeIsNotOffered pins the declared boundary of the mode.
func TestCloneModeIsNotOffered(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	parent, _ := newParent(t, root, nil)

	cfg := testConfig()
	cfg.Mode = child.ModeClone
	runner := child.New(parent, child.ResearchRole(), cfg, testOptions(root, parent), nil)

	if _, err := runner.Run(context.Background(), "goal", "", ""); err == nil {
		t.Fatal("Run() accepted the clone mode, want an explicit refusal")
	}
}

// TestResearchRoleFileIsReplacedByAuthoredText pins the slot pattern: a
// RESEARCH.md replaces the built-in role whole.
func TestResearchRoleFileIsReplacedByAuthoredText(t *testing.T) {
	t.Parallel()

	global := t.TempDir()
	writeFile(t, global, "RESEARCH.md", "authored role")

	role, err := prompt.ResearchRole(global, "")
	if err != nil {
		t.Fatalf("ResearchRole() error = %v", err)
	}
	if role != "authored role" {
		t.Fatalf("role = %q, want the authored text", role)
	}

	fallback, err := prompt.ResearchRole(t.TempDir(), "")
	if err != nil {
		t.Fatalf("ResearchRole() error = %v", err)
	}
	if fallback != prompt.ResearchHead {
		t.Fatal("role = the authored text, want the built-in role without a file")
	}
}

// TestTodoistRoleFileIsReplacedByAuthoredText pins the same slot pattern for
// the work role.
func TestTodoistRoleFileIsReplacedByAuthoredText(t *testing.T) {
	t.Parallel()

	project := t.TempDir()
	writeFile(t, project, "TODOIST.md", "authored worker role")

	role, err := prompt.TodoistRole("", project)
	if err != nil {
		t.Fatalf("TodoistRole() error = %v", err)
	}
	if role != "authored worker role" {
		t.Fatalf("role = %q, want the authored text", role)
	}

	fallback, err := prompt.TodoistRole("", t.TempDir())
	if err != nil {
		t.Fatalf("TodoistRole() error = %v", err)
	}
	if fallback != prompt.TodoistHead {
		t.Fatal("role = the authored text, want the built-in role without a file")
	}
}

// TestRunCutsTheReport pins the report budget.
func TestRunCutsTheReport(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	long := strings.Repeat("line of report text\n", 40)
	turns := []([]provider.Event){
		provider.TextTurn(long, provider.Usage{}),
	}
	parent, _ := newParent(t, root, turns)

	cfg := testConfig()
	cfg.ReportMaxChars = 500
	runner := child.New(parent, child.ResearchRole(), cfg, testOptions(root, parent), nil)

	result, err := runner.Run(context.Background(), "goal", "", "")
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if !strings.Contains(result.Report, "[report cut to the configured limit]") {
		t.Fatalf("Report = %q, want the cut notice", result.Report)
	}
	// 500 is the clamp floor of the budget, so the cut lands there plus the notice.
	if len([]rune(result.Report)) > 560 {
		t.Fatalf("Report is %d runes, want it near the budget", len([]rune(result.Report)))
	}
}

// TestRunCompactsToolResults pins the compaction of a child run: its tool
// results go through the optimizer the parent handed over. The history of the
// run is the whole of its context, so one wide grep that enters it raw is paid
// for by every request the run makes after it.
func TestRunCompactsToolResults(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	writeFile(t, root, "a.txt", "one\n")

	call := provider.ToolCall{
		ID:   "c1",
		Name: "grep",
		Args: json.RawMessage(`{"pattern":"one"}`),
	}
	turns := []([]provider.Event){
		provider.ToolTurn("searching", call, provider.Usage{}),
		provider.TextTurn("FINDINGS\na.txt:1", provider.Usage{}),
	}
	parent, fake := newParent(t, root, turns)

	opts := testOptions(root, parent)
	optimizer := &stubOptimizer{}
	opts.Optimize = optimizer
	runner := child.New(parent, child.ResearchRole(), testConfig(), opts, nil)

	if _, err := runner.Run(context.Background(), "goal", "", ""); err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	if len(optimizer.seen) != 1 || optimizer.seen[0] != "grep" {
		t.Fatalf("optimizer saw %v, want the grep result of the run", optimizer.seen)
	}
	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want the search turn and the report turn", len(calls))
	}
	var result string
	for _, msg := range calls[1].Messages {
		if msg.Role == provider.RoleTool {
			result = msg.Content
		}
	}
	if !strings.Contains(result, "[compacted]") {
		t.Fatalf("tool result of the child = %q, want the compacted text", result)
	}
}

func testConfig() child.Config {
	cfg := child.DefaultConfig()
	cfg.Enabled = true

	return cfg
}

func testOptions(root string, parent *core.Agent) child.Options {
	return child.Options{
		Root: root,
	}
}

// newParent builds a parent agent with the tools a child run inherits, and
// the fake provider the child run replays its turns from.
// memorySourceStub is an empty project memory for the child tests: the search
// finds nothing, so a run that only needs the tool in its schema works.
type memorySourceStub struct{}

func (memorySourceStub) Search(context.Context, string, int) ([]tools.MemoryHit, error) {
	return nil, nil
}

func (memorySourceStub) Get(context.Context, string) (tools.MemoryRecord, error) {
	return tools.MemoryRecord{}, nil
}

func (memorySourceStub) Propose(context.Context, tools.MemoryProposal) ([]tools.MemoryViolation, error) {
	return nil, nil
}

func (memorySourceStub) Used(string) {}

func newParent(t *testing.T, root string, turns []([]provider.Event)) (*core.Agent, *provider.Fake) {
	t.Helper()

	writeFile(t, root, "SYSTEM.md", "project system prompt")

	sess, err := session.New(filepath.Join(t.TempDir(), "parent.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	compiler := prompt.New(prompt.Options{
		ProjectDir:   root,
		ContextFiles: []string{},
		Model:        model,
	})
	anchors := anchor.NewRegistry()
	registry := tools.NewRegistry(
		tools.NewRead(root, anchors),
		tools.NewGrep(root, "", anchors),
		tools.NewFind(root, ""),
		tools.NewWrite(root, anchors),
		tools.NewTodo(tools.NewTodoStore()),
		tools.NewBash(root, "", 0),
		tools.NewResearch(stubSource{}),
		tools.NewMemorySearch(memorySourceStub{}),
		tools.NewMemoryGet(memorySourceStub{}),
	)
	fake := provider.NewFake(turns...)

	return core.New(core.Config{
		Model:    model,
		Provider: fake,
		Session:  sess,
		Tools:    registry,
		Compiler: compiler,
	}), fake
}

// parentSystem compiles the system prompt the parent sends, which is what the
// child must match byte for byte.
func parentSystem(t *testing.T, parent *core.Agent) string {
	t.Helper()

	plan, err := parent.Compiler().Compile(parent.Tools().Specs(), nil, "")
	if err != nil {
		t.Fatalf("Compile() error = %v", err)
	}

	return plan.System
}

func equalSpecs(a, b []provider.ToolSpec) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name || a[i].Description != b[i].Description ||
			string(a[i].Parameters) != string(b[i].Parameters) {
			return false
		}
	}

	return true
}

// TestGuidanceHeaderNamesTheDoors pins the declaration to the callable
// surface: the header must name the door of every enabled role and stay silent
// about a role the run does not have.
func TestGuidanceHeaderNamesTheDoors(t *testing.T) {
	cases := []struct {
		name   string
		roles  []child.Role
		want   []string
		absent []string
	}{
		{
			name:   "research only",
			roles:  []child.Role{child.ResearchRole()},
			want:   []string{"research tool"},
			absent: []string{"todo tool"},
		},
		{
			name:   "todoist only",
			roles:  []child.Role{child.TodoistRole()},
			want:   []string{"run op of the todo tool"},
			absent: []string{"research tool"},
		},
		{
			name:  "both roles",
			roles: []child.Role{child.ResearchRole(), child.TodoistRole()},
			want: []string{
				"research tool",
				"run op of the todo tool",
				" and ",
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			header := child.GuidanceHeader(tc.roles...)
			for _, want := range tc.want {
				if !strings.Contains(header, want) {
					t.Fatalf("GuidanceHeader() = %q, want it to name %q", header, want)
				}
			}
			for _, absent := range tc.absent {
				if strings.Contains(header, absent) {
					t.Fatalf("GuidanceHeader() = %q, want no word about %q", header, absent)
				}
			}
		})
	}

	if header := child.GuidanceHeader(); header != "" {
		t.Fatalf("GuidanceHeader() with no role = %q, want the empty note", header)
	}
}

// stubSource stands in for the research tool of the parent, which the child must
// see in its schema and refuse to run.
type stubSource struct{}

func (stubSource) Run(ctx context.Context, req tools.RunRequest) (tools.RunReport, error) {
	return tools.RunReport{}, nil
}

// stubOptimizer records the tools whose results a run hands to compaction and
// answers with a marker, so a test reads the compacted text off the run's history.
type stubOptimizer struct {
	seen []string
}

func (o *stubOptimizer) Compact(tool string, args json.RawMessage, content string) string {
	o.seen = append(o.seen, tool)

	return "[compacted] " + content
}

func writeFile(t *testing.T, dir, name, text string) {
	t.Helper()

	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}
