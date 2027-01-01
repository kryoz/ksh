package acp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/tools"
)

// stubTool is a tool that records whether it ran.
type stubTool struct {
	name string
	ran  int
}

func (s *stubTool) Name() string        { return s.name }
func (s *stubTool) Description() string { return "stub " + s.name }
func (s *stubTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}

func (s *stubTool) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (tools.Result, error) {
	s.ran++

	return tools.Result{Content: "ran " + s.name}, nil
}

// fakeTransport is a client that never answers: the question ends with the
// turn, the way the server ends it on session/cancel.
type fakeTransport struct {
	entered chan struct{}
}

func (f *fakeTransport) requestPermission(ctx context.Context, name string, args json.RawMessage) (permissionOutcome, error) {
	close(f.entered)
	<-ctx.Done()

	return permissionOutcome{}, ctx.Err()
}

// scriptedTransport answers permission questions from a fixed list.
type scriptedTransport struct {
	outcomes []permissionOutcome
	asked    int
}

func (s *scriptedTransport) requestPermission(ctx context.Context, name string, args json.RawMessage) (permissionOutcome, error) {
	if s.asked >= len(s.outcomes) {
		return permissionOutcome{Outcome: outcomeCancelled}, nil
	}
	outcome := s.outcomes[s.asked]
	s.asked++

	return outcome, nil
}

func TestToolKind(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"read":             kindRead,
		"grep":             kindSearch,
		"find":             kindSearch,
		"recall":           kindSearch,
		"edit":             kindEdit,
		"replace_match":    kindEdit,
		"insert":           kindEdit,
		"write":            kindEdit,
		"undo_last_change": kindEdit,
		"bash":             kindExecute,
		"web_search":       kindFetch,
		"web_fetch":        kindFetch,
		"lsp_diagnostics":  kindOther,
		"todo":             kindOther,
		"research":         kindOther,
		"memory_propose":   kindOther,
		"mcp_server_tool":  kindOther,
	}
	for name, want := range tests {
		if got := toolKind(name); got != want {
			t.Fatalf("toolKind(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestIsGated(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"bash", "write", "edit", "replace_match", "insert", "undo_last_change"} {
		if !isGated(name) {
			t.Fatalf("isGated(%q) = false, want true", name)
		}
	}
	for _, name := range []string{"read", "grep", "find", "recall", "todo", "research", "web_fetch", "lsp_diagnostics"} {
		if isGated(name) {
			t.Fatalf("isGated(%q) = true, want false", name)
		}
	}
}

func TestDescribe(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		args string
		root string
		want string
	}{
		{name: "bash", args: `{"command":"go test ./... && go vet","timeout":60}`, root: "/proj",
			want: `{"toolCallId":"","title":"bash: go test ./... \u0026\u0026 go vet","kind":"execute","rawInput":{"command":"go test ./... \u0026\u0026 go vet","timeout":60}}`},
		{name: "edit", args: `{"path":"internal/acp/server.go","text":"x"}`, root: "/proj",
			want: `{"toolCallId":"","title":"edit: internal/acp/server.go","kind":"edit","locations":[{"path":"/proj/internal/acp/server.go"}],"rawInput":{"path":"internal/acp/server.go","text":"x"}}`},
		{name: "read", args: `{"path":"/etc/hosts"}`, root: "/proj",
			want: `{"toolCallId":"","title":"read: /etc/hosts","kind":"read","locations":[{"path":"/etc/hosts"}],"rawInput":{"path":"/etc/hosts"}}`},
		{name: "web_fetch", args: `{"url":"https://example.com","raw":true}`, root: "/proj",
			want: `{"toolCallId":"","title":"web_fetch: https://example.com","kind":"fetch","rawInput":{"url":"https://example.com","raw":true}}`},
		{name: "todo", args: `{"op":"init","items":["a"]}`, root: "/proj",
			want: `{"toolCallId":"","title":"todo","kind":"other","rawInput":{"op":"init","items":["a"]}}`},
		{name: "bash", args: `{"command":"` + repeat("x", titleLimit+20) + `"}`, root: "/proj",
			want: `{"toolCallId":"","title":"bash: ` + repeat("x", titleLimit) + `...","kind":"execute","rawInput":{"command":"` + repeat("x", titleLimit+20) + `"}}`},
	}
	for _, test := range tests {
		raw, err := json.Marshal(describe(test.name, json.RawMessage(test.args), test.root))
		if err != nil {
			t.Fatal(err)
		}
		if string(raw) != test.want {
			t.Fatalf("describe(%s) = %s\nwant              %s", test.name, raw, test.want)
		}
	}

	// Arguments that are not an object leave the bare name and no raw input.
	for _, args := range []string{`"text"`, `[1]`, `null`, `{`} {
		call := describe("bash", json.RawMessage(args), "/proj")
		if call.Title != "bash" || call.RawInput != nil || call.Locations != nil || call.Kind != kindExecute {
			t.Fatalf("describe(bash, %s) = %+v, want the bare name", args, call)
		}
	}
}

