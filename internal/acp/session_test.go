package acp

import (
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

func TestSessionIDForPath(t *testing.T) {
	t.Parallel()

	first := sessionIDForPath("/projects/demo/.ksh/sessions/demo-1.jsonl")
	again := sessionIDForPath("/projects/demo/.ksh/sessions/demo-1.jsonl")
	other := sessionIDForPath("/projects/demo/.ksh/sessions/demo-2.jsonl")

	if first != again {
		t.Fatalf("sessionIDForPath is not stable: %q vs %q", first, again)
	}
	if first == other {
		t.Fatalf("two files share the id %q", first)
	}
	if !strings.HasPrefix(first, "s-") || len(first) != 2+24 {
		t.Fatalf("session id = %q, want an opaque s- prefixed hash", first)
	}
	if strings.Contains(first, "demo") || strings.Contains(first, "jsonl") {
		t.Fatalf("session id %q names the file it maps to", first)
	}
}

func TestMCPSpecs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		specs   []mcpServerSpec
		servers []MCPServer
		skipped int
	}{
		{
			name: "stdio server",
			specs: []mcpServerSpec{{
				Name: "docs", Command: "npx", Args: []string{"docs-mcp"},
				Env: []envVariable{{Name: "TOKEN", Value: "t"}},
			}},
			servers: []MCPServer{{Name: "docs", Command: "npx", Args: []string{"docs-mcp"}, Env: map[string]string{"TOKEN": "t"}}},
		},
		{
			name:    "explicit stdio type",
			specs:   []mcpServerSpec{{Type: "stdio", Name: "docs", Command: "docs-mcp"}},
			servers: []MCPServer{{Name: "docs", Command: "docs-mcp"}},
		},
		{
			name:    "http server is refused",
			specs:   []mcpServerSpec{{Type: "http", Name: "remote", URL: "https://example.com"}},
			skipped: 1,
		},
		{
			name:    "name is required",
			specs:   []mcpServerSpec{{Command: "docs-mcp"}},
			skipped: 1,
		},
		{
			name:    "command is required",
			specs:   []mcpServerSpec{{Name: "docs"}},
			skipped: 1,
		},
		{
			name: "an env variable needs a name",
			specs: []mcpServerSpec{{
				Name: "docs", Command: "docs-mcp",
				Env: []envVariable{{Name: "", Value: "x"}, {Name: "TOKEN", Value: "t"}},
			}},
			servers: []MCPServer{{Name: "docs", Command: "docs-mcp", Env: map[string]string{"TOKEN": "t"}}},
			skipped: 1,
		},
		{
			name: "one good and one bad server",
			specs: []mcpServerSpec{
				{Name: "docs", Command: "docs-mcp"},
				{Type: "sse", Name: "remote"},
			},
			servers: []MCPServer{{Name: "docs", Command: "docs-mcp"}},
			skipped: 1,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			servers, skipped := mcpSpecs(test.specs)
			if len(skipped) != test.skipped {
				t.Fatalf("skipped = %v, want %d lines", skipped, test.skipped)
			}
			if len(servers) != len(test.servers) {
				t.Fatalf("servers = %+v, want %+v", servers, test.servers)
			}
			for i, want := range test.servers {
				got := servers[i]
				if got.Name != want.Name || got.Command != want.Command || strings.Join(got.Args, " ") != strings.Join(want.Args, " ") {
					t.Fatalf("server[%d] = %+v, want %+v", i, got, want)
				}
				if len(got.Env) != len(want.Env) {
					t.Fatalf("server[%d] env = %v, want %v", i, got.Env, want.Env)
				}
				for key, value := range want.Env {
					if got.Env[key] != value {
						t.Fatalf("server[%d] env[%q] = %q, want %q", i, key, got.Env[key], value)
					}
				}
			}
		})
	}
}

// TestReplayForAdvisorNote pins the session/load replay of a delivered
// advisor note: the envelope is stripped and the note is named, so it does
// not replay as the raw user prompt the session stored it as.
func TestReplayForAdvisorNote(t *testing.T) {
	t.Parallel()
	updates := replayFor(provider.Message{Role: provider.RoleUser, Content: `<advisory severity="concern" guidance="weigh, don't blindly obey">
wrong direction
</advisory>`}, "")
	if len(updates) != 1 {
		t.Fatalf("updates = %d, want one user message chunk", len(updates))
	}
	chunk, ok := updates[0].(chunkUpdate)
	if !ok {
		t.Fatalf("update = %T, want chunkUpdate", updates[0])
	}
	if chunk.Content.Text != "advisor[concern]: wrong direction" {
		t.Fatalf("text = %q, want the named note without envelope", chunk.Content.Text)
	}
}
