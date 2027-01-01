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

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestSessionAppendAndReopen(t *testing.T) {
	t.Parallel()

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	handle := sess.Handle()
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

	reopened, err := session.Open(handle)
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
	reopened, err := session.Open(sess.Handle())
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

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	handle := sess.Handle()
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "one"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}

	second, err := session.Open(handle)
	if err != nil {
		t.Fatalf("Open() second error = %v", err)
	}
	secondEntry, err := second.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "two"})
	if err != nil {
		t.Fatalf("AppendMessage() second error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "three"}); err != nil {
		t.Fatalf("AppendMessage() third error = %v", err)
	}
	_ = second.Close()
	_ = sess.Close()

	reopened, err := session.Open(handle)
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

func TestConcurrentSessionsShareOneDatabase(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "project.db")
	first, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	second, err := session.New(dbPath, "research")
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	const each = 15
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, sess := range []*session.Session{first, second} {
		wg.Add(1)
		go func(sess *session.Session) {
			defer wg.Done()
			for i := 0; i < each; i++ {
				if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "m"}); err != nil {
					errs <- err
					return
				}
			}
		}(sess)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent append error = %v", err)
	}

	for _, sess := range []*session.Session{first, second} {
		handle := sess.Handle()
		_ = sess.Close()
		reopened, err := session.Open(handle)
		if err != nil {
			t.Fatalf("Open(%s) error = %v", handle, err)
		}
		if got := len(reopened.Branch()); got != each {
			t.Fatalf("session %s branch = %d entries, want %d", handle, got, each)
		}
		_ = reopened.Close()
	}
}

func TestLatestAndListSessions(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "project.db")
	if _, found, err := session.Latest(dbPath); err != nil || found {
		t.Fatalf("Latest() on a missing database = found %v, error %v; want no session", found, err)
	}
	older, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if _, err := older.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "older"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	time.Sleep(2 * time.Millisecond)
	newer, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if _, err := newer.Append(session.EntryModelChange, session.ModelChange{Model: "demo"}); err != nil {
		t.Fatalf("Append() error = %v", err)
	}
	if _, err := newer.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "newer"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	child, err := session.New(dbPath, "research")
	if err != nil {
		t.Fatalf("New(child) error = %v", err)
	}
	if _, err := child.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "child"}); err != nil {
		t.Fatalf("AppendMessage(child) error = %v", err)
	}

	latest, found, err := session.Latest(dbPath)
	if err != nil || !found {
		t.Fatalf("Latest() = %q, %v, %v; want the newest main session", latest, found, err)
	}
	if latest != newer.Handle() {
		t.Fatalf("Latest() = %q, want %q", latest, newer.Handle())
	}

	summaries, err := session.List(dbPath, older.Handle())
	if err != nil {
		t.Fatalf("List() error = %v", err)
	}
	if len(summaries) != 2 {
		t.Fatalf("List() = %+v, want two main sessions", summaries)
	}
	if summaries[0].Path != newer.Handle() {
		t.Fatalf("List() = %+v, want newest first", summaries)
	}
	if summaries[0].Path != newer.Handle() || summaries[0].Messages != 1 || summaries[0].FirstText != "newer" || summaries[0].Model != "demo" {
		t.Fatalf("newest summary = %+v", summaries[0])
	}
	if summaries[1].Path != older.Handle() || !summaries[1].Active {
		t.Fatalf("older summary = %+v, want it marked active", summaries[1])
	}
	for _, summary := range summaries {
		if summary.Path == child.Handle() {
			t.Fatalf("List() included the child session %+v", summary)
		}
	}
	_ = older.Close()
	_ = newer.Close()
	_ = child.Close()
}