// titleLimit mirrors the limit of the tools package: the title of a call is cut
// to this many runes, so the test names the number rather than reaching into
// another package for an unexported constant.
const titleLimit = 120

func repeat(text string, n int) string {
	out := make([]byte, 0, n*len(text))
	for i := 0; i < n; i++ {
		out = append(out, text...)
	}

	return string(out)
}

// TestGateDecorateMutatingToolsOnly pins what the gate wraps.
func TestGateDecorateMutatingToolsOnly(t *testing.T) {
	t.Parallel()

	gate := NewGate()
	gated := gate.Decorate(&stubTool{name: "bash"})
	if _, ok := gated.(*gatedTool); !ok {
		t.Fatalf("Decorate(bash) = %T, want a gated tool", gated)
	}
	plain := &stubTool{name: "read"}
	if got := gate.Decorate(plain); got != tools.Tool(plain) {
		t.Fatalf("Decorate(read) = %T, want the tool itself", got)
	}
	// The wrapper is transparent in what the prefix carries.
	if gated.Name() != "bash" || gated.Description() != "stub bash" || string(gated.Schema()) != `{"type":"object"}` {
		t.Fatalf("the wrapper changed the tool: %q %q %s", gated.Name(), gated.Description(), gated.Schema())
	}
}

// TestGateWithoutClient pins the two ways a question ends without an answer:
// no client bound, and a turn cancelled under the question.
func TestGateWithoutClient(t *testing.T) {
	t.Parallel()

	gate := NewGate()
	tool := gate.Decorate(&stubTool{name: "write"}).(*gatedTool)
	result, err := tool.Execute(context.Background(), nil, nil)
	if err != nil || !result.IsError || result.Content != unboundResult || tool.tool.(*stubTool).ran != 0 {
		t.Fatalf("an unbound gate = %+v %v, want the unbound refusal", result, err)
	}

	entered := make(chan struct{})
	gate.bind(&fakeTransport{entered: entered})
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	result, err = tool.Execute(ctx, nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("a turn cancelled under the question = %+v %v, want the context error", result, err)
	}
}

// TestGateAlwaysDecisions pins the remembered answers: allow_always and
// reject_always answer the next call of the same tool without a question, and
// a new connection starts clean.
func TestGateAlwaysDecisions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		option  string
		wantRan int
	}{
		{name: "allow_always", option: optionAllowAlways, wantRan: 2},
		{name: "reject_always", option: optionRejectAlways, wantRan: 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gate := NewGate()
			transport := &scriptedTransport{outcomes: []permissionOutcome{{Outcome: outcomeSelected, OptionID: test.option}}}
			gate.bind(transport)
			base := &stubTool{name: "write"}
			tool := gate.Decorate(base).(*gatedTool)

			for i := 0; i < 2; i++ {
				result, err := tool.Execute(context.Background(), nil, nil)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if test.wantRan > 0 && result.IsError {
					t.Fatalf("Execute() = %+v, want it to run", result)
				}
				if test.wantRan == 0 && !result.IsError {
					t.Fatalf("Execute() = %+v, want the refusal", result)
				}
			}
			if base.ran != test.wantRan {
				t.Fatalf("tool ran %d times, want %d", base.ran, test.wantRan)
			}
			if transport.asked != 1 {
				t.Fatalf("asked %d times, want one question", transport.asked)
			}

			// A new connection asks again instead of inheriting the answer.
			gate.unbind()
			next := &scriptedTransport{outcomes: []permissionOutcome{{Outcome: outcomeSelected, OptionID: optionAllowOnce}}}
			gate.bind(next)
			if _, err := tool.Execute(context.Background(), nil, nil); err != nil {
				t.Fatalf("Execute() on a new connection error = %v", err)
			}
			if next.asked != 1 {
				t.Fatalf("a new connection asked %d times, want 1", next.asked)
			}
		})
	}
}
func TestGateDirectoryDecision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gate := NewGate()
	gate.SetRoot(t.TempDir())
	outside := t.TempDir()
	transport := &scriptedTransport{outcomes: []permissionOutcome{{Outcome: outcomeSelected, OptionID: optionAllowDirectory}}}
	gate.bind(transport)
	base := &stubTool{name: "write"}
	tool := gate.Decorate(base).(*gatedTool)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"`+outside+`/a.txt"}`), nil); err != nil {
		t.Fatalf("first call: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"`+outside+`/b.txt"}`), nil); err != nil {
		t.Fatalf("second call in the same directory: %v", err)
	}
	if base.ran != 2 {
		t.Fatalf("tool ran %d times, want both calls to run", base.ran)
	}
	if transport.asked != 1 {
		t.Fatalf("asked %d times, want one question for the whole directory", transport.asked)
	}
}

