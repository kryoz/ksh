package acp

import (
	"context"
	"encoding/json"
	"errors"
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

func TestToolKind(t *testing.T) {
	t.Parallel()

	tests := map[string]string{
		"read":             kindRead,
		"grep":             kindSearch,
		"find":             kindSearch,
		"recall":           kindSearch,
		"replace":          kindEdit,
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

	for _, name := range []string{"bash", "write", "replace", "replace_match", "insert", "undo_last_change"} {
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
		{name: "replace", args: `{"path":"internal/acp/server.go","text":"x"}`, root: "/proj",
			want: `{"toolCallId":"","title":"replace: internal/acp/server.go","kind":"edit","locations":[{"path":"/proj/internal/acp/server.go"}],"rawInput":{"path":"internal/acp/server.go","text":"x"}}`},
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

func TestTitleArgsCoverEveryGatedTool(t *testing.T) {
	t.Parallel()

	// Every gated tool has an argument its title is read from.
	for _, name := range []string{"bash", "write", "replace", "replace_match", "insert", "undo_last_change"} {
		key := titleArgs[0]
		if name != "bash" {
			key = "path"
		}
		call := describe(name, json.RawMessage(`{"`+key+`":"x"}`), "/proj")
		if call.Title == name {
			t.Fatalf("the title of %q reads no argument", name)
		}
	}
}
