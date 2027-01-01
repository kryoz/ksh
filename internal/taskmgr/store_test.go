package taskmgr

import (
	"context"
	"database/sql"
	"encoding/base64"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/kryoz/ksh/internal/protocol"
)

func TestStoreListOrdersAndCursor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	root := "/proj/alpha"
	for i := 0; i < 5; i++ {
		task, err := store.Create(ctx, root, "description", protocol.TaskTypeCoding, "", "restrained", true, false, "", "", int64(1000+i))
		if err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
		if task.Status != protocol.TaskStatusNew || task.CreatedAt != int64(1000+i) {
			t.Fatalf("created task = %+v", task)
		}
	}

	seen := []protocol.Task{}
	cursor := ""
	for {
		page, err := store.List(ctx, ListFilter{Status: protocol.TaskStatusNew, Limit: 2, Cursor: cursor})
		if err != nil {
			t.Fatalf("List error = %v", err)
		}
		seen = append(seen, page.Tasks...)
		if page.NextCursor == "" {
			break
		}
		cursor = page.NextCursor
	}
	if len(seen) != 5 {
		t.Fatalf("paged tasks = %d, want 5 in newest-first order", len(seen))
	}
	for i := 1; i < len(seen); i++ {
		if seen[i-1].CreatedAt < seen[i].CreatedAt ||
			(seen[i-1].CreatedAt == seen[i].CreatedAt && seen[i-1].ID <= seen[i].ID) {
			t.Fatalf("unexpected newest-first order at %d: %+v", i, seen)
		}
	}

	page, err := store.List(ctx, ListFilter{Project: root, Limit: 10})
	if err != nil || len(page.Tasks) != 5 {
		t.Fatalf("project filter = %d tasks, err = %v", len(page.Tasks), err)
	}
	if _, err := store.List(ctx, ListFilter{Cursor: "not-base64!"}); err == nil {
		t.Fatal("List accepted a malformed cursor")
	}
}

func TestStoreListOffsetAndTotal(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	for i := 0; i < 5; i++ {
		if _, err := store.Create(ctx, "/proj/alpha", "description", protocol.TaskTypeCoding, "", "restrained",
			true, false, "", "", int64(1000+i)); err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
	}
	if _, err := store.Create(ctx, "/proj/beta", "description", protocol.TaskTypeCoding, "", "restrained",
		true, false, "", "", 2000); err != nil {
		t.Fatalf("Create(beta) error = %v", err)
	}

	tests := []struct {
		name      string
		filter    ListFilter
		wantIDs   int
		wantTotal int
	}{
		{"first page", ListFilter{Limit: 2, Offset: 0}, 2, 6},
		{"second page", ListFilter{Limit: 2, Offset: 2}, 2, 6},
		{"last page", ListFilter{Limit: 2, Offset: 4}, 2, 6},
		{"past end", ListFilter{Limit: 2, Offset: 6}, 0, 6},
		{"project filter", ListFilter{Project: "/proj/alpha", Limit: 2, Offset: 2}, 2, 5},
	}
	first, err := store.List(ctx, ListFilter{Limit: 2})
	if err != nil {
		t.Fatalf("List(first) error = %v", err)
	}
	cursor := first.NextCursor
	if cursor == "" {
		t.Fatal("first page has no next cursor")
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			page, err := store.List(ctx, test.filter)
			if err != nil {
				t.Fatalf("List error = %v", err)
			}
			if page.Total != test.wantTotal || len(page.Tasks) != test.wantIDs {
				t.Fatalf("List = %d tasks / total %d, want %d / %d",
					len(page.Tasks), page.Total, test.wantIDs, test.wantTotal)
			}
			for i := 1; i < len(page.Tasks); i++ {
				if page.Tasks[i-1].CreatedAt < page.Tasks[i].CreatedAt {
					t.Fatalf("page is not newest-first: %+v", page.Tasks)
				}
			}
		})
	}
	cursorPage, err := store.List(ctx, ListFilter{Limit: 2, Offset: 4, Cursor: cursor})
	if err != nil {
		t.Fatalf("List(cursor) error = %v", err)
	}
	if len(cursorPage.Tasks) != 2 || cursorPage.Tasks[0].CreatedAt >= first.Tasks[0].CreatedAt {
		t.Fatalf("cursor must take precedence over offset: %+v", cursorPage.Tasks)
	}
}