func TestGateBashReadOnlyAndPerCommandAlways(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	gate := NewGate()
	gate.SetRoot(t.TempDir())
	base := &stubTool{name: "bash"}
	tool := gate.Decorate(base).(*gatedTool)

	// A read-only git command runs with no client bound, like in the web gate.
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"command":"git status"}`), nil); err != nil {
		t.Fatalf("read-only bash: %v", err)
	}
	if base.ran != 1 {
		t.Fatalf("read-only bash ran %d times, want 1", base.ran)
	}

	// An always grant for one command does not whitelist another.
	transport := &scriptedTransport{outcomes: []permissionOutcome{
		{Outcome: outcomeSelected, OptionID: optionAllowAlways},
		{Outcome: outcomeSelected, OptionID: optionAllowOnce},
	}}
	gate.bind(transport)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"command":"ls"}`), nil); err != nil {
		t.Fatalf("ls: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"command":"ls"}`), nil); err != nil {
		t.Fatalf("ls again: %v", err)
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"command":"rm -rf /"}`), nil); err != nil {
		t.Fatalf("rm: %v", err)
	}
	if transport.asked != 2 {
		t.Fatalf("asked %d times, want the second command to ask again", transport.asked)
	}
}

func TestTitleArgsCoverEveryGatedTool(t *testing.T) {
	t.Parallel()

	// Every gated tool has an argument its title is read from.
	for _, name := range []string{"bash", "write", "edit", "replace_match", "insert", "undo_last_change"} {
		key := "command"
		if name != "bash" {
			key = "path"
		}
		call := describe(name, json.RawMessage(`{"`+key+`":"x"}`), "/proj")
		if call.Title == name {
			t.Fatalf("the title of %q reads no argument", name)
		}
	}
}

func TestGateAllowAllPersistsAcrossConnections(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	gate := NewGate()
	gate.SetRoot(root)
	transport := &scriptedTransport{outcomes: []permissionOutcome{{Outcome: outcomeSelected, OptionID: optionAllowAll}}}
	gate.bind(transport)

	base := &stubTool{name: "write"}
	tool := gate.Decorate(base).(*gatedTool)
	args := json.RawMessage(`{"path":"` + filepath.Join(root, "a.txt") + `"}`)
	for i := 0; i < 2; i++ {
		if _, err := tool.Execute(context.Background(), args, nil); err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if transport.asked != 1 {
		t.Fatalf("asked %d times, want allow_all to answer without asking again", transport.asked)
	}
	if base.ran != 2 {
		t.Fatalf("tool ran %d times, want both calls to run", base.ran)
	}

	configPath := filepath.Join(root, ".ksh", "config.json")
	if _, err := os.Stat(configPath); err != nil {
		t.Fatalf("the project config was not written: %v", err)
	}

	// A new connection loads the persisted decision from the project config.
	reopened := NewGate()
	reopened.SetRoot(root)
	if !reopened.allowAll {
		t.Fatal("a fresh gate did not load the persisted allow_all")
	}
	next := &stubTool{name: "write"}
	if _, err := reopened.Decorate(next).Execute(context.Background(), args, nil); err != nil {
		t.Fatalf("reopened gate: %v", err)
	}
	if next.ran != 1 {
		t.Fatalf("reopened gate ran the tool %d times, want 1", next.ran)
	}
}

func TestGateRejectDirectoryDecision(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	outside := t.TempDir()
	gate := NewGate()
	gate.SetRoot(t.TempDir())
	transport := &scriptedTransport{outcomes: []permissionOutcome{{Outcome: outcomeSelected, OptionID: optionRejectDirectory}}}
	gate.bind(transport)
	base := &stubTool{name: "write"}
	tool := gate.Decorate(base).(*gatedTool)

	args := json.RawMessage(`{"path":"` + outside + `/a.txt"}`)
	for i := 0; i < 2; i++ {
		result, err := tool.Execute(context.Background(), args, nil)
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if result.Content != rejectedResult || !result.IsError {
			t.Fatalf("call %d: result = %+v, want a refusal", i, result)
		}
	}
	if transport.asked != 1 {
		t.Fatalf("asked %d times, want one question for the whole directory", transport.asked)
	}
	if base.ran != 0 {
		t.Fatalf("tool ran %d times, want the directory rejection to block both", base.ran)
	}
}
