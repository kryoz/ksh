package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/tools"
)

// fakeServer is the compiled stub MCP server, built once per package run.
var fakeServer string

// TestMain builds the stub server before the tests need it.
func TestMain(m *testing.M) {
	binary := filepath.Join(os.TempDir(), fmt.Sprintf("ksh-fakemcp-%d", os.Getpid()))
	build := exec.Command("go", "build", "-o", binary, "./testdata/fakemcp")
	if out, err := build.CombinedOutput(); err != nil {
		_, _ = fmt.Fprintf(os.Stderr, "building the stub MCP server: %v\n%s\n", err, out)
		os.Exit(1)
	}
	fakeServer = binary

	code := m.Run()
	_ = os.Remove(binary)
	os.Exit(code)
}

// fakeConfig is the configuration of one stub server with the given environment.
func fakeConfig(env map[string]string) Config {
	cfg := DefaultConfig()
	cfg.Servers = map[string]ServerDef{
		"fake": {Name: "fake", Command: fakeServer, Env: env},
	}

	return cfg
}

// startManager starts a manager for one server and stops it with the test.
func startManager(t *testing.T, cfg Config) *Manager {
	t.Helper()

	mgr := NewManager(t.TempDir(), cfg)
	t.Cleanup(func() { _ = mgr.Close() })
	mgr.Start(context.Background())

	return mgr
}

// stubTool occupies a registry name so the collision rule can be tested.
type stubTool struct{ name string }

func (s stubTool) Name() string            { return s.name }
func (s stubTool) Description() string     { return "stub" }
func (s stubTool) Schema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (s stubTool) Execute(context.Context, json.RawMessage, func(string)) (tools.Result, error) {
	return tools.Result{}, nil
}

