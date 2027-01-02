package rtk

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// anchorSep is the separator the read and grep tools put between an anchor and
// its content; the fixtures below speak the served row format verbatim.
const anchorSep = "│"

func TestNormalizeCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		command string
		want    string
	}{
		{"git status", "git status"},
		{"FOO=1 BAR=x git status", "git status"},
		{"git status && go build ./...", "git status"},
		{"ls -la | wc -l", "ls -la"},
		{"cd /tmp; make test", "cd /tmp"},
		{"\n\ncargo build\n", "cargo build"},
		{"GIT_PAGER=cat git log", "git log"},
	}

	for _, test := range tests {
		t.Run(test.command, func(t *testing.T) {
			t.Parallel()

			if got := normalizeCommand(test.command); got != test.want {
				t.Fatalf("normalizeCommand(%q) = %q, want %q", test.command, got, test.want)
			}
		})
	}
}

func TestStripANSI(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{"colour", "\x1b[32mok\x1b[0m", "ok"},
		{"title escape", "\x1b]0;title\x07body", "body"},
		{"plain text is untouched", "plain", "plain"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := stripANSI(test.input); got != test.want {
				t.Fatalf("stripANSI(%q) = %q, want %q", test.input, got, test.want)
			}
		})
	}
}

func TestTruncate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		maxChars int
		want     string
	}{
		{"fits", "short", 100, "short"},
		{"cuts with marker", "abcdefg", 5, "ab..."},
		{"tiny budget", "abcdefg", 2, "..."},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := hardTruncate(test.input, test.maxChars); got != test.want {
				t.Fatalf("hardTruncate(%q, %d) = %q, want %q", test.input, test.maxChars, got, test.want)
			}
		})
	}

	body := strings.Repeat("a\n", 100) + "func Signature() {\n" + strings.Repeat("b\n", 100)
	shortened := smartTruncate(body, 40)
	if linesOf(shortened)[0] != "a" {
		t.Fatalf("smart truncate dropped the head: %q", firstN(shortened, 40))
	}
	if !strings.Contains(shortened, "func Signature() {") {
		t.Fatal("smart truncate must keep a signature line")
	}
	if !strings.Contains(shortened, "more lines (total:") {
		t.Fatalf("smart truncate must report what it omitted: %q", shortened)
	}
	if len(linesOf(shortened)) > 40 {
		t.Fatalf("smart truncate kept %d lines, budget was 40", len(linesOf(shortened)))
	}
}

func TestFilterBuildOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		command   string
		output    string
		contains  []string
		unchanged bool
	}{
		{
			name:     "cargo clean",
			command:  "cargo build",
			output:   "   Compiling serde v1.0.0\n   Compiling serde_json v1.0.0\n    Finished dev [unoptimized] target(s)\n",
			contains: []string{"[OK] Build successful", "2 units compiled"},
		},
		{
			name:     "go build error",
			command:  "go build ./...",
			output:   "main.go:12:2: undefined: foo\n",
			contains: []string{"[ERROR] 1 error(s):", "undefined: foo"},
		},
		{
			name:     "warnings counted",
			command:  "make",
			output:   "warning: unused variable\nwarning: dead code\n",
			contains: []string{"[WARN] 2 warning(s)"},
		},
		{
			name:      "not a build command",
			command:   "ls -la",
			output:    "error: something\n",
			unchanged: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, changed := filterBuildOutput(test.command, test.output)
			if test.unchanged {
				if changed {
					t.Fatalf("filterBuildOutput(%q) changed output to %q", test.command, got)
				}

				return
			}
			if !changed {
				t.Fatalf("filterBuildOutput(%q, %q) reported no change", test.command, test.output)
			}
			for _, want := range test.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("filterBuildOutput(%q) = %q, want it to contain %q", test.command, got, want)
				}
			}
		})
	}
}

func TestAggregateTestOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		command   string
		output    string
		contains  []string
		unchanged bool
	}{
		{
			name:     "go test green",
			command:  "go test ./...",
			output:   "ok  \tgithub.com/kryoz/ksh/internal/rtk\t0.2s\nok  \tgithub.com/kryoz/ksh/internal/tools\t0.4s\n",
			contains: []string{"Test Results:", "PASS: 2 passed", "FAIL: 0 failed"},
		},
		{
			name:     "cargo test counts",
			command:  "cargo test",
			output:   "test result: ok. 12 passed; 1 failed; 0 ignored\nthread 'my_test' panicked at src/lib.rs:3\n",
			contains: []string{"PASS: 12 passed", "FAIL: 1 failed", "Failures:", "panicked"},
		},
		{
			name:      "not a test command",
			command:   "cat README.md",
			output:    "ok 12 passed\n",
			unchanged: true,
		},
		{
			name:    "go test failures in a compacted summary",
			command: "go test ./...",
			output: "Go test: 177 passed, 4 failed in 3 packages\n\n" +
				"tools (145 passed, 4 failed)\n" +
				"  [FAIL] TestBashDescription\n     tools_test.go:91: description = \"Run a POSIX shell\"\n",
			contains: []string{"PASS: 177 passed", "FAIL: 4 failed", "Failures:", "[FAIL] TestBashDescription"},
		},
		{
			name:     "raw go test failure",
			command:  "go test ./...",
			output:   "--- FAIL: TestThing (0.00s)\n    thing_test.go:9: got 1, want 2\nFAIL\nFAIL\tgithub.com/kryoz/ksh/internal/x\t0.2s\n",
			contains: []string{"FAIL: 3 failed", "Failures:", "--- FAIL: TestThing"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, changed := aggregateTestOutput(test.command, test.output)
			if test.unchanged {
				if changed {
					t.Fatalf("aggregateTestOutput(%q) changed output to %q", test.command, got)
				}

				return
			}
			for _, want := range test.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("aggregateTestOutput(%q) = %q, want it to contain %q", test.command, got, want)
				}
			}
		})
	}
}

func TestCompactGitOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		command   string
		output    string
		contains  []string
		unchanged bool
	}{
		{
			name:     "porcelain status",
			command:  "git status --porcelain",
			output:   "## main...origin/main\nM  app.go\n?? scratch.go\n",
			contains: []string{"Branch: main", "Staged:", "app.go", "Untracked:", "scratch.go"},
		},
		{
			name:     "clean tree",
			command:  "git status --porcelain",
			output:   "## main...origin/main\n",
			contains: []string{"Branch: main"},
		},
		{
			name:     "diff counts",
			command:  "git diff",
			output:   "diff --git a/app.go b/app.go\nindex 111..222 100644\n--- a/app.go\n+++ b/app.go\n@@ -1,3 +1,3 @@\n-old\n+new\n+extra\n",
			contains: []string{"> app.go", "@@ -1,3 +1,3 @@", "+2 -1"},
		},
		{
			name:     "log clips subjects",
			command:  "git log --oneline",
			output:   "aaaaaaa subject line\n",
			contains: []string{"aaaaaaa subject line"},
		},
		{
			name:      "not a git command",
			command:   "ls",
			output:    "## main\n",
			unchanged: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, changed := compactGitOutput(test.command, test.output)
			if test.unchanged {
				if changed {
					t.Fatalf("compactGitOutput(%q) changed output to %q", test.command, got)
				}

				return
			}
			for _, want := range test.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("compactGitOutput(%q) = %q, want it to contain %q", test.command, got, want)
				}
			}
		})
	}
}

func TestAggregateLinterOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		command   string
		output    string
		contains  []string
		unchanged bool
	}{
		{
			name:     "golangci-lint findings",
			command:  "golangci-lint run",
			output:   "app/app.go:12:3: file is too long (lll)\napp/app.go:44:2: magic number (goconst)\napp/other.go:3:1: unused (unused)\n",
			contains: []string{"golangci-lint:", "Top rules:", "lll (1x)", "Top files:"},
		},
		{
			name:     "clean run",
			command:  "golangci-lint run",
			output:   "0 issues.\n",
			contains: []string{"[OK] golangci-lint: No issues found"},
		},
		{
			name:      "a run that failed is not clean",
			command:   "golangci-lint run",
			output:    "level=error msg=\"running golangci-lint: configuration failed\"\n",
			unchanged: true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			got, changed := aggregateLinterOutput(test.command, test.output)
			if test.unchanged {
				if changed {
					t.Fatalf("aggregateLinterOutput(%q) changed output to %q", test.command, got)
				}

				return
			}
			for _, want := range test.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("aggregateLinterOutput(%q) = %q, want it to contain %q", test.command, got, want)
				}
			}
		})
	}
}