func TestStoreListStartOrderFIFO(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	var tasks []protocol.Task
	for _, createdAt := range []int64{1000, 2000, 2000, 3000} {
		task, err := store.Create(ctx, "/proj/alpha", "task", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", createdAt)
		if err != nil {
			t.Fatalf("Create(%d) error = %v", createdAt, err)
		}
		tasks = append(tasks, *task)
	}
	board := append([]protocol.Task(nil), tasks...)
	sort.Slice(board, func(i, j int) bool {
		if board[i].CreatedAt != board[j].CreatedAt {
			return board[i].CreatedAt > board[j].CreatedAt
		}
		return board[i].ID > board[j].ID
	})
	start := append([]protocol.Task(nil), tasks...)
	sort.Slice(start, func(i, j int) bool {
		if start[i].CreatedAt != start[j].CreatedAt {
			return start[i].CreatedAt < start[j].CreatedAt
		}
		return start[i].ID < start[j].ID
	})
	ids := func(in []protocol.Task) []string {
		out := make([]string, 0, len(in))
		for _, task := range in {
			out = append(out, task.ID)
		}
		return out
	}
	collect := func(startOrder bool) []string {
		t.Helper()
		filter := ListFilter{Status: protocol.TaskStatusNew, Limit: 2, StartOrder: startOrder}
		var got []string
		for {
			page, err := store.List(ctx, filter)
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			for _, task := range page.Tasks {
				got = append(got, task.ID)
			}
			if page.NextCursor == "" {
				return got
			}
			filter.Cursor = page.NextCursor
		}
	}

	tests := []struct {
		name       string
		startOrder bool
		want       []string
	}{
		{"board newest first", false, ids(board)},
		{"scheduler oldest first", true, ids(start)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := collect(test.startOrder); !slices.Equal(got, test.want) {
				t.Fatalf("List() = %v, want %v", got, test.want)
			}
		})
	}

	manual := []string{board[2].ID, board[0].ID, board[3].ID, board[1].ID}
	if _, _, err := store.Reorder(ctx, manual, 4000); err != nil {
		t.Fatalf("Reorder() error = %v", err)
	}
	for _, startOrder := range []bool{false, true} {
		if got := collect(startOrder); !slices.Equal(got, manual) {
			t.Fatalf("List(startOrder=%v) = %v, want manual order %v", startOrder, got, manual)
		}
	}
	fresh, err := store.Create(ctx, "/proj/alpha", "fresh", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", 5000)
	if err != nil {
		t.Fatalf("Create(fresh) error = %v", err)
	}
	want := append(append([]string(nil), manual...), fresh.ID)
	if got := collect(true); !slices.Equal(got, want) {
		t.Fatalf("List(startOrder=true) = %v, want %v", got, want)
	}
}

func TestStoreDeleteRemovesTaskAndEvents(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	task, err := store.Create(ctx, "/proj/alpha", "delete me", protocol.TaskTypeCoding, "", "restrained", true, false, "", "", 1000)
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	if _, err := store.Transition(ctx, task.ID, protocol.TaskStatusNew, protocol.TaskStatusDone,
		protocol.TaskActorUser, "", nil, 1001); err != nil {
		t.Fatalf("Transition error = %v", err)
	}

	deleted, err := store.Delete(ctx, task.ID, protocol.TaskStatusDone)
	if err != nil {
		t.Fatalf("Delete error = %v", err)
	}
	if deleted.ID != task.ID || deleted.Project != task.Project {
		t.Fatalf("Delete returned %+v", deleted)
	}
	if _, err := store.Get(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
	if events, err := store.Events(ctx, task.ID); err != nil || len(events) != 0 {
		t.Fatalf("Events after Delete = %v, err = %v", events, err)
	}
	if _, err := store.Delete(ctx, task.ID, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete = %v, want ErrNotFound", err)
	}

	other, err := store.Create(ctx, "/proj/alpha", "keep me", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", 2000)
	if err != nil {
		t.Fatalf("Create(other) error = %v", err)
	}
	if _, err := store.Delete(ctx, other.ID, protocol.TaskStatusDone); !errors.Is(err, ErrConflict) {
		t.Fatalf("Delete with stale expect = %v, want ErrConflict", err)
	}
	if got, err := store.Get(ctx, other.ID); err != nil || got.ID != other.ID {
		t.Fatalf("task was removed by stale delete: %+v, err = %v", got, err)
	}
}

func TestStoreTransitionAuditAtomicity(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	task, err := store.Create(ctx, "/proj/alpha", "fix a bug", protocol.TaskTypeCoding, "go", "creative", true, false, "", "", 1000)
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}

	if _, err := store.Transition(ctx, task.ID, task.Status, protocol.TaskStatusDone,
		protocol.TaskActorManager, "", nil, 1001); err == nil {
		t.Fatal("invalid transition was accepted")
	}
	if events, err := store.Events(ctx, task.ID); err != nil || len(events) != 0 {
		t.Fatalf("events after invalid transition = %v, err = %v", events, err)
	}

	updated, err := store.Transition(ctx, task.ID, task.Status, protocol.TaskStatusInProgress,
		protocol.TaskActorManager, "auto start", func(t *protocol.Task) {
			t.SessionPath = "/tmp/sessions.db#sess-1"
		}, 1002)
	if err != nil {
		t.Fatalf("Transition error = %v", err)
	}
	if updated.Status != protocol.TaskStatusInProgress || updated.SessionPath != "/tmp/sessions.db#sess-1" || updated.UpdatedAt != 1002 {
		t.Fatalf("updated task = %+v", updated)
	}
	if _, err := store.Transition(ctx, task.ID, protocol.TaskStatusNew, protocol.TaskStatusCodeReview,
		protocol.TaskActorAgent, "", nil, 1003); err == nil {
		t.Fatal("stale expect status was accepted")
	}

	_, err = store.Transition(ctx, task.ID, updated.Status, protocol.TaskStatusCodeReview,
		protocol.TaskActorAgent, "", nil, 1004)
	if err != nil {
		t.Fatalf("review transition error = %v", err)
	}
	events, err := store.Events(ctx, task.ID)
	if err != nil {
		t.Fatalf("Events error = %v", err)
	}
	if len(events) != 2 || events[0].ToStatus != protocol.TaskStatusInProgress ||
		events[1].FromStatus != protocol.TaskStatusInProgress || events[1].ToStatus != protocol.TaskStatusCodeReview {
		t.Fatalf("audit events = %+v", events)
	}
}

func TestStoreLockReservationAndRecovery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	task, err := store.Create(ctx, "/proj/alpha", "ask", protocol.TaskTypeCoding, "", "restrained", true, false, "", "", 1000)
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	if locked, err := store.HasActiveInProject(ctx, "/proj/alpha"); err != nil || locked {
		t.Fatalf("NEW task locked project: locked=%v err=%v", locked, err)
	}
	_, err = store.Transition(ctx, task.ID, task.Status, protocol.TaskStatusInProgress,
		protocol.TaskActorManager, "start", nil, 1001)
	if err != nil {
		t.Fatalf("start error = %v", err)
	}
	if locked, err := store.HasActiveInProject(ctx, "/proj/alpha"); err != nil || !locked {
		t.Fatalf("IN PROGRESS task did not lock project: locked=%v err=%v", locked, err)
	}
	_, err = store.Transition(ctx, task.ID, protocol.TaskStatusInProgress, protocol.TaskStatusPending,
		protocol.TaskActorAgent, "a question", func(t *protocol.Task) {
			t.PreviousStatus = protocol.TaskStatusInProgress
			t.PendingText = "a question"
			t.PauseReservationUntil = 2000
		}, 1002)
	if err != nil {
		t.Fatalf("pause error = %v", err)
	}
	if err := store.ClearReservations(ctx, 1500); err != nil {
		t.Fatalf("ClearReservations error = %v", err)
	}
	got, err := store.Get(ctx, task.ID)
	if err != nil || got.PauseReservationUntil != 0 || got.Status != protocol.TaskStatusPending {
		t.Fatalf("after recovery = %+v, err = %v", got, err)
	}
	if locked, err := store.HasActiveInProject(ctx, "/proj/alpha"); err != nil || !locked {
		t.Fatalf("PENDING task did not keep project lock: locked=%v err=%v", locked, err)
	}
}

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "tasks.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestStoreMigratesPromptAttributes(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "tasks.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatalf("opening legacy database: %v", err)
	}
	if _, err := legacy.Exec(`CREATE TABLE tasks (
		id TEXT PRIMARY KEY,
		project TEXT NOT NULL,
		description TEXT NOT NULL,
		type TEXT NOT NULL,
		status TEXT NOT NULL,
		previous_status TEXT NOT NULL DEFAULT '',
		pending_text TEXT NOT NULL DEFAULT '',
		session_path TEXT NOT NULL DEFAULT '',
		review_session_path TEXT NOT NULL DEFAULT '',
		pause_reservation_until INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		updated_at INTEGER NOT NULL)`); err != nil {
		t.Fatalf("creating legacy table: %v", err)
	}
	if _, err := legacy.Exec(`INSERT INTO tasks (id, project, description, type, status, created_at, updated_at)
		VALUES ('old', '/proj/alpha', 'desc', 'coding', 'NEW', 1000, 1000),
			('old-common', '/proj/alpha', 'desc', 'common', 'NEW', 1000, 1000)`); err != nil {
		t.Fatalf("inserting legacy row: %v", err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatalf("closing legacy database: %v", err)
	}

	store, err := Open(path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	old, err := store.Get(ctx, "old")
	if err != nil || old.Lang != "" || old.Style != "" || !old.CommitOnDone {
		t.Fatalf("migrated row = %+v, err = %v, want commitOnDone=true for coding", old, err)
	}
	oldCommon, err := store.Get(ctx, "old-common")
	if err != nil || oldCommon.CommitOnDone {
		t.Fatalf("migrated common row = %+v, err = %v, want commitOnDone=false", oldCommon, err)
	}
	created, err := store.Create(ctx, "/proj/alpha", "new", protocol.TaskTypeCoding, "go", "creative", false, false, "", "", 2000)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	got, err := store.Get(ctx, created.ID)
	if err != nil || got.Lang != "go" || got.Style != "creative" || got.CommitOnDone {
		t.Fatalf("created row = %+v, err = %v, want commitOnDone=false", got, err)
	}
}

func TestStoreReorderOverridesQueueAndMergesPartialList(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	ids := make([]string, 4)
	for i := range ids {
		task, err := store.Create(ctx, "/proj/alpha", "task", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", int64(1000+i))
		if err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
		ids[i] = task.ID
	}
	collect := func(startOrder bool) []string {
		t.Helper()
		filter := ListFilter{Status: protocol.TaskStatusNew, Limit: 2, StartOrder: startOrder}
		var got []string
		for {
			page, err := store.List(ctx, filter)
			if err != nil {
				t.Fatalf("List() error = %v", err)
			}
			for _, task := range page.Tasks {
				got = append(got, task.ID)
			}
			if page.NextCursor == "" {
				return got
			}
			filter.Cursor = page.NextCursor
		}
	}
	wantEqual := func(got, want []string, what string) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s = %v, want %v", what, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Fatalf("%s = %v, want %v", what, got, want)
			}
		}
	}

	// Board is newest-first by default; the scheduler starts from the bottom.
	wantEqual(collect(false), []string{ids[3], ids[2], ids[1], ids[0]}, "default board queue")
	wantEqual(collect(true), []string{ids[0], ids[1], ids[2], ids[3]}, "default start queue")

	// Full manual order: top of the board becomes first for the scheduler.
	want := []string{ids[1], ids[3], ids[0], ids[2]}
	ordered, changed, err := store.Reorder(ctx, want, 2000)
	if err != nil {
		t.Fatalf("Reorder() error = %v", err)
	}
	if len(changed) != len(want) {
		t.Fatalf("changed = %d, want %d", len(changed), len(want))
	}
	for i := range want {
		if ordered[i].ID != want[i] || ordered[i].QueueRank != int64(len(want)-i) {
			t.Fatalf("ordered[%d] = %+v", i, ordered[i])
		}
	}
	wantEqual(collect(false), want, "manual queue")

	// A partial list splices the moved block at the earliest moved position:
	// [1,3,0,2] with [2,1] -> [2,1,3,0].
	partial, _, err := store.Reorder(ctx, []string{ids[2], ids[1]}, 2001)
	if err != nil {
		t.Fatalf("Reorder(partial) error = %v", err)
	}
	want = []string{ids[2], ids[1], ids[3], ids[0]}
	for i := range want {
		if partial[i].ID != want[i] {
			t.Fatalf("partial[%d] = %s, want %s", i, partial[i].ID, want[i])
		}
	}
	wantEqual(collect(false), want, "partial queue")

	for _, id := range []string{ids[2], ids[1]} {
		events, err := store.Events(ctx, id)
		if err != nil || len(events) != 2 || events[1].Reason != "reordered" || events[1].Actor != protocol.TaskActorUser {
			t.Fatalf("audit of %s = %+v, err = %v", id, events, err)
		}
	}

	// A newly created task keeps rank 0 and joins the tail of the manual order.
	created, err := store.Create(ctx, "/proj/alpha", "fresh", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", 3000)
	if err != nil {
		t.Fatalf("Create(fresh) error = %v", err)
	}
	want = append(want, created.ID)
	wantEqual(collect(false), want, "queue after create")

	// Non-NEW, duplicate and unknown ids are refused without changing the order.
	_, err = store.Transition(ctx, ids[3], protocol.TaskStatusNew, protocol.TaskStatusCanceled,
		protocol.TaskActorUser, "", nil, 3001)
	if err != nil {
		t.Fatalf("cancel error = %v", err)
	}
	canceled, err := store.Get(ctx, ids[3])
	if err != nil || canceled.QueueRank != 0 || canceled.Status != protocol.TaskStatusCanceled {
		t.Fatalf("canceled task = %+v, err = %v, want queueRank 0", canceled, err)
	}
	if _, _, err := store.Reorder(ctx, []string{ids[3], ids[0]}, 3002); !errors.Is(err, ErrConflict) {
		t.Fatalf("reorder with canceled id error = %v, want ErrConflict", err)
	}
	if _, _, err := store.Reorder(ctx, []string{ids[0], ids[0]}, 3002); err == nil {
		t.Fatal("reorder with duplicate id was accepted")
	}
	if _, _, err := store.Reorder(ctx, []string{"missing"}, 3002); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reorder with unknown id error = %v, want ErrNotFound", err)
	}
	if _, _, err := store.Reorder(ctx, nil, 3002); err == nil {
		t.Fatal("reorder with empty ids was accepted")
	}
	wantEqual(collect(false), []string{ids[2], ids[1], ids[0], created.ID}, "queue after rejected reorders")
}

