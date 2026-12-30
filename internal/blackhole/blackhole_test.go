package blackhole_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestCompactSummary(t *testing.T) {
	t.Parallel()

	sess := openSession(t, conversation(t)...)
	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })

	report, err := feature.Compact(context.Background())
	if err != nil {
		t.Fatalf("Compact() error = %v", err)
	}
	if report.Messages != 10 || report.Kept != 2 {
		t.Fatalf("report = %+v, want 10 entries folded and 2 kept raw", report)
	}

	summary := summaryOf(t, sess)
	for _, want := range []string{
		"[Session Goal]\n- Fix the auth bug in login flow; prefer small diffs.",
		"Created: internal/auth/session.go (#4)",
		"Modified: internal/auth/session.go (#6, #8)",
		"Read: internal/auth/session.go",
		`git commit -m "fix(auth): refresh token" (#4)`,
		"[bash] main.go:1:1: undefined: x (#10)",
		"[User Preferences]\n- Fix the auth bug in login flow; prefer small diffs.",
		"* write internal/auth/session.go (#4)",
		"Use recall to search the session history",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary is missing %q\n%s", want, summary)
		}
	}
	// The stale-anchor failure of #7 is answered by the later success of the same
	// tool, so the blockers section must not carry it. The transcript keeps the
	// exchange as history: it is the summary of what is still open that must be
	// free of it.
	if outstanding := sectionOf(t, summary, "[Outstanding Context]"); strings.Contains(outstanding, "E_STALE_ANCHOR") {
		t.Errorf("the blockers section keeps a resolved blocker\n%s", outstanding)
	}

	messages := sess.Messages()
	if len(messages) != 3 {
		t.Fatalf("Messages() = %d entries, want the summary plus the kept tail", len(messages))
	}
	if messages[0].Content != summary {
		t.Error("the first model-visible message is not the summary")
	}
	if !strings.HasPrefix(messages[1].Content, "Also add a regression test") {
		t.Errorf("kept tail = %q, want the last user turn to stay raw", messages[1].Content)
	}
}

func TestCompactTwiceMergesSections(t *testing.T) {
	t.Parallel()

	sess := openSession(t, conversation(t)...)
	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })
	if _, err := feature.Compact(context.Background()); err != nil {
		t.Fatalf("first Compact() error = %v", err)
	}

	appendAll(t, sess,
		provider.Message{Role: provider.RoleUser, Content: "Now write the release notes for the fix"},
		provider.Message{Role: provider.RoleAssistant, Content: "Writing them.",
			ToolCalls: []provider.ToolCall{call(t, "write", map[string]any{"path": "docs/notes.md"})}},
		provider.Message{Role: provider.RoleTool, Name: "write", Content: "wrote docs/notes.md"},
		provider.Message{Role: provider.RoleUser, Content: "Ship it"},
	)
	report, err := feature.Compact(context.Background())
	if err != nil {
		t.Fatalf("second Compact() error = %v", err)
	}
	if report.Messages == 0 {
		t.Fatal("the second compaction folded nothing, so the live window was misread")
	}

	summary := summaryOf(t, sess)
	for _, want := range []string{
		"Fix the auth bug in login flow",
		"Modified: internal/auth/session.go",
		"Created: docs/notes.md",
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("the merged summary lost %q\n%s", want, summary)
		}
	}
}

func TestCompactRefusesSmallWindow(t *testing.T) {
	t.Parallel()

	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: "Fix the auth bug in login flow"},
		provider.Message{Role: provider.RoleAssistant, Content: "On it."},
	)
	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })

	if _, err := feature.Compact(context.Background()); err == nil {
		t.Fatal("Compact() accepted a two-entry window, which no summary can pay for")
	}
	if len(sess.Branch()) != 2 {
		t.Fatalf("the session holds %d entries, want the refused compaction to write nothing", len(sess.Branch()))
	}
}

