package session_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestSessionAppendAndReopen(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "session.jsonl")

	sess, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	for _, text := range []string{"first", "second"} {
		if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: text}); err != nil {
			t.Fatalf("AppendMessage() error = %v", err)
		}
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "answer"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if err := sess.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}

	reopened, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() reopened error = %v", err)
	}
	defer func() { _ = reopened.Close() }()

	messages := reopened.Messages()
	if len(messages) != 3 {
		t.Fatalf("Messages() = %d entries, want 3", len(messages))
	}
	if messages[0].Content != "first" || messages[2].Content != "answer" {
		t.Fatalf("Messages() = %+v", messages)
	}
	if len(reopened.Branch()) != 3 {
		t.Fatalf("Branch() = %d entries, want 3", len(reopened.Branch()))
	}
}

// TestSessionMessageTime guards the time a client names a message by: the stamp
// of the entry the message was written in, and no stamp at all for a message
// that has no entry of its own.
func TestSessionMessageTime(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	before := time.Now()
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "hi"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	messages := sess.Messages()
	if len(messages) != 1 {
		t.Fatalf("Messages() = %+v, want 1 entry", messages)
	}
	at := messages[0].TS
	if at == nil {
		t.Fatal("Messages()[0].TS = nil, want the time of the entry")
	}
	if at.Before(before) || at.After(time.Now()) {
		t.Fatalf("Messages()[0].TS = %v, want a time from %v to now", at, before)
	}
}
func TestSessionBranching(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	first, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "root"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "branch-a"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.Navigate(first.ID); err != nil {
		t.Fatalf("Navigate() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "branch-b"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	messages := sess.Messages()
	if len(messages) != 2 {
		t.Fatalf("Messages() = %+v, want 2 entries", messages)
	}
	if messages[1].Content != "branch-b" {
		t.Fatalf("active branch tail = %q, want branch-b", messages[1].Content)
	}
	if _, err := sess.Navigate("missing-id"); err == nil {
		t.Fatal("Navigate() expected error for unknown id")
	}
}

func TestSessionCompaction(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "old-1"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "old-2"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	kept, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "kept"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.Append(session.EntryCompaction, session.Compaction{
		Summary:  "summary of old work",
		Boundary: kept.ID,
	}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}

	messages := sess.Messages()
	want := []string{"summary of old work", "kept"}
	if len(messages) != len(want) {
		t.Fatalf("Messages() = %+v, want %v", messages, want)
	}
	for i, text := range want {
		if messages[i].Content != text {
			t.Fatalf("Messages()[%d] = %q, want %q", i, messages[i].Content, text)
		}
	}
}

func TestSessionModelChange(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	if got := sess.Model(); got != "" {
		t.Fatalf("Model() = %q, want empty", got)
	}
	if _, err := sess.Append(session.EntryModelChange, session.ModelChange{Model: "qwen-flash"}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if got := sess.Model(); got != "qwen-flash" {
		t.Fatalf("Model() = %q, want qwen-flash", got)
	}
}

func TestSessionOpenRejectsCorruptFile(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte("{\"id\":\"a\"}\nnot json\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	_, err := session.Open(path)
	if err == nil {
		t.Fatal("Open() expected error for corrupt file")
	}
	if !strings.Contains(err.Error(), "line 2") {
		t.Fatalf("error = %v, want it to name line 2", err)
	}
}

func TestSessionOpenRepairsTornTail(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "session.jsonl")
	good := `{"id":"a","ts":"2026-01-01T00:00:00Z","type":"message","payload":{"role":"user","content":"kept"}}` + "\n"
	cases := []struct {
		name string
		tail string
		want []string
	}{
		{name: "torn fragment is cut", tail: `{"id":"b","type":"message","payload":{"role":"user","content":"tor`, want: []string{"kept"}},
		{name: "complete line without terminator is kept", tail: `{"id":"b","parent":"a","ts":"2026-01-01T00:00:00Z","type":"message","payload":{"role":"user","content":"last"}}`, want: []string{"kept", "last"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(good+tc.tail), 0o600); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}

			sess, err := session.Open(path)
			if err != nil {
				t.Fatalf("Open() error = %v", err)
			}
			defer func() { _ = sess.Close() }()

			messages := sess.Messages()
			if len(messages) != len(tc.want) {
				t.Fatalf("Messages() = %+v, want %v", messages, tc.want)
			}
			for i, text := range tc.want {
				if messages[i].Content != text {
					t.Fatalf("Messages()[%d] = %q, want %q", i, messages[i].Content, text)
				}
			}

			if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "after"}); err != nil {
				t.Fatalf("AppendMessage() error = %v", err)
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			if lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n"); len(lines) != len(tc.want)+1 {
				t.Fatalf("file has %d lines, want %d:\n%s", len(lines), len(tc.want)+1, raw)
			}
		})
	}
}

