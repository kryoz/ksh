package session_test

import (
	"database/sql"
	"encoding/json"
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

func TestSessionTruncateTo(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	first, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "keep"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "drop-1"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "drop-2"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	removed, err := sess.TruncateTo(first.ID)
	if err != nil {
		t.Fatalf("TruncateTo() error = %v", err)
	}
	if removed != 2 {
		t.Fatalf("TruncateTo() removed = %d, want 2", removed)
	}
	messages := sess.Messages()
	if len(messages) != 1 || messages[0].Content != "keep" {
		t.Fatalf("Messages() after truncate = %+v, want only keep", messages)
	}
	if messages[0].EntryID != first.ID {
		t.Fatalf("Messages()[0].EntryID = %q, want %q", messages[0].EntryID, first.ID)
	}
	if sess.Current().ID != first.ID {
		t.Fatalf("Current() after truncate = %q, want %q", sess.Current().ID, first.ID)
	}

	// The cut survives a reopen: the dropped entries are gone from the file,
	// and a new append continues from the kept message.
	reopened, err := session.Open(sess.Path())
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	if got := reopened.Messages(); len(got) != 1 {
		t.Fatalf("Messages() after reopen = %+v, want only keep", got)
	}
	if _, err := reopened.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "new branch"}); err != nil {
		t.Fatalf("AppendMessage() after reopen error = %v", err)
	}
	if got := reopened.Messages(); len(got) != 2 || got[1].Content != "new branch" {
		t.Fatalf("Messages() after new append = %+v, want keep + new branch", got)
	}
	_ = reopened.Close()
}