func TestRecall(t *testing.T) {
	t.Parallel()

	sess := openSession(t, conversation(t)...)
	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })

	tests := []struct {
		name  string
		query string
		want  []string
		deny  []string
	}{
		{
			name:  "ranked text",
			query: "token refresh",
			want:  []string{`matches for "token refresh"`, "#4 [assistant]"},
		},
		{
			name:  "regex",
			query: `exit code: \d+`,
			want:  []string{"#10 [tool bash]"},
		},
		{
			name:  "expand entry",
			query: "#1",
			want:  []string{"#1 [user]", "prefer small diffs"},
		},
		{
			name:  "drill the body",
			query: "#1:text",
			want:  []string{"#1 [user] (body, lines 1-1 of 1)"},
		},
		{
			name:  "drill stored file content",
			query: "#4:path",
			want:  []string{"file content, lines 1-5 of 5", "func Refresh()"},
		},
		{
			name:  "drill from the first line with a limit",
			query: "#4:path:0:2",
			want:  []string{"file content, lines 1-2 of 5", "package auth"},
			deny:  []string{"return nil"},
		},
		{
			name:  "drill paging",
			query: "#4:path:3:1",
			want:  []string{"lines 3-3 of 5", "func Refresh()"},
			deny:  []string{"package auth"},
		},
		{
			name:  "entry without stored content says so",
			query: "#10:path",
			want:  []string{"stores no file content"},
		},
		{
			name:  "files by path",
			query: "mode:touched",
			want:  []string{"Files touched by the session (1 paths", "internal/auth/session.go", "Modified: #6, #8"},
		},
		{
			name:  "no query lists the tail",
			query: "",
			want:  []string{"Session history (12 entries, newest last)"},
		},
		{
			name:  "no match says so",
			query: "kubernetes helm chart",
			want:  []string{"No matches for"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			text, err := feature.Recall(blackhole.ParseQuery(tc.query, 0))
			if err != nil {
				t.Fatalf("Recall(%q) error = %v", tc.query, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(text, want) {
					t.Errorf("Recall(%q) is missing %q\n%s", tc.query, want, text)
				}
			}
			for _, denied := range tc.deny {
				if strings.Contains(text, denied) {
					t.Errorf("Recall(%q) carries %q, which the paging excludes\n%s", tc.query, denied, text)
				}
			}
		})
	}
}

func TestRecallSearchPages(t *testing.T) {
	t.Parallel()

	sess := openSession(t, conversation(t)...)
	feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })

	first, err := feature.Recall(blackhole.ParseQuery("auth session", 0))
	if err != nil {
		t.Fatalf("Recall() error = %v", err)
	}
	second, err := feature.Recall(blackhole.ParseQuery("auth session page:2", 0))
	if err != nil {
		t.Fatalf("Recall(page 2) error = %v", err)
	}
	if !strings.Contains(first, "Page 1/") {
		t.Errorf("page 1 = %q, want a paged header", first)
	}
	if !strings.Contains(second, "Page 2/") {
		t.Errorf("page 2 = %q, want a paged header", second)
	}
	if first == second {
		t.Error("page 2 repeats page 1, so paging does not move")
	}
}

func TestRecallStaysInsideBudget(t *testing.T) {
	t.Parallel()

	body := strings.Repeat("long stored line\n", 2000)
	sess := openSession(t,
		provider.Message{Role: provider.RoleUser, Content: body},
		provider.Message{Role: provider.RoleAssistant, Content: "noted"},
	)
	feature := blackhole.New(blackhole.Config{Enabled: true, RecallMaxChars: 2000},
		func() *session.Session { return sess })

	text, err := feature.Recall(blackhole.ParseQuery("#1", 0))
	if err != nil {
		t.Fatalf("Recall() error = %v", err)
	}
	if len(text) > feature.Config().RecallMaxChars {
		t.Fatalf("response is %d chars, over the budget %d", len(text), feature.Config().RecallMaxChars)
	}
}

// TestCompactBlockerClearedByItsOwnCall pins what counts as a resolved blocker:
// a success clears the call it answers, so a passing build leaves a failing test
// where a compaction must not hide it.
func TestCompactBlockerClearedByItsOwnCall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		rerun string
		kept  bool
	}{
		{name: "the same command passes", rerun: "go test ./..."},
		{name: "another command passes", rerun: "go build ./...", kept: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			failed := call(t, "bash", map[string]any{"command": "go test ./..."})
			rerun := call(t, "bash", map[string]any{"command": tc.rerun})
			sess := openSession(t,
				provider.Message{Role: provider.RoleUser, Content: "Make the suite green, prefer small diffs."},
				provider.Message{Role: provider.RoleAssistant, Content: "Running the tests.",
					ToolCalls: []provider.ToolCall{failed}},
				result(failed, "--- FAIL: TestRefresh\nexit code: 1"),
				provider.Message{Role: provider.RoleAssistant, Content: "Checking the build.",
					ToolCalls: []provider.ToolCall{rerun}},
				result(rerun, "build ok"),
				provider.Message{Role: provider.RoleUser, Content: "Now write the changelog"},
				provider.Message{Role: provider.RoleAssistant, Content: "Done."},
			)
			feature := blackhole.New(blackhole.DefaultConfig(), func() *session.Session { return sess })
			if _, err := feature.Compact(context.Background()); err != nil {
				t.Fatalf("Compact() error = %v", err)
			}

			outstanding := sectionOf(t, summaryOf(t, sess), "[Outstanding Context]")
			if tc.kept && !strings.Contains(outstanding, "FAIL: TestRefresh") {
				t.Errorf("the blockers section dropped a failing test:\n%s", outstanding)
			}
			if !tc.kept && strings.Contains(outstanding, "FAIL: TestRefresh") {
				t.Errorf("the blockers section keeps a blocker the rerun cleared:\n%s", outstanding)
			}
		})
	}
}