func TestGroupSearchOutput(t *testing.T) {
	t.Parallel()

	rows := make([]string, 0, 20)
	rows = append(rows, "=== app/app.go ===")
	for index := 1; index <= 14; index++ {
		rows = append(rows, "12:abcde"+anchorSep+strings.Repeat("x", 200))
	}
	body := strings.Join(rows, "\n")

	got, changed := groupSearchOutput(body)
	if !changed {
		t.Fatalf("groupSearchOutput left a 14-row file untouched: %q", got)
	}
	if !strings.Contains(got, "matches in 1 files:") {
		t.Fatalf("groupSearchOutput = %q, want the summary line", got)
	}
	if !strings.Contains(got, "+more rows in this file") {
		t.Fatalf("groupSearchOutput = %q, want the omitted-rows marker", got)
	}
	for _, line := range linesOf(got) {
		if strings.HasPrefix(line, "12:abcde") && !strings.HasPrefix(line, "12:abcde│") {
			t.Fatalf("search grouping broke an anchor: %q", line)
		}
	}
}

func TestFilterSource(t *testing.T) {
	t.Parallel()

	goFile := "package main\n\n// Comment explains.\nfunc Run() {\n\tbody()\n}\n"

	minimal := filterSource(goFile, FilterMinimal, "a.go")
	if strings.Contains(minimal, "Comment explains") {
		t.Fatalf("minimal filter kept a comment: %q", minimal)
	}
	if !strings.Contains(minimal, "func Run()") {
		t.Fatalf("minimal filter dropped code: %q", minimal)
	}

	aggressive := filterSource(goFile, FilterAggressive, "a.go")
	if !strings.Contains(aggressive, "func Run()") {
		t.Fatalf("aggressive filter dropped the signature: %q", aggressive)
	}
	if !strings.Contains(aggressive, "// ... implementation") {
		t.Fatalf("aggressive filter kept the body: %q", aggressive)
	}

	if got := filterSource(goFile, FilterNone, "a.go"); got != goFile {
		t.Fatalf("none filter changed the text: %q", got)
	}
}

func TestAnchoredRead(t *testing.T) {
	t.Parallel()

	rows := []string{"abcde│first", "fghij│second", "klmno│third"}
	text := strings.Join(rows, "\n") + "\n[Showing lines 1-3 of 9. Use offset=4 to continue.]"

	anchored, ok := detectAnchoredRead(text)
	if !ok {
		t.Fatalf("detectAnchoredRead did not recognise anchored output: %q", text)
	}
	if len(anchored.anchors) != 3 || anchored.anchors[0] != "abcde│" {
		t.Fatalf("anchors = %v, want three served prefixes", anchored.anchors)
	}
	if len(anchored.suffix) != 1 || !strings.HasPrefix(anchored.suffix[0], "[Showing") {
		t.Fatalf("suffix = %v, want the paging note kept whole", anchored.suffix)
	}

	// A budget of one row keeps the first row and stops with a marker: an
	// anchor is never cut in half.
	cut := truncateAnchored(anchored, 20)
	joined := cut.render()
	if !strings.Contains(joined, anchorTruncateMarker) {
		t.Fatalf("truncateAnchored = %q, want the anchor-safe marker", joined)
	}
	for _, line := range linesOf(joined) {
		if line == "" || strings.HasPrefix(line, "[") {
			continue
		}
		if anchoredRow.FindStringSubmatch(line) == nil {
			t.Fatalf("truncateAnchored emitted a row without a complete anchor: %q", line)
		}
	}

	if _, ok := detectAnchoredRead("just prose\nmore prose\n"); ok {
		t.Fatal("detectAnchoredRead mistook prose for anchored output")
	}
}

