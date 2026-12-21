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
		{name: "search query", tool: "web_search", args: `{"query":"lipgloss word wrap"}`, want: "lipgloss word wrap"},
		{name: "scalar pairs", tool: "lsp_diagnostics", args: `{"paths":["a.go"],"scope":"file"}`, want: "scope=file"},
		{name: "todo start names the task", tool: "todo", args: `{"op":"start","task":"read config"}`, want: `start "read config"`},
		{name: "todo done counts extra tasks", tool: "todo", args: `{"op":"done","task":["a","b","c"]}`, want: `done "a" +2`},
		{name: "todo append counts into its phase", tool: "todo", args: `{"op":"append","items":["x","y"],"phase":"Fix"}`, want: "append 2 tasks in Fix"},
		{name: "todo flat init counts tasks", tool: "todo", args: `{"op":"init","items":["a","b"]}`, want: "init 2 tasks"},
		{name: "todo phased init counts phases", tool: "todo", args: `{"op":"init","list":[{"phase":"A","items":["a"]},{"phase":"B","items":["b"]}]}`, want: "init 2 phases"},
		{name: "todo rm names the phase", tool: "todo", args: `{"op":"rm","phase":"Investigate"}`, want: "rm Investigate"},
		{name: "todo view is bare", tool: "todo", args: `{"op":"view"}`, want: "view"},
		{name: "no args", tool: "read", args: ``, want: ""},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := toolSummary(toolCall{name: test.tool, args: json.RawMessage(test.args)})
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
			want:   []string{"Title", glyphBullet + " first item", "code span"},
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
			name: "a call the model is writing is a card with its payload tail",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "write",
				partial:   `{"path":"big.md","content":"l1\nl2\nl3\nl4\nl5\nl6\nl7\nl8\nl9\nl10\nl11\nl12\nl13\nl14`,
				streaming: true, state: toolRunning, started: time.Now().Add(-2 * time.Second),
			}}},
			want: []string{
				glyphRunning + " write big.md",
				streamingLabel,
				"13│l13", "14│l14",
				glyphEllipsis + " 2 earlier lines",
			},
			notWant: []string{"  1│l1", "  2│l2"},
		},
		{
			name: "a streaming call with no payload is only its head",
			blocks: []block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "read", partial: `{"path":"a.g`,
				streaming: true, state: toolRunning, started: time.Now(),
			}}},
			want: []string{glyphRunning + " read a.g"},
		},
		{
			name:    "a cancelled call is quiet, not spinning",
			blocks:  []block{{kind: blockTool, tool: toolCall{id: "t1", name: "read", state: toolCancelled, started: time.Now(), ended: time.Now()}}},
			want:    []string{glyphRunning + " read"},
			notWant: []string{streamingLabel},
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

			got := renderBlocks(test.blocks, 0, false, 0)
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

			got := renderBlocks([]block{{kind: blockToolGroup, tools: test.tools}}, 0, false, 0)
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
	got := renderBlocks([]block{{kind: blockText, text: long}}, 40, false, 0)
	for _, line := range strings.Split(got, "\n") {
		if len([]rune(line)) > 40 {
			t.Fatalf("line %q is longer than the width", line)
		}
	}
}