func TestManagerStartsServersAndCallsTools(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		env    map[string]string
		mutate func(*Config)
		check  func(t *testing.T, mgr *Manager, registry *tools.Registry)
	}{
		{
			name: "the reported tools are prefixed and callable",
			check: func(t *testing.T, _ *Manager, registry *tools.Registry) {
				want := []string{"fake_boom", "fake_echo", "fake_picture", "fake_wide"}
				if got := registry.Names(); strings.Join(got, ",") != strings.Join(want, ",") {
					t.Fatalf("registry names = %v, want %v", got, want)
				}

				tool, ok := registry.Get("fake_echo")
				if !ok {
					t.Fatal("registry has no fake_echo tool")
				}
				result, err := tool.Execute(context.Background(), json.RawMessage(`{"text":"hi"}`), nil)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if result.Content != "hi" || result.IsError {
					t.Fatalf("Execute() = %+v, want the text echoed back", result)
				}
			},
		},
		{
			name: "a tool failure is a tool result",
			check: func(t *testing.T, _ *Manager, registry *tools.Registry) {
				tool, _ := registry.Get("fake_boom")
				result, err := tool.Execute(context.Background(), json.RawMessage(`{}`), nil)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if !result.IsError || !strings.Contains(result.Content, "read-only") {
					t.Fatalf("Execute() = %+v, want an error result with the server text", result)
				}
			},
		},
		{
			name: "an image block becomes an attachment",
			check: func(t *testing.T, _ *Manager, registry *tools.Registry) {
				tool, _ := registry.Get("fake_picture")
				result, err := tool.Execute(context.Background(), json.RawMessage(`{}`), nil)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if len(result.Images) != 1 || result.Images[0].MIME != "image/png" {
					t.Fatalf("Execute() images = %+v, want one png", result.Images)
				}
				if result.Content != "one pixel" {
					t.Fatalf("Execute() content = %q, want the text block", result.Content)
				}
			},
		},
		{
			name:   "a large result is cut to the configured bound",
			mutate: func(c *Config) { c.MaxResultBytes = 100 },
			check: func(t *testing.T, _ *Manager, registry *tools.Registry) {
				tool, _ := registry.Get("fake_wide")
				result, err := tool.Execute(context.Background(), json.RawMessage(`{}`), nil)
				if err != nil {
					t.Fatalf("Execute() error = %v", err)
				}
				if !strings.Contains(result.Content, "[truncated: 100 of 5000 bytes]") {
					t.Fatalf("Execute() content = %q, want a truncation notice", result.Content)
				}
			},
		},
		{
			name: "a paginated tool list is followed to the end",
			env:  map[string]string{"FAKE_MCP_PAGINATE": "1"},
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				if len(mgr.Tools()) != 4 {
					t.Fatalf("manager tools = %d, want the two pages joined", len(mgr.Tools()))
				}
			},
		},
		{
			name: "a server request does not stall the client",
			env:  map[string]string{"FAKE_MCP_ROOTS": "1"},
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				if len(mgr.Tools()) != 4 {
					t.Fatalf("manager tools = %d, want the list read after the server asked for roots", len(mgr.Tools()))
				}
			},
		},
		{
			name:   "the allowlist narrows the tools the model sees",
			mutate: func(c *Config) { c.Servers["fake"] = withAllowlist(c.Servers["fake"], "echo") },
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				if got := mgr.Tools(); len(got) != 1 || got[0].Name() != "fake_echo" {
					t.Fatalf("manager tools = %v, want only fake_echo", names(got))
				}
			},
		},
		{
			name:   "a gate that fails keeps the server out of the session",
			mutate: func(c *Config) { c.Servers["fake"] = withGate(c.Servers["fake"], "false") },
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				if len(mgr.Tools()) != 0 {
					t.Fatalf("manager tools = %d, want the server skipped", len(mgr.Tools()))
				}
				report := strings.Join(mgr.Report(), "\n")
				if !strings.Contains(report, "skipped") || !strings.Contains(report, "gate") {
					t.Fatalf("report = %q, want the gate reason", report)
				}
			},
		},
		{
			name:   "a command that is not in PATH is reported",
			mutate: func(c *Config) { c.Servers["fake"] = ServerDef{Name: "fake", Command: "ksh-no-such-mcp-server"} },
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				if !strings.Contains(strings.Join(mgr.Report(), "\n"), "is not in PATH") {
					t.Fatalf("report = %q, want the PATH reason", mgr.Report())
				}
			},
		},
		{
			name: "a server that refuses the handshake is reported with its own words",
			env:  map[string]string{"FAKE_MCP_FAIL": "no token"},
			check: func(t *testing.T, mgr *Manager, _ *tools.Registry) {
				report := strings.Join(mgr.Report(), "\n")
				if !strings.Contains(report, "initialize") || !strings.Contains(report, "no token") {
					t.Fatalf("report = %q, want the handshake failure and the server stderr", report)
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg := fakeConfig(tc.env)
			if tc.mutate != nil {
				tc.mutate(&cfg)
			}

			mgr := startManager(t, cfg)
			registry := tools.NewRegistry()
			mgr.Register(registry)
			tc.check(t, mgr, registry)
		})
	}
}

func TestRegisterRefusesNamesTheHarnessOwns(t *testing.T) {
	t.Parallel()

	mgr := startManager(t, fakeConfig(nil))
	registry := tools.NewRegistry(stubTool{name: "fake_echo"})

	skipped := mgr.Register(registry)
	if len(skipped) != 1 || !strings.Contains(skipped[0], "fake_echo") {
		t.Fatalf("Register() skipped = %v, want fake_echo refused", skipped)
	}
	if _, ok := registry.Get("fake_boom"); !ok {
		t.Fatal("Register() dropped the tools it could add")
	}
}

func TestNoteNamesStartedServersOnly(t *testing.T) {
	t.Parallel()

	empty := NewManager(t.TempDir(), DefaultConfig())
	if empty.Note() != "" {
		t.Fatalf("Note() = %q, want nothing without servers", empty.Note())
	}

	mgr := startManager(t, fakeConfig(nil))
	note := mgr.Note()
	if !strings.Contains(note, "fakemcp") && !strings.Contains(note, "fake") {
		t.Fatalf("Note() = %q, want the server named", note)
	}
}

func withAllowlist(def ServerDef, tools ...string) ServerDef {
	def.Tools = tools

	return def
}

func withGate(def ServerDef, command ...string) ServerDef {
	def.Gate = command

	return def
}

func names(items []*Tool) []string {
	out := make([]string, 0, len(items))
	for _, item := range items {
		out = append(out, item.Name())
	}

	return out
}