func TestOptimizerCompact(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		tool      string
		args      string
		content   string
		configure func(*Config)
		contains  []string
		exact     bool
	}{
		{
			name:    "read stays exact by default",
			tool:    "read",
			args:    `{"path":"a.go"}`,
			content: strings.Repeat("abcde│line\n", 200),
			exact:   true,
		},
		{
			name:    "paged read is never compacted",
			tool:    "read",
			args:    `{"path":"a.go","offset":10,"limit":50}`,
			content: strings.Repeat("abcde│line\n", 200),
			configure: func(c *Config) {
				c.Compaction.ReadCompaction = true
				c.Compaction.TruncateMaxChars = 100
			},
			exact: true,
		},
		{
			name:    "read compaction is announced",
			tool:    "read",
			args:    `{"path":"a.go"}`,
			content: strings.Repeat("abcde│line of code\n", 200),
			configure: func(c *Config) {
				c.Compaction.ReadCompaction = true
				c.Compaction.TruncateMaxChars = 500
			},
			contains: []string{"[rtk compacted output: truncate]"},
		},
		{
			name:     "bash git status is compacted",
			tool:     "bash",
			args:     `{"command":"git status --porcelain"}`,
			content:  "## main...origin/main\nM  app.go\n",
			contains: []string{"[rtk compacted output: git]", "Branch: main"},
		},
		{
			name:     "ansi is stripped from bash output",
			tool:     "bash",
			args:     `{"command":"echo hi"}`,
			content:  "\x1b[32mok\x1b[0m",
			contains: []string{"[rtk compacted output: ansi]", "ok"},
		},
		{
			name:    "unknown tool is left alone",
			tool:    "web_search",
			args:    `{}`,
			content: "## main...origin/main\nM  app.go\n",
			exact:   true,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := DefaultConfig()
			if test.configure != nil {
				test.configure(&cfg)
			}
			optimizer := New(cfg)

			got := optimizer.Compact(test.tool, json.RawMessage(test.args), test.content)
			if test.exact {
				if got != test.content {
					t.Fatalf("Compact changed an exact result to %q", firstN(got, 120))
				}

				return
			}
			for _, want := range test.contains {
				if !strings.Contains(got, want) {
					t.Fatalf("Compact = %q, want it to contain %q", firstN(got, 200), want)
				}
			}
		})
	}
}

func TestOptimizerMetrics(t *testing.T) {
	t.Parallel()

	optimizer := New(DefaultConfig())
	if got := optimizer.Metrics().Summary(); !strings.Contains(got, "no data yet") {
		t.Fatalf("empty metrics = %q", got)
	}

	optimizer.Compact("bash", json.RawMessage(`{"command":"git status --porcelain"}`),
		"## main...origin/main\nM  app.go\n")

	summary := optimizer.Metrics().Summary()
	if !strings.Contains(summary, "- bash: 1 calls") {
		t.Fatalf("metrics = %q, want a bash row", summary)
	}
	optimizer.Metrics().Reset()
	if got := optimizer.Metrics().Summary(); !strings.Contains(got, "no data yet") {
		t.Fatalf("metrics after reset = %q", got)
	}
}

func TestConfigNormalization(t *testing.T) {
	t.Parallel()

	cfg := DefaultConfig()
	cfg.Mode = "teleport"
	cfg.Compaction.SourceFiltering = "maximum"
	cfg.Compaction.TruncateMaxChars = 5
	cfg.Compaction.SmartTruncateMaxLines = 1_000_000

	got := cfg.Normalized()
	if got.Mode != ModeRewrite {
		t.Fatalf("mode = %q, want the allow-list default", got.Mode)
	}
	if got.Compaction.SourceFiltering != FilterNone {
		t.Fatalf("source filtering = %q, want none", got.Compaction.SourceFiltering)
	}
	if got.Compaction.TruncateMaxChars != minTruncateMaxChars {
		t.Fatalf("max chars = %d, want the floor %d", got.Compaction.TruncateMaxChars, minTruncateMaxChars)
	}
	if got.Compaction.SmartTruncateMaxLines != maxSmartMaxLines {
		t.Fatalf("max lines = %d, want the ceiling %d", got.Compaction.SmartTruncateMaxLines, maxSmartMaxLines)
	}
	if got.Binary != "rtk" {
		t.Fatalf("binary = %q, want the default name", got.Binary)
	}
}

func TestRTKDatabaseScope(t *testing.T) {
	// t.Setenv is process-wide: a parallel parent would forbid it in a subtest.

	tests := []struct {
		name      string
		command   string
		wantScope bool
	}{
		{"plain command", "rtk git status", true},
		{"command already scoped", "export RTK_DB_PATH='/tmp/x.db'; rtk git status", false},
		{"assignment prefix", "RTK_DB_PATH=/tmp/x.db rtk git status", false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// t.Setenv is process-wide, so this subtest does not run in parallel.
			t.Setenv("RTK_DB_PATH", "")

			got := applyRTKDatabaseScope(test.command)
			if !test.wantScope {
				if got != test.command {
					t.Fatalf("applyRTKDatabaseScope(%q) = %q, want the command untouched", test.command, got)
				}

				return
			}
			if !strings.HasPrefix(got, "export RTK_DB_PATH='") || !strings.HasSuffix(got, test.command) {
				t.Fatalf("applyRTKDatabaseScope(%q) = %q, want a scoped prelude before the command", test.command, got)
			}
		})
	}
}