func TestSessionMessagesCompleteToolCalls(t *testing.T) {
	t.Parallel()

	assistant := provider.Message{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{
		{ID: "a", Name: "read"}, {ID: "b", Name: "grep"},
	}}
	cases := []struct {
		name string
		in   []provider.Message
		want []string
	}{
		{name: "answered calls pass through", in: []provider.Message{
			assistant,
			{Role: provider.RoleTool, ToolCallID: "a", Name: "read", Content: "ok-a"},
			{Role: provider.RoleTool, ToolCallID: "b", Name: "grep", Content: "ok-b"},
		}, want: []string{"", "ok-a", "ok-b"}},
		{name: "unanswered call gets a stand-in result", in: []provider.Message{
			assistant,
			{Role: provider.RoleTool, ToolCallID: "a", Name: "read", Content: "ok-a"},
		}, want: []string{"", "ok-a", "[interrupted: no result was recorded for this call]"}},
		{name: "orphan tool result is dropped", in: []provider.Message{
			{Role: provider.RoleUser, Content: "hi"},
			{Role: provider.RoleTool, ToolCallID: "zz", Name: "read", Content: "stray"},
			{Role: provider.RoleAssistant, Content: "done"},
		}, want: []string{"hi", "done"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sess := openTemp(t)
			defer func() { _ = sess.Close() }()
			for _, msg := range tc.in {
				if _, err := sess.AppendMessage(msg); err != nil {
					t.Fatalf("AppendMessage() error = %v", err)
				}
			}

			got := sess.Messages()
			if len(got) != len(tc.want) {
				t.Fatalf("Messages() = %+v, want %d entries", got, len(tc.want))
			}
			for i, content := range tc.want {
				if got[i].Content != content {
					t.Fatalf("Messages()[%d] = %+v, want content %q", i, got[i], content)
				}
			}
		})
	}
}

func TestSessionConcurrentAppendsStayOnOneBranch(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	const writers, each = 4, 25
	var wg sync.WaitGroup
	for w := 0; w < writers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if w%2 == 0 {
					_, _ = sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "m"})
					continue
				}
				_ = sess.Messages()
				_, _ = sess.Append(session.EntryModelChange, session.ModelChange{Model: "x"})
			}
		}(w)
	}
	wg.Wait()

	if got := len(sess.Branch()); got != writers*each {
		t.Fatalf("Branch() = %d entries, want %d", got, writers*each)
	}
}

func TestSessionTwoHandlesAppendWithoutOverwriting(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "session.jsonl")
	first, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() first error = %v", err)
	}
	defer func() { _ = first.Close() }()
	if _, err := first.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "one"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	second, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() second error = %v", err)
	}
	if _, err := second.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "two"}); err != nil {
		t.Fatalf("AppendMessage() second error = %v", err)
	}
	if _, err := first.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "three"}); err != nil {
		t.Fatalf("AppendMessage() third error = %v", err)
	}
	_ = second.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	for _, text := range []string{"one", "two", "three"} {
		if !strings.Contains(string(raw), text) {
			t.Fatalf("file lost %q:\n%s", text, raw)
		}
	}
	if lines := strings.Count(string(raw), "\n"); lines != 3 {
		t.Fatalf("file has %d lines, want 3:\n%s", lines, raw)
	}
}