func TestStoreReorderNoOpAndLegacyCursor(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := openTestStore(t)
	first, err := store.Create(ctx, "/proj/alpha", "first", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", 1000)
	if err != nil {
		t.Fatalf("Create(first) error = %v", err)
	}
	second, err := store.Create(ctx, "/proj/alpha", "second", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", 2000)
	if err != nil {
		t.Fatalf("Create(second) error = %v", err)
	}

	// A cursor issued before queue_rank existed has only createdAt:id.
	legacy := base64.RawURLEncoding.EncodeToString([]byte("2000:" + second.ID))
	page, err := store.List(ctx, ListFilter{Status: protocol.TaskStatusNew, Limit: 1, Cursor: legacy})
	if err != nil || len(page.Tasks) != 1 || page.Tasks[0].ID != first.ID {
		t.Fatalf("legacy cursor page = %+v, err = %v", page, err)
	}
	malformed := base64.RawURLEncoding.EncodeToString([]byte("3:1000:" + first.ID + ":extra"))
	if _, err := store.List(ctx, ListFilter{Cursor: malformed}); err == nil {
		t.Fatal("malformed cursor was accepted")
	}

	// The first reorder assigns dense ranks in board order; repeating it is a no-op
	// and must not append duplicate audit rows.
	if _, _, err := store.Reorder(ctx, []string{second.ID, first.ID}, 3000); err != nil {
		t.Fatalf("initial Reorder error = %v", err)
	}
	ordered, changed, err := store.Reorder(ctx, []string{second.ID, first.ID}, 3001)
	if err != nil || len(changed) != 0 {
		t.Fatalf("no-op Reorder = %+v, changed = %+v, err = %v", ordered, changed, err)
	}
	for _, id := range []string{first.ID, second.ID} {
		events, err := store.Events(ctx, id)
		if err != nil || len(events) != 1 || events[0].Reason != "reordered" {
			t.Fatalf("no-op audit of %s = %+v, err = %v", id, events, err)
		}
	}
}