func TestRewriterDecisions(t *testing.T) {
	t.Parallel()

	binary := fakeRTK(t)

	tests := []struct {
		name        string
		binary      string
		mode        string
		command     string
		guard       bool
		wantCommand string
		wantReason  string
		wantBlock   bool
	}{
		{
			name:        "rewrite on exit 3",
			binary:      binary,
			command:     "git status",
			wantCommand: "rtk git status",
			wantReason:  ReasonRewritten,
		},
		{
			name:        "suggest mode keeps the command",
			binary:      binary,
			mode:        ModeSuggest,
			command:     "git status",
			wantCommand: "git status",
			wantReason:  ReasonSuggestMode,
		},
		{
			name:        "no rewrite on exit 1",
			binary:      binary,
			command:     "ls -la",
			wantCommand: "ls -la",
			wantReason:  ReasonNoRewrite,
		},
		{
			name:       "deny on exit 2",
			binary:     binary,
			command:    "rm -rf /",
			wantReason: ReasonDenied,
			wantBlock:  true,
		},
		{
			name:        "already rtk",
			binary:      binary,
			command:     "rtk git status",
			wantCommand: "rtk git status",
			wantReason:  ReasonAlreadyRTK,
		},
		{
			name:        "guard keeps the command when rtk is gone",
			binary:      "rtk-does-not-exist",
			command:     "git status",
			guard:       true,
			wantCommand: "git status",
			wantReason:  ReasonUnavailable,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			cfg := DefaultConfig()
			cfg.Binary = test.binary
			cfg.Mode = test.mode
			cfg.GuardWhenMissing = test.guard
			rewriter := NewRewriter(cfg)

			decision := rewriter.Rewrite(context.Background(), test.command)
			if decision.Reason != test.wantReason {
				t.Fatalf("reason = %q, want %q (detail %q)", decision.Reason, test.wantReason, decision.Detail)
			}
			if decision.Blocked != test.wantBlock {
				t.Fatalf("blocked = %v, want %v", decision.Blocked, test.wantBlock)
			}
			if test.wantCommand != "" && !strings.HasSuffix(decision.Command, test.wantCommand) {
				t.Fatalf("command = %q, want it to end with %q", decision.Command, test.wantCommand)
			}
		})
	}
}

func TestMetricsSummaryFormat(t *testing.T) {
	t.Parallel()

	var metrics Metrics
	metrics.Record("bash", 12345, 2345)

	summary := metrics.Summary()
	if !strings.Contains(summary, "saved=10,000 chars") {
		t.Fatalf("summary = %q, want grouped thousands", summary)
	}
	if !strings.Contains(summary, "(81.0%)") {
		t.Fatalf("summary = %q, want the savings percentage", summary)
	}
}

// TestOptimizerNote pins the prompt guidance: compaction is on by default, so
// the model must be told to re-run narrower instead of working around it,
// and the paged-read hint only joins when read compaction is lossy.
func TestOptimizerNote(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		configure func(*Config)
		contains  []string
		absent    []string
	}{
		{
			name:     "default config tells to re-run narrower",
			contains: []string{"Re-run narrower", "[rtk compacted output", "uncompacted output saved", "rtk recall", "--full", "--from N", "--lines N", "--grep <regex>", "--list"},
			absent:   []string{"Read output compaction is on"},
		},
		{
			name: "disabled compaction says nothing",
			configure: func(c *Config) {
				c.Compaction.Enabled = false
			},
		},
		{
			name: "lossy read compaction adds the paged-read hint",
			configure: func(c *Config) {
				c.Compaction.ReadCompaction = true
				c.Compaction.SourceFilteringOn = true
				c.Compaction.SourceFiltering = FilterMinimal
			},
			contains: []string{"Re-run narrower", "a paged read is never compacted"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			cfg := DefaultConfig()
			if test.configure != nil {
				test.configure(&cfg)
			}
			note := New(cfg).Note()
			if len(test.contains) == 0 {
				if note != "" {
					t.Fatalf("Note() = %q, want empty", note)
				}
				return
			}
			for _, want := range test.contains {
				if !strings.Contains(note, want) {
					t.Fatalf("Note() = %q, want it to contain %q", note, want)
				}
			}
			for _, unwanted := range test.absent {
				if strings.Contains(note, unwanted) {
					t.Fatalf("Note() = %q, want it not to contain %q", note, unwanted)
				}
			}
		})
	}
}