func TestLatestPicksNewestOfFamily(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	touch(t, dir, "proj-aaa-20260101-000000.000.jsonl", time.Unix(1000, 0))
	touch(t, dir, "proj-aaa-20260102-000000.000.jsonl", time.Unix(2000, 0))
	touch(t, dir, "other-bbb-20260103-000000.000.jsonl", time.Unix(3000, 0))
	touch(t, dir, "proj-aaa-notes.txt", time.Unix(4000, 0))

	got, found, err := session.Latest(dir, "proj-aaa")
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if !found {
		t.Fatal("Latest() found = false, want the family to be found")
	}
	if filepath.Base(got) != "proj-aaa-20260102-000000.000.jsonl" {
		t.Fatalf("Latest() = %s, want the newest file of the family", got)
	}

	missing, found, err := session.Latest(dir, "nothing-here")
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if found || missing != "" {
		t.Fatalf("Latest() = %q, %v, want an empty result for an empty family", missing, found)
	}

	absent, found, err := session.Latest(filepath.Join(dir, "no-such-dir"), "proj")
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if found || absent != "" {
		t.Fatalf("Latest() = %q, %v, want no result for a missing directory", absent, found)
	}
}

func touch(t *testing.T, dir, name string, modTime time.Time) {
	t.Helper()

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	if err := os.Chtimes(path, modTime, modTime); err != nil {
		t.Fatalf("Chtimes() error = %v", err)
	}
}

func openTemp(t *testing.T) *session.Session {
	t.Helper()

	sess, err := session.Open(filepath.Join(t.TempDir(), "session.jsonl"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	return sess
}

func TestSessionFileAppearsWithFirstEntry(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "nested", "session.jsonl")

	sess, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want no file for a session that wrote nothing", path, statErr)
	}

	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "first"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	info, statErr := os.Stat(path)
	if statErr != nil {
		t.Fatalf("Stat(%s) after the first entry = %v", path, statErr)
	}
	if info.Size() == 0 {
		t.Fatal("the session file is empty after the first entry")
	}

	reopened, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() reopened error = %v", err)
	}
	defer func() { _ = reopened.Close() }()

	if got := len(reopened.Messages()); got != 1 {
		t.Fatalf("messages = %d, want the one entry written", got)
	}
}

func TestSessionDelete(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	prefix := "proj-abcd"
	active := writeFamilyFile(t, dir, prefix+"-1.jsonl")
	picked := writeFamilyFile(t, dir, prefix+"-2.jsonl")
	foreign := writeFamilyFile(t, dir, "other-1.jsonl")

	tests := []struct {
		name    string
		path    string
		wantErr string
	}{
		{name: "a file of the family goes", path: picked},
		{name: "the open session is refused", path: active, wantErr: "open session"},
		{name: "a file of another family is refused", path: foreign, wantErr: "does not belong"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deleted, err := session.Delete(dir, prefix, tc.path, active)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Delete(%s) error = %v", tc.path, err)
			case tc.wantErr == "" && deleted != tc.path:
				t.Fatalf("Delete(%s) = %s, want the deleted path", tc.path, deleted)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("Delete(%s) = %s, want an error saying %s", tc.path, deleted, tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("Delete(%s) error = %v, want it to say %s", tc.path, err, tc.wantErr)
			}
		})
	}

	if _, statErr := os.Stat(picked); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want the deleted file gone", picked, statErr)
	}
	if _, statErr := os.Stat(active); statErr != nil {
		t.Fatalf("Stat(%s) = %v, want the open session kept", active, statErr)
	}

	restored := writeFamilyFile(t, dir, prefix+"-3.jsonl")
	removed, err := session.DeleteAll(dir, prefix, active)
	if err != nil {
		t.Fatalf("DeleteAll() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("DeleteAll() removed = %d, want one file", removed)
	}
	if _, statErr := os.Stat(restored); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want it deleted", restored, statErr)
	}
	if _, statErr := os.Stat(active); statErr != nil {
		t.Fatalf("Stat(%s) = %v, want the open session kept by DeleteAll", active, statErr)
	}
	if _, statErr := os.Stat(foreign); statErr != nil {
		t.Fatalf("Stat(%s) = %v, want a file of another family kept", foreign, statErr)
	}
}

// writeFamilyFile gives one name of the session directory its first entry, which
// is the moment a session file comes to life.
func writeFamilyFile(t *testing.T, dir, name string) string {
	t.Helper()

	path := filepath.Join(dir, name)
	sess, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", path, err)
	}
	defer func() { _ = sess.Close() }()

	msg := provider.Message{Role: provider.RoleUser, Content: "one"}
	if _, err := sess.AppendMessage(msg); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	return path
}