func TestListPage(t *testing.T) {
	t.Parallel()
	dbPath := filepath.Join(t.TempDir(), "project.db")
	var handles []string
	for _, content := range []string{"one", "two", "three"} {
		sess, err := session.New(dbPath, session.KindMain)
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: content}); err != nil {
			t.Fatalf("AppendMessage() error = %v", err)
		}
		handles = append(handles, sess.Handle())
		_ = sess.Close()
		time.Sleep(2 * time.Millisecond)
	}
	page, total, err := session.ListPage(dbPath, "", 0, 2)
	if err != nil {
		t.Fatalf("ListPage() error = %v", err)
	}
	if total != 3 || len(page) != 2 || page[0].Path != handles[2] || page[1].Path != handles[1] {
		t.Fatalf("ListPage(0, 2) = %+v, total %d; want the two newest", page, total)
	}
	page, total, err = session.ListPage(dbPath, "", 2, 2)
	if err != nil {
		t.Fatalf("ListPage(2, 2) error = %v", err)
	}
	if total != 3 || len(page) != 1 || page[0].Path != handles[0] {
		t.Fatalf("ListPage(2, 2) = %+v, total %d; want the oldest alone", page, total)
	}
	page, _, err = session.ListPage(dbPath, "", 3, 2)
	if err != nil || len(page) != 0 {
		t.Fatalf("ListPage(3, 2) = %+v, %v; want an empty page", page, err)
	}
	if _, _, err := session.ListPage(dbPath, "", -1, 2); err == nil {
		t.Fatal("ListPage(-1, 2) = no error, want a negative offset refused")
	}
	all, total, err := session.ListPage(dbPath, "", 0, 0)
	if err != nil || total != 3 || len(all) != 3 {
		t.Fatalf("ListPage(0, 0) = %+v, total %d, %v; want the whole family", all, total, err)
	}
}

func TestSessionFileAppearsWithFirstEntry(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "nested", "project.db")
	sess, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	if _, statErr := os.Stat(dbPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("Stat(%s) = %v, want no file for a session that wrote nothing", dbPath, statErr)
	}

	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "first"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	info, statErr := os.Stat(dbPath)
	if statErr != nil {
		t.Fatalf("Stat(%s) after the first entry = %v", dbPath, statErr)
	}
	if info.Size() == 0 {
		t.Fatal("the session database is empty after the first entry")
	}

	reopened, err := session.Open(sess.Handle())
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

	dbPath := filepath.Join(t.TempDir(), "project.db")
	active, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if _, err := active.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "active"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	picked, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New(picked) error = %v", err)
	}
	if _, err := picked.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "picked"}); err != nil {
		t.Fatalf("AppendMessage(picked) error = %v", err)
	}
	foreign, err := session.New(filepath.Join(t.TempDir(), "other.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New(foreign) error = %v", err)
	}
	if _, err := foreign.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "foreign"}); err != nil {
		t.Fatalf("AppendMessage(foreign) error = %v", err)
	}

	tests := []struct {
		name    string
		ref     string
		wantErr string
	}{
		{name: "a session of the database goes", ref: picked.Handle()},
		{name: "the open session is refused", ref: active.Handle(), wantErr: "open session"},
		{name: "a session of another database is refused", ref: foreign.Handle(), wantErr: "does not belong"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			deleted, err := session.Delete(dbPath, tc.ref, active.Handle())
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("Delete(%s) error = %v", tc.ref, err)
			case tc.wantErr == "" && deleted != tc.ref:
				t.Fatalf("Delete(%s) = %s, want the deleted handle", tc.ref, deleted)
			case tc.wantErr != "" && err == nil:
				t.Fatalf("Delete(%s) = %s, want an error saying %s", tc.ref, deleted, tc.wantErr)
			case tc.wantErr != "" && !strings.Contains(err.Error(), tc.wantErr):
				t.Fatalf("Delete(%s) error = %v, want it to say %s", tc.ref, err, tc.wantErr)
			}
		})
	}

	if _, err := session.Open(picked.Handle()); err == nil {
		t.Fatal("Open() of a deleted session succeeded")
	}
	restored, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New(restored) error = %v", err)
	}
	if _, err := restored.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "restored"}); err != nil {
		t.Fatalf("AppendMessage(restored) error = %v", err)
	}
	child, err := session.New(dbPath, "research")
	if err != nil {
		t.Fatalf("New(child) error = %v", err)
	}
	if _, err := child.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "child"}); err != nil {
		t.Fatalf("AppendMessage(child) error = %v", err)
	}

	removed, err := session.DeleteAll(dbPath, active.Handle())
	if err != nil {
		t.Fatalf("DeleteAll() error = %v", err)
	}
	if removed != 1 {
		t.Fatalf("DeleteAll() removed = %d, want the one closed main session", removed)
	}
	if _, err := session.Open(restored.Handle()); err == nil {
		t.Fatal("Open() of a session deleted by DeleteAll succeeded")
	}
	if _, err := session.Open(active.Handle()); err != nil {
		t.Fatalf("Open() of the active session error = %v", err)
	}
	if _, err := session.Open(child.Handle()); err != nil {
		t.Fatalf("Open() of the child session error = %v", err)
	}
	_ = active.Close()
	_ = foreign.Close()
	_ = restored.Close()
	_ = child.Close()
}