func TestConfigNote(t *testing.T) {
	t.Parallel()

	if blackhole.DefaultConfig().Note() == "" {
		t.Fatal("an enabled feature must say what its tool does in the tooling layer")
	}
	off := blackhole.Config{Enabled: false}
	if off.Note() != "" {
		t.Fatalf("Note() = %q, want a switched-off feature to say nothing", off.Note())
	}
}

// conversation is a session that touches every section of a summary: a goal, a
// read, a write, an edit that fails and is retried, a commit, a build failure, a
// scope change, and a final answer.
func conversation(t *testing.T) []provider.Message {
	t.Helper()

	content := "package auth\n\nfunc Refresh() {\n\treturn nil\n}"

	read := call(t, "read", map[string]any{"path": "internal/auth/session.go"})
	write := call(t, "write", map[string]any{"path": "internal/auth/session.go", "content": content})
	commit := call(t, "bash", map[string]any{"command": `git commit -m "fix(auth): refresh token"`})
	stale := call(t, "edit", map[string]any{"path": "internal/auth/session.go"})
	fresh := call(t, "edit", map[string]any{"path": "internal/auth/session.go"})

	return []provider.Message{
		{Role: provider.RoleUser, Content: "Fix the auth bug in login flow; prefer small diffs."},
		{Role: provider.RoleAssistant, Content: "Reading the session code first.",
			ToolCalls: []provider.ToolCall{read}},
		result(read, "package auth\n\nfunc Refresh() {}"),
		{Role: provider.RoleAssistant, Content: "Writing the fix.",
			ToolCalls: []provider.ToolCall{write, commit}},
		result(write, "wrote internal/auth/session.go"),
		{Role: provider.RoleAssistant, Content: "Applying the fix.",
			ToolCalls: []provider.ToolCall{stale}},
		result(stale, "[E_STALE_ANCHOR] 1 stale anchor: abcde. The file changed since read."),
		{Role: provider.RoleAssistant, Content: "Fresh anchors, applying.",
			ToolCalls: []provider.ToolCall{fresh}},
		result(fresh, "Successfully replaced in internal/auth/session.go."),
		{Role: provider.RoleTool, Name: "bash", Content: "main.go:1:1: undefined: x\nexit code: 1"},
		{Role: provider.RoleUser, Content: "Also add a regression test for the refresh path"},
		{Role: provider.RoleAssistant, Content: "The test is in tests/auth_refresh_test.ts."},
	}
}

// result is the tool message one call answers. The session pairs a result with
// its call by id, and the summary reads a blocker as cleared along that pair.
func result(c provider.ToolCall, content string) provider.Message {
	return provider.Message{Role: provider.RoleTool, Name: c.Name, ToolCallID: c.ID, Content: content}
}

func call(t *testing.T, name string, args map[string]any) provider.ToolCall {
	t.Helper()

	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatalf("encoding tool args: %v", err)
	}
	// A call id names one call, so two calls of one tool with different
	// arguments must not share it: a tool result finds its own call by id.
	sum := sha256.Sum256(raw)

	return provider.ToolCall{ID: fmt.Sprintf("call-%s-%x", name, sum[:4]), Name: name, Args: raw}
}

func openSession(t *testing.T, messages ...provider.Message) *session.Session {
	t.Helper()

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	appendAll(t, sess, messages...)

	return sess
}

func appendAll(t *testing.T, sess *session.Session, messages ...provider.Message) {
	t.Helper()

	for _, msg := range messages {
		if _, err := sess.AppendMessage(msg); err != nil {
			t.Fatalf("AppendMessage() error = %v", err)
		}
	}
}

// sectionOf returns one rendered block of a summary, named by its header.
func sectionOf(t *testing.T, summary, header string) string {
	t.Helper()

	for _, block := range strings.Split(summary, "\n\n---\n\n") {
		if strings.HasPrefix(strings.TrimSpace(block), header) {
			return block
		}
	}

	return ""
}

// summaryOf reads the summary the newest compaction of the session carries.
func summaryOf(t *testing.T, sess *session.Session) string {
	t.Helper()

	messages := sess.Messages()
	if len(messages) == 0 {
		t.Fatal("the session shows no messages after the compaction")
	}

	return messages[0].Content
}