// TestOptimizerCompactLossyHint pins the marker hint: a lossy stage tells the
// model to read the saved full output, an ansi-only strip does not.
func TestOptimizerCompactLossyHint(t *testing.T) {
	t.Parallel()
	optimizer := New(DefaultConfig())

	got := optimizer.Compact("bash", json.RawMessage(`{"command":"echo hi"}`), "\x1b[32mok\x1b[0m")
	if strings.Contains(got, "re-run narrower") {
		t.Fatalf("ansi-only compaction = %q, want no narrower hint", got)
	}

	long := strings.Repeat("x", DefaultConfig().Compaction.TruncateMaxChars+10)
	got = optimizer.Compact("bash", json.RawMessage(`{"command":"echo hi"}`), long)
	if !strings.Contains(got, "[rtk compacted output: truncate] uncompacted output saved: ") {
		t.Fatalf("truncated compaction = %q, want the uncompacted output saved hint", firstN(got, 200))
	}
}

// TestOptimizerCompactStoresFullOutput pins the way back to the uncompacted
// original: a lossy compaction saves it under a content-addressed path in
// the marker, and the same output always lands on the same path.
func TestOptimizerCompactStoresFullOutput(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	optimizer := New(DefaultConfig())
	long := strings.Repeat("x", DefaultConfig().Compaction.TruncateMaxChars+10)

	got := optimizer.Compact("bash", json.RawMessage(`{"command":"echo hi"}`), long)
	const markerPrefix = "uncompacted output saved: "
	at := strings.Index(got, markerPrefix)
	if at < 0 {
		t.Fatalf("truncated compaction = %q, want a uncompacted output saved path", firstN(got, 200))
	}
	path := strings.Fields(got[at+len(markerPrefix):])[0]
	if !strings.HasPrefix(path, filepath.Join(tmp, "ksh-rtk", "full")) {
		t.Fatalf("saved path = %q, want it under the temp full-output dir", path)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat saved full output: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Fatalf("saved full output mode = %o, want 0600", info.Mode().Perm())
	}
	if info, err := os.Stat(filepath.Dir(path)); err != nil {
		t.Fatalf("stat full-output dir: %v", err)
	} else if info.Mode().Perm() != 0o700 {
		t.Fatalf("full-output dir mode = %o, want 0700", info.Mode().Perm())
	}
	saved, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading saved full output: %v", err)
	}
	if string(saved) != long {
		t.Fatalf("saved full output is %d bytes, want the %d-byte original", len(saved), len(long))
	}
	again := optimizer.Compact("bash", json.RawMessage(`{"command":"echo hi"}`), long)
	if !strings.Contains(again, markerPrefix+path) {
		t.Fatalf("repeated compaction = %q, want the same saved path %q", firstN(again, 200), path)
	}
}

// TestOptimizerCompactStoreFailureFallsBack pins the write-error fallback: a
// TMPDIR that is a regular file makes MkdirAll fail, so the marker keeps the
// old re-run hint instead of a dangling saved path.
func TestOptimizerCompactStoreFailureFallsBack(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatalf("writing TMPDIR blocker: %v", err)
	}
	t.Setenv("TMPDIR", blocker)
	optimizer := New(DefaultConfig())
	long := strings.Repeat("x", DefaultConfig().Compaction.TruncateMaxChars+10)
	got := optimizer.Compact("bash", json.RawMessage(`{"command":"echo hi"}`), long)
	if strings.Contains(got, "uncompacted output saved:") {
		t.Fatalf("compaction = %q, want no saved path when the write fails", firstN(got, 200))
	}
	if !strings.Contains(got, "(re-run narrower for the missing part)") {
		t.Fatalf("compaction = %q, want the re-run fallback hint", firstN(got, 200))
	}
}

// fakeRTK writes an executable that answers like rtk: exit codes are its
// protocol, so the test pins the harness side of that contract.
func fakeRTK(t *testing.T) string {
	t.Helper()

	script := `#!/bin/sh
if [ "$1" = "--version" ]; then echo "rtk 0.0.0"; exit 0; fi
if [ "$1" = "rewrite" ]; then
  case "$2" in
    "git status") echo "rtk git status"; exit 3 ;;
    "rm -rf /") echo "denied by rule" >&2; exit 2 ;;
    *) exit 1 ;;
  esac
fi
exit 1
`
	path := filepath.Join(t.TempDir(), "rtk")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("writing the fake rtk: %v", err)
	}

	return path
}

func firstN(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}

	return string(runes[:n])
}
