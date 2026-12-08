package tui

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestToolArgsSummary(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		tool string
		args string
		want string
	}{
		{name: "read path", tool: "read", args: `{"path":"internal/tui/model.go"}`, want: "internal/tui/model.go"},
		{name: "read range", tool: "read", args: `{"path":"model.go","offset":12,"limit":10}`, want: "model.go:12-21"},
		{name: "read offset only", tool: "read", args: `{"path":"model.go","offset":"abcde"}`, want: "model.go:abcde"},
		{name: "bash command", tool: "bash", args: `{"command":"make lint\nmake test"}`, want: "make lint make test"},
		{name: "long bash command is not cut", tool: "bash", args: fmt.Sprintf(`{"command":"%s"}`, strings.Repeat("a", 140)), want: strings.Repeat("a", 140)},
		{name: "grep scope", tool: "grep", args: `{"pattern":"anchor","path":"internal","glob":"*.go"}`, want: "anchor in internal (*.go)"},
		{name: "edit path", tool: "replace", args: `{"path":"a.go","remove_from":"abcde","remove_to":"fghij"}`, want: "a.go"},
		{name: "search query", tool: "web_search", args: `{"query":"lipgloss word wrap"}`, want: "lipgloss word wrap"},
		{name: "scalar pairs", tool: "lsp_diagnostics", args: `{"paths":["a.go"],"scope":"file"}`, want: "scope=file"},
		{name: "no args", tool: "read", args: ``, want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := toolArgsSummary(test.tool, json.RawMessage(test.args))
			if got != test.want {
				t.Fatalf("summary = %q, want %q", got, test.want)
			}
		})
	}
}

func TestEditCounts(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		added   int
		removed int
		ok      bool
	}{
		{name: "replace", content: "Successfully replaced in a.go. Added 3 line(s), removed 1 line(s).", added: 3, removed: 1, ok: true},
		{name: "write", content: "Successfully wrote a.go. Added 12 line(s), removed 0 line(s).", added: 12, removed: 0, ok: true},
		{name: "noop", content: "No changes made to a.go. Classification: noop"},
		{name: "stale anchor", content: "E_STALE_ANCHOR: the file changed since the read"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			added, removed, ok := editCounts(test.content)
			if ok != test.ok {
				t.Fatalf("ok = %v, want %v", ok, test.ok)
			}
			if ok && (added != test.added || removed != test.removed) {
				t.Fatalf("counts = +%d -%d, want +%d -%d", added, removed, test.added, test.removed)
			}
		})
	}
}

func TestRenderBlocks(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("row\n", 19) + "hidden"
	tests := []struct {
		name    string
		blocks  []block
		want    []string
		notWant []string
	}{
		{
			name:   "user prompt",
			blocks: []block{{kind: blockUser, text: "fix the bug"}},
			want:   []string{glyphUser + " fix the bug"},
		},
		{
			name:   "assistant markdown",
			blocks: []block{{kind: blockText, text: "# Title\n\n- first item\n\n`code` span"}},
			want:   []string{"# Title", "- first item", "`code` span"},
		},
		{
			name: "running tool",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "bash", args: json.RawMessage(`{"command":"make test"}`),
				state: toolRunning, started: time.Now(),
			}}},
			want: []string{glyphRunning + " bash $ make test"},
		},
		{
			name: "settled edit shows the diff",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "replace", args: json.RawMessage(`{"path":"a.go"}`),
				content: "Successfully replaced in a.go. Added 1 line(s), removed 0 line(s).\n\n+abcde│package a\n abcde│package a",
				state:   toolDone, started: time.Now().Add(-2 * time.Second), ended: time.Now(),
			}}},
			want: []string{glyphSuccess + " replace a.go", "+1", "+abcde│package a"},
		},
		{
			name: "failed tool caps its output",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "read", args: json.RawMessage(`{"path":"a.go"}`),
				content: long, state: toolError, started: time.Now(), ended: time.Now(),
			}}},
			want:    []string{glyphError + " read a.go", fmt.Sprintf("%s 4 more lines", glyphEllipsis)},
			notWant: []string{"hidden"},
		},
		{
			name: "bash run caps its output and shows the whole command",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "bash", args: json.RawMessage(`{"command":"go test ./..."}`),
				content: long + "\nexit code: 7", state: toolError,
				started: time.Now().Add(-3 * time.Second), ended: time.Now(),
			}}},
			want:    []string{"$ go test ./...", fmt.Sprintf("%s 5 more lines", glyphEllipsis)},
			notWant: []string{"hidden"},
		},
		{
			name: "running write shows the payload it carries",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "write",
				args:  json.RawMessage(`{"path":"big.md","content":"` + strings.Repeat(`line\n`, 12) + `"}`),
				state: toolRunning, started: time.Now().Add(-4 * time.Second),
			}}},
			want: []string{"write big.md", "13 lines", "60 B"},
		},
		{
			name:   "collapsed thinking hides the body",
			blocks: []block{{kind: blockThinking, text: "secret reasoning", started: time.Now(), ended: time.Now()}},
			want:   []string{glyphThinking + " Thought", thinkingKeyHelp + " to expand"},
		},
		{
			name:   "open thinking shows the body",
			blocks: []block{{kind: blockThinking, text: "secret reasoning", open: true, started: time.Now(), ended: time.Now()}},
			want:   []string{"secret reasoning", thinkingKeyHelp + " to collapse"},
		},
		{
			name:   "meta note",
			blocks: []block{{kind: blockMeta, text: "warn: queue full"}},
			want:   []string{glyphArrow + " warn: queue full"},
		},
		{
			name:   "raw report is passed through",
			blocks: []block{{kind: blockRaw, text: "inspector: model fake\n  sections\n"}},
			want:   []string{"inspector: model fake\n  sections"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := renderBlocks(test.blocks, 0, false)
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Fatalf("rendered = %q, want %q", got, want)
				}
			}
			for _, notWant := range test.notWant {
				if strings.Contains(got, notWant) {
					t.Fatalf("rendered = %q, want it without %q", got, notWant)
				}
			}
		})
	}
}