func TestResolveSessionReferences(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "project.db")
	sess, err := session.New(dbPath, session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if _, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "one"}); err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	for _, ref := range []string{sess.Handle(), sess.ID()} {
		got, err := session.Resolve(dbPath, ref)
		if err != nil {
			t.Fatalf("Resolve(%q) error = %v", ref, err)
		}
		if got != sess.Handle() {
			t.Fatalf("Resolve(%q) = %q, want %q", ref, got, sess.Handle())
		}
	}
	foreign, err := session.New(filepath.Join(t.TempDir(), "other.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New(foreign) error = %v", err)
	}
	if _, err := foreign.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "x"}); err != nil {
		t.Fatalf("AppendMessage(foreign) error = %v", err)
	}
	if _, err := session.Resolve(dbPath, foreign.Handle()); err == nil {
		t.Fatal("Resolve accepted a handle of another project")
	}
	if _, err := session.Resolve(dbPath, filepath.Join(t.TempDir(), "missing.db")); err == nil {
		t.Fatal("Resolve accepted a missing file")
	}
	_ = foreign.Close()
}

func TestHandleRoundTrip(t *testing.T) {
	t.Parallel()

	dbPath := "/tmp/home#1/sessions/proj-abcd1234.db"
	handle := session.Handle(dbPath, "1700000000000000000-abc123")
	gotPath, gotID, ok := session.ParseHandle(handle)
	if !ok || gotPath != dbPath || gotID != "1700000000000000000-abc123" {
		t.Fatalf("ParseHandle(%q) = %q, %q, %v", handle, gotPath, gotID, ok)
	}
	if _, _, ok := session.ParseHandle("/tmp/no-id.db"); ok {
		t.Fatal("ParseHandle accepted a path without an id")
	}
}

func TestProjectDatabasePathIsPerRoot(t *testing.T) {
	t.Parallel()

	globalDir := t.TempDir()
	first := session.ProjectDBPath(globalDir, "/work/alpha")
	second := session.ProjectDBPath(globalDir, "/work/beta")
	if first == second {
		t.Fatal("two projects share one session database")
	}
	if filepath.Base(first) != session.FamilyPrefix("/work/alpha")+".db" {
		t.Fatalf("ProjectDBPath() = %q, want the family prefix database", first)
	}
	if !strings.HasPrefix(first, filepath.Join(globalDir, "sessions")+string(os.PathSeparator)) {
		t.Fatalf("ProjectDBPath() = %q, want it under the sessions directory", first)
	}
}

func openTemp(t *testing.T) *session.Session {
	t.Helper()

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return sess
}