func TestServedRowColumns(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		content     string
		wantContent []string
		notWant     []string
	}{
		{
			name: "the number column is padded to the widest of the block",
			content: "5:aocri│    \"encoding/json\"\n" +
				"6:ahqcs│    \"fmt\"\n" +
				"10:acsqb│    \"github.com/kryoz/ksh/internal/tools\"",
			wantContent: []string{
				" 5:aocri│    \"encoding/json\"",
				" 6:ahqcs│    \"fmt\"",
				"10:acsqb│    \"github.com/kryoz/ksh/internal/tools\"",
			},
		},
		{
			name:        "an edit echo keeps its diff marker in the gutter",
			content:     " 15:aocri│    \"encoding/json\"\n+18:chcfy│\n 19:amxkz│    \"x\"",
			wantContent: []string{"15:aocri│    \"encoding/json\"", "+18:chcfy│", "19:amxkz│    \"x\""},
		},
		{
			name:        "a search context row splits on its dash separator",
			content:     "7-abcde│package main\n8-fghij│",
			wantContent: []string{"7-abcde│package main", "8-fghij│"},
		},
		{
			name:        "output that is not a served row is passed through",
			content:     "total 3\ndrwxr-xr-x  2 me  wheel",
			wantContent: []string{"total 3\ndrwxr-xr-x  2 me  wheel"},
		},
		{
			name:        "a log line shaped like a row has no separator to split on",
			content:     "123:abcde\n456:vwxyz tail",
			wantContent: []string{"123:abcde\n456:vwxyz tail"},
		},
		{
			name:        "a row whose anchor is not letters is passed through",
			content:     "1:24 abcde│x\n2:ABcde│y",
			wantContent: []string{"1:24 abcde│x\n2:ABcde│y"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := renderBlocks([]block{{kind: blockTool, tool: toolCall{
				id: "t1", name: "read", content: test.content, state: toolDone,
				started: time.Now(), ended: time.Now(),
			}}}, 0, false, 0)

			for _, want := range test.wantContent {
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

// TestThinkingGapIsOneRow pins the row between the last output of the session
// and a thinking head: one blank line, never two, whatever the block before it
// ended with.
func TestThinkingGapIsOneRow(t *testing.T) {
	t.Parallel()

	live := block{kind: blockThinking, text: "reasoning", live: true, started: time.Now()}
	tests := []struct {
		name   string
		blocks []block
	}{
		{name: "text ends with a newline", blocks: []block{{kind: blockText, text: "answer\n"}, live}},
		{name: "text ends bare", blocks: []block{{kind: blockText, text: "answer"}, live}},
		{name: "raw report ends with a newline", blocks: []block{{kind: blockRaw, text: "inspector: model fake\n"}, live}},
		{name: "tool card", blocks: []block{{kind: blockTool, tool: toolCall{
			id: "t1", name: "read", content: "1:abcde│package a\n", state: toolDone,
			started: time.Now(), ended: time.Now(),
		}}, live}},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			lines := strings.Split(renderBlocks(test.blocks, 0, false, 0), "\n")
			head := -1
			for index, line := range lines {
				if strings.Contains(line, "Thinking") {
					head = index
				}
			}
			if head < 1 {
				t.Fatalf("rendered = %q, want a thinking head after a row", lines)
			}
			if lines[head-1] != "" {
				t.Fatalf("row before the thinking head = %q, want one blank line", lines[head-1])
			}
			if head < 2 && lines[head-1] == "" && len(lines) == head {
				t.Fatalf("rendered = %q, want the head to be the last row", lines)
			}
			if head >= 2 && lines[head-2] == "" {
				t.Fatalf("rendered = %q, want exactly one blank row before the head", lines)
			}
		})
	}
}

func TestThinkingAnimation(t *testing.T) {
	t.Parallel()

	live := []block{{kind: blockThinking, text: "reasoning", live: true, started: time.Now()}}
	head := func(phase int) string {
		return strings.Split(renderBlocks(live, 0, true, phase), "\n")[0]
	}

	if !strings.Contains(head(0), "Thinking") {
		t.Fatalf("head = %q, want the live thinking head", head(0))
	}

	// The star takes the shape of the frame, and the frame cycles.
	for phase := 0; phase < len(thinkingFrames); phase++ {
		if !strings.Contains(head(phase), thinkingFrames[phase]) {
			t.Fatalf("frame %d head = %q, want the star %q", phase, head(phase), thinkingFrames[phase])
		}
	}
	if head(0) == head(1) {
		t.Fatalf("frame 0 = frame 1 = %q, want the animation to move", head(0))
	}
	if head(0) != head(len(thinkingFrames)) {
		t.Fatalf("frame 0 = %q, frame %d = %q, want the cycle to close",
			head(0), len(thinkingFrames), head(len(thinkingFrames)))
	}

	// The label is painted cell by cell, so a frame colors the word differently.
	if strings.Count(head(0), "\x1b[") == strings.Count(head(3), "\x1b[") &&
		head(0) == head(3) {
		t.Fatalf("frame 0 = frame 3 = %q, want the label to shimmer", head(0))
	}

	// A closed block never animates: its head is the same on every frame.
	closed := []block{{kind: blockThinking, text: "reasoning", started: time.Now(), ended: time.Now()}}
	if a, b := renderBlocks(closed, 0, true, 0), renderBlocks(closed, 0, true, 3); a != b {
		t.Fatalf("closed thinking head moves: %q vs %q", a, b)
	}
}

func TestMarkdownBlocks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		text    string
		want    []string
		notWant []string
	}{
		{
			name:    "heading drops its hashes",
			text:    "## Ship it ##\nbody",
			want:    []string{"Ship it\nbody"},
			notWant: []string{"#"},
		},
		{
			name: "nested list keeps its indentation",
			text: "- top\n  - nested\n3. ordered",
			want: []string{glyphBullet + " top\n  " + glyphBullet + " nested\n3. ordered"},
		},
		{
			name:    "fence drops its markers and keeps the language",
			text:    "before\n```go\nfunc f() {}\n```\nafter",
			want:    []string{"before\ngo\n  func f() {}\nafter"},
			notWant: []string{"```"},
		},
		{
			name:    "unterminated fence keeps the body",
			text:    "```\nno closing fence",
			want:    []string{"  no closing fence"},
			notWant: []string{"```"},
		},
		{
			name: "table aligns and pads its columns",
			text: "| name | qty |\n|:--|--:|\n| alpha | 1 |",
			want: []string{
				" name  │ qty ",
				"───────┼─────",
				" alpha │   1 ",
			},
			notWant: []string{"|"},
		},
		{
			name:    "quote becomes a left rule",
			text:    "> quoted\n> > nested",
			want:    []string{"│ quoted\n│ │ nested"},
			notWant: []string{">"},
		},
		{
			name:    "link shows its label and target",
			text:    "see [docs](https://example.com) here",
			want:    []string{"see docs (https://example.com) here"},
			notWant: []string{"[", "]"},
		},
		{
			name:    "emphasis spans are styled away",
			text:    "a **bold** *italic* ~~gone~~ b",
			want:    []string{"a bold italic gone b"},
			notWant: []string{"*", "~"},
		},
		{
			name: "horizontal rule gets its own line",
			text: "above\n---\nbelow",
			want: []string{"above\n\n" + strings.Repeat("─", ruleWidth) + "\nbelow"},
		},
		{
			name: "an unclosed marker stays as typed",
			text: "streaming **bold text and snake_case_name",
			want: []string{"streaming **bold text and snake_case_name"},
		},
		{
			name: "a header-only table has no body rows",
			text: "name | qty\n---",
			want: []string{"name │ qty"},
		},
		{
			name: "a table cell keeps its inline styling",
			text: "| a | b |\n| --- | --- |\n| `code` | **b** |",
			want: []string{" code │ b "},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got := renderBlocks([]block{{kind: blockText, text: test.text}}, 0, false, 0)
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

func TestTodoToolBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		content string
		want    []string
		notWant []string
	}{
		{
			name: "a settled list renders as its checklist",
			content: "Remaining items (3):\n" +
				"  - reproduce bug [pending] (Investigate)\n" +
				"  - patch parser [in_progress] (Fix)\n" +
				"  - drop idea [abandoned] (Fix)\n" +
				"Overall: 1/4 done, 3 open.\n" +
				"Investigate:\n" +
				"  - [X] read config\n" +
				"  - [ ] reproduce bug\n" +
				"Fix:\n" +
				"  - [ ] patch parser (in progress)\n" +
				"  - [ ] drop idea (dropped)\n",
			want: []string{
				"Investigate\n[x] read config\n[ ] reproduce bug\nFix\n[/] patch parser\n[-] drop idea",
				"Overall: 1/4 done, 3 open.",
			},
			notWant: []string{"Remaining items", "[pending] (Investigate)", "(in progress)", "(dropped)"},
		},
		{
			name:    "an error line stays on the card",
			content: "Errors: task \"x\" not found\nOverall: 0/0 done, 0 open.\n",
			want:    []string{"Errors: task \"x\" not found"},
		},
		{
			name:    "an empty state stays as typed",
			content: "Todo list is empty.\n",
			want:    []string{"Todo list is empty."},
		},
		{
			name:    "a save note stays as typed",
			content: "Overall: 1/1 done, 0 open.\nNote: the session save failed, the list lives in memory only: boom\n",
			want:    []string{"Note: the session save failed, the list lives in memory only: boom"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			tool := toolCall{name: "todo", state: toolDone, content: test.content}
			got := skin{}.toolBody(tool)
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Fatalf("rendered = %q, want it to contain %q", got, want)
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

func TestTodoToolBodyCapsRows(t *testing.T) {
	t.Parallel()

	var content strings.Builder
	content.WriteString("Remaining items (30):\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&content, "  - task %d [pending] (Tasks)\n", i)
	}
	content.WriteString("Overall: 0/30 done, 30 open.\n")
	for i := 0; i < 30; i++ {
		fmt.Fprintf(&content, "Tasks:\n  - [ ] task %d\n", i)
	}

	tool := toolCall{name: "todo", state: toolDone, content: content.String()}
	got := skin{}.toolBody(tool)
	rows := strings.Split(got, "\n")
	if len(rows) != todoListRows+1 {
		t.Fatalf("rows = %d, want %d body rows plus the count row", len(rows), todoListRows)
	}
	if tail := rows[len(rows)-1]; !strings.Contains(tail, fmt.Sprintf("%d more", 1+2*30-todoListRows)) {
		t.Fatalf("tail = %q, want the hidden row count", tail)
	}
}

func TestTodoToolBodyFallsBackOnForeignText(t *testing.T) {
	t.Parallel()

	// A content nothing in the todo summary parses drops the card into the
	// generic preview instead of rendering noise as a checklist.
	if got := (skin{}).todoBody([]string{"plain command output"}); got != "" {
		t.Fatalf("todoBody = %q, want empty", got)
	}
	tool := toolCall{name: "todo", state: toolDone, content: "plain command output"}
	if got := (skin{}).toolBody(tool); !strings.Contains(got, "1 line returned") {
		t.Fatalf("rendered = %q, want the generic preview", got)
	}
}

// TestTodoToolBodyKeepsTheChildReportOutOfThePlan pins the boundary of a run
// result: the checklist is the plan, and the report under it stays readable
// text instead of becoming stages and tasks of the plan.
func TestTodoToolBodyKeepsTheChildReportOutOfThePlan(t *testing.T) {
	t.Parallel()

	content := "Overall: 1/2 done, 1 open.\n" +
		"Tasks:\n" +
		"  - [X] read config\n" +
		"  - [ ] patch parser (in progress)\n" +
		"\n" +
		"todoist mode: fresh\n" +
		"CHANGES\n" +
		"  parser.go: patched the reader\n"

	got := (skin{}).toolBody(toolCall{name: "todo", state: toolDone, content: content})
	for _, want := range []string{"[x] read config", "[/] patch parser", "CHANGES", "parser.go: patched the reader"} {
		if !strings.Contains(got, want) {
			t.Fatalf("rendered = %q, want it to contain %q", got, want)
		}
	}
	if strings.Contains(got, "[ ] parser.go") {
		t.Fatalf("rendered = %q, want the report line kept out of the checklist", got)
	}
}