func TestPrefixed(t *testing.T) {
	t.Parallel()

	cases := []struct {
		server, tool, want string
	}{
		{server: "pg", tool: "query", want: "pg_query"},
		{server: "prom", tool: "query_range", want: "prom_query_range"},
		{server: "my server", tool: "run now", want: "my_server_run_now"},
		{server: "a.b", tool: "c/d", want: "a_b_c_d"},
	}

	for _, tc := range cases {
		if got := prefixed(tc.server, tc.tool); got != tc.want {
			t.Errorf("prefixed(%q, %q) = %q, want %q", tc.server, tc.tool, got, tc.want)
		}
	}
}

func TestCanonicalSchema(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		in   string
		want string
	}{
		{
			name: "a missing schema asks for an object",
			in:   "",
			want: `{"type":"object"}`,
		},
		{
			name: "keys are sorted by the encoder",
			in:   `{"zebra":1,"type":"string","alpha":2}`,
			want: `{"alpha":2,"type":"string","zebra":1}`,
		},
		{
			name: "required is sorted",
			in:   `{"type":"object","required":["z","a"]}`,
			want: `{"required":["a","z"],"type":"object"}`,
		},
		{
			name: "no type means an object",
			in:   `{"properties":{}}`,
			want: `{"properties":{},"type":"object"}`,
		},
		{
			name: "a broken schema degrades to a permissive object",
			in:   `not json`,
			want: `{"type":"object"}`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := string(canonicalSchema(json.RawMessage(tc.in)))
			if got != tc.want {
				t.Fatalf("canonicalSchema(%q) = %s, want %s", tc.in, got, tc.want)
			}
		})
	}
}

func TestRenderResult(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		res      callResult
		maxBytes int
		want     string
		isError  bool
		images   int
	}{
		{
			name: "text blocks are joined",
			res: callResult{Content: []contentBlock{
				{Type: "text", Text: "one"},
				{Type: "text", Text: "two"},
			}},
			want: "one\ntwo",
		},
		{
			name:    "an empty result says so",
			res:     callResult{},
			want:    "(empty result)",
			isError: false,
		},
		{
			name:   "an audio block is named, not carried",
			res:    callResult{Content: []contentBlock{{Type: "audio", MIMEType: "audio/wav"}}},
			want:   "[audio block: audio/wav, not shown]",
			images: 0,
		},
		{
			name: "an embedded text resource is inlined",
			res: callResult{Content: []contentBlock{{
				Type:     "resource",
				Resource: &embeddedResource{URI: "file:///a", Text: "body"},
			}}},
			want: "[resource file:///a]\nbody",
		},
		{
			name: "a binary payload is named, not pasted",
			res: callResult{Content: []contentBlock{{
				Type:     "resource",
				Resource: &embeddedResource{URI: "file:///p", MIMEType: "application/pdf", Blob: "AAAA"},
			}}},
			want: "[resource file:///p: 4 bytes of application/pdf, payload omitted]",
		},
		{
			name: "structured content is appended",
			res:  callResult{Content: []contentBlock{{Type: "text", Text: "rows"}}, StructuredContent: json.RawMessage(`{"n":2}`)},
			want: "rows\nstructured content:\n{\"n\":2}",
		},
		{
			name:    "an error result keeps its text",
			res:     callResult{Content: []contentBlock{{Type: "text", Text: "denied"}}, IsError: true},
			want:    "denied",
			isError: true,
		},
		{
			name:     "the bound cuts at a rune boundary",
			res:      callResult{Content: []contentBlock{{Type: "text", Text: "привет мир"}}},
			maxBytes: 8,
			want:     "прив\n\n[truncated: 8 of 19 bytes]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := renderResult(tc.res, tc.maxBytes)
			if got.Content != tc.want {
				t.Fatalf("renderResult() = %q, want %q", got.Content, tc.want)
			}
			if got.IsError != tc.isError {
				t.Fatalf("renderResult() IsError = %v, want %v", got.IsError, tc.isError)
			}
			if tc.images > 0 && len(got.Images) != tc.images {
				t.Fatalf("renderResult() images = %d, want %d", len(got.Images), tc.images)
			}
		})
	}
}