func TestToolGroupBlock(t *testing.T) {
	t.Parallel()

	read := func(id, path string, state toolState, content string) toolCall {
		args, _ := json.Marshal(map[string]string{"path": path})
		return toolCall{
			id: id, name: "read", args: args, state: state,
			content: content, started: time.Now(), ended: time.Now(),
		}
	}

	tests := []struct {
		name    string
		tools   []toolCall
		want    []string
		notWant []string
	}{
		{
			name:  "one call keeps the card header",
			tools: []toolCall{read("t1", "a.go", toolDone, "1│package a")},
			want:  []string{glyphSuccess + " read a.go"},
			notWant: []string{
				glyphFork, glyphBullet, "1│package a",
			},
		},
		{
			name: "a run folds into a counted head and a tree",
			tools: []toolCall{
				read("t1", "a.go", toolDone, ""),
				read("t2", "b.go", toolDone, ""),
				read("t3", "c.go", toolDone, ""),
			},
			want: []string{
				glyphBullet + " read (3)",
				glyphFork + " a.go",
				glyphFork + " b.go",
				glyphBranch + " c.go",
			},
			notWant: []string{glyphSuccess, glyphRunning, glyphError},
		},
		{
			name: "a running call marks its row",
			tools: []toolCall{
				{id: "t1", name: "read", args: json.RawMessage(`{"path":"b.go"}`), state: toolRunning, started: time.Now()},
				read("t2", "a.go", toolDone, ""),
			},
			want: []string{glyphBullet + " read (2)", glyphFork + " " + glyphRunning + " b.go", glyphBranch + " a.go"},
		},
		{
			name: "a failed call keeps its note",
			tools: []toolCall{
				read("t1", "a.go", toolDone, ""),
				read("t2", "b.go", toolError, "E_BAD_SHAPE: missing argument\n\nmore detail here"),
			},
			want:    []string{glyphBranch + " " + glyphError + " b.go (E_BAD_SHAPE: missing argument)"},
			notWant: []string{"more detail here"},
		},
		{
			name:  "an empty group renders nothing",
			tools: nil,
			want:  []string{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := renderBlocks([]block{{kind: blockToolGroup, tools: test.tools}}, 0, false)
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Fatalf("rendered = %q, want %q", got, want)
				}
			}
			for _, notWant := range test.notWant {
				if strings.Contains(got, notWant) {
					t.Fatalf("rendered = %q, want it without %q", got, notWant)
				}
			}
		})
	}
}

func TestRenderBlocksWrapsLongText(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("word ", 60)
	got := renderBlocks([]block{{kind: blockText, text: long}}, 40, false)
	for _, line := range strings.Split(got, "\n") {
		if len([]rune(line)) > 40 {
			t.Fatalf("line %q is longer than the width", line)
		}
	}
}