func TestMigrateLegacyFiles(t *testing.T) {
	t.Parallel()

	rootA := t.TempDir()
	rootB := t.TempDir()
	globalDir := t.TempDir()
	sessionsDir := filepath.Join(globalDir, "sessions")
	if err := os.MkdirAll(filepath.Join(sessionsDir, "research"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.MkdirAll(filepath.Join(sessionsDir, "advisor"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	prefixA := session.FamilyPrefix(rootA)
	prefixB := session.FamilyPrefix(rootB)
	hashA := prefixA[strings.LastIndex(prefixA, "-")+1:]
	mainJSONL := filepath.Join(sessionsDir, prefixA+"-20260102-000000.000.jsonl")
	mainDB := filepath.Join(sessionsDir, prefixA+"-20260102-000000.000.db")
	childPath := filepath.Join(sessionsDir, "research", "research-"+hashA+"-20260103-000000.000.jsonl")
	advisorPath := filepath.Join(sessionsDir, "advisor", prefixA+"-20260102-000000.000-advisor.jsonl")
	mainB := filepath.Join(sessionsDir, prefixB+"-20260105-000000.000.jsonl")
	orphan := filepath.Join(sessionsDir, "research", "research-deadbeef-20260104-000000.000.jsonl")

	writeLegacyJSONL(t, mainJSONL, legacyEntry("m1", "", "2026-01-01T00:00:00Z", "main one"))
	writeLegacyDB(t, mainDB, []session.Entry{
		legacyEntry("m1", "", "2026-01-01T00:00:00Z", "main one"),
		legacyEntry("m2", "m1", "2026-01-02T00:00:00Z", "main two"),
		legacyEntry("m3", "m2", "2026-01-03T00:00:00Z", "main three"),
	})
	writeLegacyJSONL(t, childPath, legacyEntry("c1", "", "2026-01-03T00:00:00Z", "child"))
	writeLegacyJSONL(t, advisorPath, legacyEntry("a1", "", "2026-01-02T00:00:00Z", "advice"))
	writeLegacyJSONL(t, mainB, legacyEntry("b1", "", "2026-01-05T00:00:00Z", "B one"))
	writeLegacyJSONL(t, orphan, legacyEntry("o1", "", "2026-01-04T00:00:00Z", "orphan"))
	if err := os.WriteFile(strings.TrimSuffix(mainDB, ".db")+".idx.db", []byte("stale index"), 0o600); err != nil {
		t.Fatalf("WriteFile(index) error = %v", err)
	}

	dry, err := session.Migrate(globalDir, true)
	if err != nil {
		t.Fatalf("Migrate(dry) error = %v", err)
	}
	if !dry.DryRun || dry.Projects != 2 || dry.Sessions != 4 || dry.Entries != 6 || dry.Files != 6 || dry.Skipped != 1 {
		t.Fatalf("dry report = %+v, want 2 projects, 4 sessions, 6 entries, 6 files and 1 skipped", dry)
	}
	for _, root := range []string{rootA, rootB} {
		if _, err := os.Stat(session.ProjectDBPath(globalDir, root)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("dry run created the project database for %s: %v", root, err)
		}
	}
	if _, err := os.Stat(mainDB); err != nil {
		t.Fatalf("dry run removed %s: %v", mainDB, err)
	}

	report, err := session.Migrate(globalDir, false)
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if report.Projects != 2 || report.Sessions != 4 || report.Entries != 6 || report.Files != 6 || report.Skipped != 1 {
		t.Fatalf("report = %+v, want 2 projects, 4 sessions, 6 entries, 6 files and 1 skipped", report)
	}
	for _, gone := range []string{mainJSONL, mainDB, strings.TrimSuffix(mainDB, ".db") + ".idx.db", childPath, advisorPath, mainB} {
		if _, err := os.Stat(gone); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy file %s was not removed: %v", gone, err)
		}
	}
	if _, err := os.Stat(orphan); err != nil {
		t.Fatalf("orphan child session %s was touched: %v", orphan, err)
	}

	dbPathA := session.ProjectDBPath(globalDir, rootA)
	migrated, err := session.Open(mainDB)
	if err != nil {
		t.Fatalf("Open(legacy path) error = %v", err)
	}
	got := messageContents(migrated.Messages())
	want := []string{"main one", "main two", "main three"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("migrated messages = %v, want %v", got, want)
	}
	stamp := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	if !migrated.Stamp().Equal(stamp) {
		t.Fatalf("migrated stamp = %v, want %v", migrated.Stamp(), stamp)
	}
	if migrated.LegacyName() != filepath.Base(mainDB) {
		t.Fatalf("legacy name = %q, want %q", migrated.LegacyName(), filepath.Base(mainDB))
	}
	_ = migrated.Close()

	child, err := session.Open(session.Handle(dbPathA, "research-"+hashA+"-20260103-000000.000"))
	if err != nil {
		t.Fatalf("Open(child) error = %v", err)
	}
	if child.Kind() != "research" || len(child.Messages()) != 1 {
		t.Fatalf("child session = kind %q, %d messages", child.Kind(), len(child.Messages()))
	}
	_ = child.Close()
	advisor, err := session.Open(session.Handle(dbPathA, prefixA+"-20260102-000000.000-advisor"))
	if err != nil {
		t.Fatalf("Open(advisor) error = %v", err)
	}
	if advisor.Kind() != session.KindAdvisor || len(advisor.Messages()) != 1 {
		t.Fatalf("advisor session = kind %q, %d messages", advisor.Kind(), len(advisor.Messages()))
	}
	_ = advisor.Close()

	projectB, err := session.Open(mainB)
	if err != nil {
		t.Fatalf("Open(B legacy path) error = %v", err)
	}
	if got := messageContents(projectB.Messages()); len(got) != 1 || got[0] != "B one" {
		t.Fatalf("project B messages = %v, want B one", got)
	}
	_ = projectB.Close()

	again, err := session.Migrate(globalDir, false)
	if err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}
	if again.Projects != 0 || again.Sessions != 0 || again.Entries != 0 || again.Files != 0 || again.Skipped != 1 {
		t.Fatalf("second report = %+v, want nothing left to migrate and the orphan still skipped", again)
	}
}

func TestMigrateContinuesPastCorruptLegacyJSONL(t *testing.T) {
	t.Parallel()

	rootA := t.TempDir()
	rootB := t.TempDir()
	globalDir := t.TempDir()
	sessionsDir := filepath.Join(globalDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	prefixA := session.FamilyPrefix(rootA)
	corrupt := filepath.Join(sessionsDir, prefixA+"-20260101-000000.000.jsonl")
	good := `{"id":"a","ts":"2026-01-01T00:00:00Z","type":"message","payload":{"role":"user","content":"kept"}}` + "\n"
	if err := os.WriteFile(corrupt, []byte(good+"not json\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	prefixB := session.FamilyPrefix(rootB)
	cleanPath := filepath.Join(sessionsDir, prefixB+"-20260102-000000.000.jsonl")
	writeLegacyJSONL(t, cleanPath, legacyEntry("b1", "", "2026-01-02T00:00:00Z", "clean"))

	report, err := session.Migrate(globalDir, false)
	if err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	if report.Failed != 1 || len(report.Problems) != 1 || !strings.Contains(report.Problems[0], "line 2") {
		t.Fatalf("report = %+v, want one failed corrupt file naming line 2", report)
	}
	if report.Projects != 1 || report.Sessions != 1 || report.Entries != 1 || report.Files != 1 {
		t.Fatalf("report = %+v, want the clean project migrated", report)
	}
	if _, statErr := os.Stat(corrupt); statErr != nil {
		t.Fatalf("corrupt legacy file was removed: %v", statErr)
	}
	if _, statErr := os.Stat(session.ProjectDBPath(globalDir, rootA)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("corrupt project database was created: %v", statErr)
	}
	if _, statErr := os.Stat(cleanPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("clean legacy file was not removed: %v", statErr)
	}
	migrated, err := session.Open(session.Handle(session.ProjectDBPath(globalDir, rootB), prefixB+"-20260102-000000.000"))
	if err != nil {
		t.Fatalf("Open(clean) error = %v", err)
	}
	if got := messageContents(migrated.Messages()); len(got) != 1 || got[0] != "clean" {
		t.Fatalf("clean project messages = %v, want clean", got)
	}
	_ = migrated.Close()

	again, err := session.Migrate(globalDir, false)
	if err != nil {
		t.Fatalf("second Migrate() error = %v", err)
	}
	if again.Failed != 1 || again.Projects != 0 || again.Sessions != 0 || again.Files != 0 {
		t.Fatalf("second report = %+v, want the corrupt file still reported", again)
	}
}

func TestMigrateDropsTornTail(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	globalDir := t.TempDir()
	sessionsDir := filepath.Join(globalDir, "sessions")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	prefix := session.FamilyPrefix(root)
	stem := prefix + "-20260101-000000.000"
	good := `{"id":"a","ts":"2026-01-01T00:00:00Z","type":"message","payload":{"role":"user","content":"kept"}}` + "\n"
	tail := `{"id":"b","type":"message","payload":{"role":"user","content":"tor`
	if err := os.WriteFile(filepath.Join(sessionsDir, stem+".jsonl"), []byte(good+tail), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	if _, err := session.Migrate(globalDir, false); err != nil {
		t.Fatalf("Migrate() error = %v", err)
	}
	dbPath := session.ProjectDBPath(globalDir, root)
	migrated, err := session.Open(session.Handle(dbPath, stem))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = migrated.Close() }()
	got := messageContents(migrated.Messages())
	if len(got) != 1 || got[0] != "kept" {
		t.Fatalf("migrated messages = %v, want only the complete line", got)
	}
}

func legacyEntry(id, parent, ts, content string) session.Entry {
	return session.Entry{
		ID:      id,
		Parent:  parent,
		TS:      mustTime(ts),
		Type:    session.EntryMessage,
		Payload: mustJSON(provider.Message{Role: provider.RoleUser, Content: content}),
	}
}

func mustTime(value string) time.Time {
	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		panic(err)
	}
	return parsed
}

func mustJSON(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return raw
}

func writeLegacyJSONL(t *testing.T, path string, entries ...session.Entry) {
	t.Helper()
	lines := make([]string, 0, len(entries))
	for _, entry := range entries {
		raw, err := json.Marshal(entry)
		if err != nil {
			t.Fatalf("encoding entry: %v", err)
		}
		lines = append(lines, string(raw))
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("writing %s: %v", path, err)
	}
}

func writeLegacyDB(t *testing.T, path string, entries []session.Entry) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening %s: %v", path, err)
	}
	defer func() { _ = db.Close() }()
	if _, err := db.Exec(`CREATE TABLE entries (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		parent TEXT NOT NULL DEFAULT '',
		ts TEXT NOT NULL,
		type TEXT NOT NULL,
		payload BLOB NOT NULL
	)`); err != nil {
		t.Fatalf("creating legacy table: %v", err)
	}
	for _, entry := range entries {
		if _, err := db.Exec(`INSERT INTO entries(id, parent, ts, type, payload) VALUES (?, ?, ?, ?, ?)`,
			entry.ID, entry.Parent, entry.TS.Format(time.RFC3339Nano), entry.Type, entry.Payload); err != nil {
			t.Fatalf("inserting legacy entry: %v", err)
		}
	}
}

// TestSessionArtifacts guards the blocks stored beside the messages: they come
// back in append order after a reopen, never enter Messages, and a fork drops
// the ones past the chosen message.
func TestSessionArtifacts(t *testing.T) {
	t.Parallel()

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	first, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "hi"})
	if err != nil {
		t.Fatalf("AppendMessage() first: %v", err)
	}
	if _, err := sess.Append(session.EntryCustom, json.RawMessage(`{"kind":"todo"}`)); err != nil {
		t.Fatalf("Append() todo: %v", err)
	}
	if got := sess.LastMessageID(); got != first.ID {
		t.Fatalf("LastMessageID() = %q, want %q", got, first.ID)
	}
	adv := json.RawMessage(`{"severity":"nit","note":"review","delivered":"tail"}`)
	if _, err := sess.AppendArtifact(protocol.ArtifactAdvisor, first.ID, adv); err != nil {
		t.Fatalf("AppendArtifact() advisor: %v", err)
	}
	if _, err := sess.AppendArtifact("unknown", first.ID, adv); err == nil {
		t.Fatal("AppendArtifact() accepted an unknown kind")
	}
	second, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "answer"})
	if err != nil {
		t.Fatalf("AppendMessage() second: %v", err)
	}
	act := json.RawMessage(`{"call_id":"c1","stream":"head"}`)
	if _, err := sess.AppendArtifact(protocol.ArtifactActivity, second.ID, act); err != nil {
		t.Fatalf("AppendArtifact() activity: %v", err)
	}

	handle := sess.Handle()
	arts := sess.Artifacts()
	if len(arts) != 2 {
		t.Fatalf("Artifacts() = %+v, want 2", arts)
	}
	if arts[0].Kind != protocol.ArtifactAdvisor || arts[0].After != first.ID || string(arts[0].Data) != string(adv) || arts[0].TS == nil {
		t.Fatalf("advisor artifact = %+v", arts[0])
	}
	if arts[1].Kind != protocol.ArtifactActivity || arts[1].After != second.ID || string(arts[1].Data) != string(act) || arts[1].TS == nil {
		t.Fatalf("activity artifact = %+v", arts[1])
	}
	if got := sess.Messages(); len(got) != 2 {
		t.Fatalf("Messages() = %d, want only the two conversation messages", len(got))
	}

	reopened, err := session.Open(handle)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = reopened.Close() }()
	if got := len(reopened.Artifacts()); got != 2 {
		t.Fatalf("reopened Artifacts() = %d, want 2", got)
	}

	removed, err := reopened.TruncateTo(second.ID)
	if err != nil {
		t.Fatalf("TruncateTo() error = %v", err)
	}
	if removed == 0 {
		t.Fatal("TruncateTo() removed nothing")
	}
	if got := reopened.Artifacts(); len(got) != 1 || got[0].Kind != protocol.ArtifactAdvisor {
		t.Fatalf("Artifacts() after fork = %+v, want only the advisor note before the fork", got)
	}
}

func messageContents(messages []provider.Message) []string {
	contents := make([]string, 0, len(messages))
	for _, msg := range messages {
		contents = append(contents, msg.Content)
	}
	return contents
}