func TestSessionTruncateToErrors(t *testing.T) {
	t.Parallel()

	sess := openTemp(t)
	defer func() { _ = sess.Close() }()

	first, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "only"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if _, err := sess.TruncateTo("missing-id"); err == nil {
		t.Fatal("TruncateTo() expected error for unknown id")
	}
	if _, err := sess.TruncateTo(first.ID); err == nil {
		t.Fatal("TruncateTo() expected error for the tip")
	}
	if change, err := sess.Append(session.EntryModelChange, session.ModelChange{Model: "m"}); err != nil {
		t.Fatalf("Append() error = %v", err)
	} else if _, err := sess.TruncateTo(change.ID); err == nil {
		t.Fatal("TruncateTo() expected error for a non-message entry")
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
			reopened, err := session.Open(sess.Path())
			if err != nil {
				t.Fatalf("Open() reopened error = %v", err)
			}
			defer func() { _ = reopened.Close() }()
			if got := len(reopened.Messages()); got != len(tc.want)+1 {
				t.Fatalf("reopened messages = %d, want %d (kept entries plus the append)", got, len(tc.want)+1)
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
	secondEntry, err := second.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "two"})
	if err != nil {
		t.Fatalf("AppendMessage() second error = %v", err)
	}
	if _, err := first.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "three"}); err != nil {
		t.Fatalf("AppendMessage() third error = %v", err)
	}
	_ = second.Close()

	reopened, err := session.Open(path)
	if err != nil {
		t.Fatalf("Open() reopened error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	messages := reopened.Messages()
	if len(messages) != 2 || messages[0].Content != "one" || messages[1].Content != "three" {
		t.Fatalf("Messages() = %+v, want the first handle's chain one, three", messages)
	}
	if _, err := reopened.Navigate(secondEntry.ID); err != nil {
		t.Fatalf("Navigate() to the second handle's entry error = %v", err)
	}
	messages = reopened.Messages()
	if len(messages) != 2 || messages[0].Content != "one" || messages[1].Content != "two" {
		t.Fatalf("Messages() after Navigate = %+v, want the second handle's chain one, two", messages)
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
	dbPath := strings.TrimSuffix(path, ".jsonl") + ".db"
	info, statErr := os.Stat(dbPath)
	if statErr != nil {
		t.Fatalf("Stat(%s) after the first entry = %v", dbPath, statErr)
	}
	if info.Size() == 0 {
		t.Fatal("the session database is empty after the first entry")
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
	return sess.Path()
}

func TestFamilyOf(t *testing.T) {
	t.Parallel()

	dir, prefix := session.FamilyOf(filepath.Join("/tmp", "proj-aaa-20260101-000000.000.db"))
	if dir != "/tmp" || prefix != "proj-aaa" {
		t.Fatalf("FamilyOf(stamped .db) = %q, %q, want /tmp, proj-aaa", dir, prefix)
	}
	_, prefix = session.FamilyOf(filepath.Join("/tmp", "proj-aaa-20260101-000000.000.jsonl"))
	if prefix != "proj-aaa" {
		t.Fatalf("FamilyOf(stamped .jsonl) prefix = %q, want proj-aaa", prefix)
	}
	_, prefix = session.FamilyOf(filepath.Join("/tmp", "session.jsonl"))
	if prefix != "session" {
		t.Fatalf("FamilyOf(unstamped) prefix = %q, want session", prefix)
	}
}

func TestFamilySkipsRecallIndex(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	const sessionName = "proj-aaa-20260101-000000.000.db"
	const indexName = "proj-aaa-20260102-000000.000.idx.db"
	touch(t, dir, sessionName, time.Unix(1000, 0))
	touch(t, dir, indexName, time.Unix(2000, 0))

	latest, found, err := session.Latest(dir, "proj-aaa")
	if err != nil {
		t.Fatalf("Latest() error = %v", err)
	}
	if !found || filepath.Base(latest) != sessionName {
		t.Fatalf("Latest() = %q, %v, want %s", latest, found, sessionName)
	}
	summaries, err := session.List(dir, "proj-aaa", "")
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(summaries) != 1 || filepath.Base(summaries[0].Path) != sessionName {
		t.Fatalf("List() = %+v, want only %s", summaries, sessionName)
	}
	if _, err := session.FamilyPath(dir, "proj-aaa", filepath.Join(dir, indexName)); err == nil {
		t.Fatal("FamilyPath() accepted the recall index as a session")
	}
	removed, err := session.DeleteAll(dir, "proj-aaa", "")
	if err != nil {
		t.Fatalf("DeleteAll() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("DeleteAll() removed %d files, want only the session", removed)
	}
}

func TestLegacyMigrationMergesExistingDatabase(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "session.db")
	jsonlPath := filepath.Join(dir, "session.jsonl")

	seed, err := session.Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", dbPath, err)
	}
	for _, text := range []string{"one", "two"} {
		if _, err := seed.AppendMessage(provider.Message{Role: provider.RoleUser, Content: text}); err != nil {
			t.Fatalf("AppendMessage() error = %v", err)
		}
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	writeJSONLFromDB(t, dbPath, jsonlPath)

	// A newer handle appends to the database only: the legacy copy is stale.
	newer, err := session.Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", dbPath, err)
	}
	if _, err := newer.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "three"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	_ = newer.Close()

	legacy, err := session.Open(jsonlPath)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", jsonlPath, err)
	}
	if _, err := legacy.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "four"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	if legacy.Path() != dbPath {
		t.Fatalf("Path() = %q, want the migrated database %q", legacy.Path(), dbPath)
	}
	_ = legacy.Close()
	if _, err := os.Stat(jsonlPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want the legacy file removed after migration", jsonlPath, err)
	}

	reopened, err := session.Open(dbPath)
	if err != nil {
		t.Fatalf("Open(%s) error = %v", dbPath, err)
	}
	defer func() { _ = reopened.Close() }()
	got := messageContents(reopened.Messages())
	want := []string{"one", "two", "three", "four"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("Messages() = %v, want %v", got, want)
	}
}

// writeJSONLFromDB copies the rows of a session database into a legacy JSONL
// file, the state a crash between migration and cleanup leaves on disk.
func writeJSONLFromDB(t *testing.T, dbPath, jsonlPath string) {
	t.Helper()

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("opening %s: %v", dbPath, err)
	}
	defer func() { _ = db.Close() }()
	rows, err := db.Query(`SELECT id, parent, ts, type, payload FROM entries ORDER BY seq`)
	if err != nil {
		t.Fatalf("reading entries: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var lines []string
	for rows.Next() {
		var entry session.Entry
		var ts string
		if err := rows.Scan(&entry.ID, &entry.Parent, &ts, &entry.Type, &entry.Payload); err != nil {
			t.Fatalf("scanning entry: %v", err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			t.Fatalf("parsing time %q: %v", ts, err)
		}
		entry.TS = parsed
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("encoding entry: %v", err)
		}
		lines = append(lines, string(raw))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("reading entries: %v", err)
	}
	if err := os.WriteFile(jsonlPath, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", jsonlPath, err)
	}
}

func messageContents(messages []provider.Message) []string {
	contents := make([]string, 0, len(messages))
	for _, msg := range messages {
		contents = append(contents, msg.Content)
	}
	return contents
}
