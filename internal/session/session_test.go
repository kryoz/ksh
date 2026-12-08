package session_test

import (
	"os"
	"path/filepath"
	"strings"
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
