package taskmgr

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/kryoz/ksh/internal/protocol"
)

const (
	busyTimeoutMs = 5000
	maxListLimit  = 200
	defaultLimit  = 50
)

var (
	// ErrNotFound is returned when a task id is unknown.
	ErrNotFound = errors.New("task not found")
	// ErrConflict is returned when the task status changed under the caller.
	ErrConflict = errors.New("task status changed concurrently")
)

// Store owns the single SQLite database ~/.ksh/tasks.db. It is separate from
// any project's session database because the queue spans all projects.
type Store struct {
	db *sql.DB
}

// ListFilter narrows a paginated listing. Board order is queue_rank descending,
// then newest first. StartOrder keeps queue_rank descending but orders equal-rank
// tasks oldest first, so the scheduler starts from the bottom of the board.
type ListFilter struct {
	Status     string
	Project    string
	Limit      int
	Offset     int
	Cursor     string
	StartOrder bool
}

// Open creates the tasks database and its tables if they do not exist yet.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("creating the tasks directory: %w", err)
	}
	params := url.Values{}
	params.Set("_busy_timeout", strconv.Itoa(busyTimeoutMs))
	params.Set("_synchronous", "FULL")
	db, err := sql.Open("sqlite", path+"?"+params.Encode())
	if err != nil {
		return nil, fmt.Errorf("opening tasks database: %w", err)
	}
	db.SetMaxOpenConns(1)

	stmts := []string{
		"PRAGMA journal_mode=WAL",
		`CREATE TABLE IF NOT EXISTS tasks (
			id TEXT PRIMARY KEY,
			project TEXT NOT NULL,
			description TEXT NOT NULL,
			type TEXT NOT NULL,
			lang TEXT NOT NULL DEFAULT '',
			style TEXT NOT NULL DEFAULT '',
			commit_on_done INTEGER NOT NULL DEFAULT 0,
			advisor INTEGER NOT NULL DEFAULT 0,
			model TEXT NOT NULL DEFAULT '',
			reasoning_effort TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL,
			previous_status TEXT NOT NULL DEFAULT '',
			pending_text TEXT NOT NULL DEFAULT '',
			session_path TEXT NOT NULL DEFAULT '',
			review_session_path TEXT NOT NULL DEFAULT '',
			pause_reservation_until INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			queue_rank INTEGER NOT NULL DEFAULT 0,
			updated_at INTEGER NOT NULL,
			attachments TEXT NOT NULL DEFAULT '[]'
		)`,
		"CREATE INDEX IF NOT EXISTS idx_tasks_status_fifo ON tasks(status, created_at, id)",
		"CREATE INDEX IF NOT EXISTS idx_tasks_project_status ON tasks(project, status)",
		"CREATE INDEX IF NOT EXISTS idx_tasks_fifo ON tasks(created_at, id)",
		`CREATE TABLE IF NOT EXISTS task_events (
			seq INTEGER PRIMARY KEY AUTOINCREMENT,
			task_id TEXT NOT NULL,
			from_status TEXT NOT NULL DEFAULT '',
			to_status TEXT NOT NULL,
			actor TEXT NOT NULL,
			reason TEXT NOT NULL DEFAULT '',
			at INTEGER NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_task_events_task ON task_events(task_id, seq)",
		`CREATE TABLE IF NOT EXISTS task_attachments (
			id TEXT PRIMARY KEY,
			task_id TEXT NOT NULL,
			name TEXT NOT NULL,
			mime TEXT NOT NULL,
			size INTEGER NOT NULL,
			data BLOB NOT NULL,
			created_at INTEGER NOT NULL
		)`,
		"CREATE INDEX IF NOT EXISTS idx_task_attachments_task ON task_attachments(task_id, created_at, id)",
	}
	for _, stmt := range stmts {
		if err := execBusyRetry(db, stmt); err != nil {
			_ = db.Close()
			return nil, fmt.Errorf("initializing tasks database: %w", err)
		}
	}
	// Existing tasks.db files predate the prompt template and style attributes.
	if err := migrateTaskColumns(db); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("migrating tasks database: %w", err)
	}
	return &Store{db: db}, nil
}

// Close releases the database handle.
func (s *Store) Close() error {
	return s.db.Close()
}

// Create inserts a new task in NEW and returns it.
func (s *Store) Create(ctx context.Context, project, description, typ, lang, style string,
	commitOnDone, advisor bool, model, reasoningEffort string, now int64) (*protocol.Task, error) {
	return s.CreateWithAttachments(ctx, project, description, typ, lang, style, commitOnDone, advisor, model, reasoningEffort, nil, now)
}

// CreateWithAttachments inserts a new task and its files in one transaction.
func (s *Store) CreateWithAttachments(ctx context.Context, project, description, typ, lang, style string,
	commitOnDone, advisor bool, model, reasoningEffort string, attachments []preparedAttachment, now int64) (*protocol.Task, error) {
	id, err := newID()
	if err != nil {
		return nil, err
	}
	if typ == "" {
		typ = protocol.TaskTypeCoding
	}
	meta, err := encodeAttachmentMeta(preparedMeta(attachments))
	if err != nil {
		return nil, err
	}
	task := &protocol.Task{
		ID:              id,
		Project:         project,
		Description:     description,
		Type:            typ,
		Lang:            lang,
		Style:           style,
		CommitOnDone:    commitOnDone,
		Advisor:         advisor,
		Model:           model,
		ReasoningEffort: reasoningEffort,
		Status:          protocol.TaskStatusNew,
		CreatedAt:       now,
		UpdatedAt:       now,
		Attachments:     preparedMeta(attachments),
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting task transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	_, err = tx.ExecContext(ctx, `INSERT INTO tasks
		(id, project, description, type, lang, style, commit_on_done, advisor, model, reasoning_effort, status, previous_status, pending_text, session_path,
		 review_session_path, pause_reservation_until, created_at, queue_rank, updated_at, attachments)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', '', '', '', 0, ?, 0, ?, ?)`,
		task.ID, task.Project, task.Description, task.Type, task.Lang, task.Style, task.CommitOnDone, task.Advisor, task.Model, task.ReasoningEffort, task.Status,
		task.CreatedAt, task.UpdatedAt, meta)
	if err != nil {
		return nil, fmt.Errorf("creating task: %w", err)
	}
	if err := insertAttachments(ctx, tx, task.ID, attachments); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing task create: %w", err)
	}
	return task, nil
}

// Edit replaces the editable fields of a NEW task and appends an audit row in
// one transaction. The status is checked inside the transaction so a task the
// scheduler picked up meanwhile cannot be edited under it.
func (s *Store) Edit(ctx context.Context, id, project, description, typ, lang, style string,
	commitOnDone, advisor bool, model, reasoningEffort string, now int64) (*protocol.Task, error) {
	return s.EditWithAttachments(ctx, id, project, description, typ, lang, style,
		commitOnDone, advisor, model, reasoningEffort, false, nil, now)
}

// EditWithAttachments also replaces the stored files when replaceAttachments is set.
func (s *Store) EditWithAttachments(ctx context.Context, id, project, description, typ, lang, style string,
	commitOnDone, advisor bool, model, reasoningEffort string, replaceAttachments bool, attachments []preparedAttachment, now int64) (*protocol.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting task transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := scanTask(tx.QueryRowContext(ctx, selectTaskColumns+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task %s: %w", id, err)
	}
	if task.Status != protocol.TaskStatusNew {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrConflict, id, task.Status, protocol.TaskStatusNew)
	}

	if replaceAttachments {
		meta, err := encodeAttachmentMeta(preparedMeta(attachments))
		if err != nil {
			return nil, err
		}
		if err := deleteAttachments(ctx, tx, id); err != nil {
			return nil, err
		}
		if err := insertAttachments(ctx, tx, id, attachments); err != nil {
			return nil, err
		}
		task.Attachments = preparedMeta(attachments)
		if _, err := tx.ExecContext(ctx, `UPDATE tasks SET attachments = ? WHERE id = ?`, meta, id); err != nil {
			return nil, fmt.Errorf("updating attachments of task %s: %w", id, err)
		}
	}

	task.Project = project
	task.Description = description
	task.Type = typ
	task.Lang = lang
	task.Style = style
	task.CommitOnDone = commitOnDone
	task.Advisor = advisor
	task.Model = model
	task.ReasoningEffort = reasoningEffort
	task.UpdatedAt = now
	result, err := tx.ExecContext(ctx, `UPDATE tasks SET project = ?, description = ?, type = ?, lang = ?, style = ?, commit_on_done = ?, advisor = ?, model = ?, reasoning_effort = ?, updated_at = ?
		WHERE id = ? AND status = ?`,
		task.Project, task.Description, task.Type, task.Lang, task.Style, task.CommitOnDone, task.Advisor, task.Model, task.ReasoningEffort, task.UpdatedAt, task.ID, protocol.TaskStatusNew)
	if err != nil {
		return nil, fmt.Errorf("updating task %s: %w", id, err)
	}
	if affected, err := result.RowsAffected(); err != nil || affected == 0 {
		return nil, fmt.Errorf("%w: %s is no longer NEW", ErrConflict, id)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_events
		(task_id, from_status, to_status, actor, reason, at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, protocol.TaskStatusNew, protocol.TaskStatusNew, protocol.TaskActorUser, "edited", now)
	if err != nil {
		return nil, fmt.Errorf("recording task edit: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing task edit: %w", err)
	}
	return task, nil
}

// Delete removes one task and its audit events in a single transaction.
// expect, when non-empty, rejects a task whose status changed concurrently.
func (s *Store) Delete(ctx context.Context, id, expect string) (*protocol.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting delete transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := scanTask(tx.QueryRowContext(ctx, selectTaskColumns+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task %s: %w", id, err)
	}
	want := expect
	if want == "" {
		want = task.Status
	}
	if task.Status != want {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrConflict, id, task.Status, want)
	}
	if err := deleteAttachments(ctx, tx, id); err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_events WHERE task_id = ?`, id); err != nil {
		return nil, fmt.Errorf("deleting events of task %s: %w", id, err)
	}
	res, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ? AND status = ?`, id, want)
	if err != nil {
		return nil, fmt.Errorf("deleting task %s: %w", id, err)
	}
	if affected, err := res.RowsAffected(); err != nil || affected == 0 {
		return nil, fmt.Errorf("%w: %s changed concurrently", ErrConflict, id)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing task delete: %w", err)
	}
	return task, nil
}

// Reorder assigns dense queue ranks to every NEW task so ids appears at the top
// of the board in the given order. A partial ids list keeps the relative order
// of untouched tasks, splicing the moved block at the earliest moved position.
// It returns the full NEW queue in board order and the tasks whose rank changed.
func (s *Store) Reorder(ctx context.Context, ids []string, now int64) ([]protocol.Task, []protocol.Task, error) {
	if len(ids) == 0 {
		return nil, nil, fmt.Errorf("ids is required")
	}
	moved := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" {
			return nil, nil, fmt.Errorf("empty task id")
		}
		if moved[id] {
			return nil, nil, fmt.Errorf("duplicate task id %s", id)
		}
		moved[id] = true
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("starting reorder transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, selectTaskColumns+` FROM tasks
		WHERE status = ? ORDER BY queue_rank DESC, created_at DESC, id DESC`, protocol.TaskStatusNew)
	if err != nil {
		return nil, nil, fmt.Errorf("reading NEW tasks: %w", err)
	}
	var current []protocol.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			_ = rows.Close()
			return nil, nil, fmt.Errorf("scanning NEW task: %w", err)
		}
		current = append(current, *task)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, nil, fmt.Errorf("reading NEW tasks: %w", err)
	}
	_ = rows.Close()

	byID := make(map[string]protocol.Task, len(current))
	for _, task := range current {
		byID[task.ID] = task
	}
	for _, id := range ids {
		if _, ok := byID[id]; ok {
			continue
		}
		var status string
		err := tx.QueryRowContext(ctx, `SELECT status FROM tasks WHERE id = ?`, id).Scan(&status)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil, fmt.Errorf("%w: %s", ErrNotFound, id)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("reading task %s: %w", id, err)
		}
		return nil, nil, fmt.Errorf("%w: %s is %s, expected %s", ErrConflict, id, status, protocol.TaskStatusNew)
	}

	// Splice the requested block at the earliest position of a moved task.
	insertAt := -1
	rest := make([]protocol.Task, 0, len(current))
	for _, task := range current {
		if moved[task.ID] && insertAt < 0 {
			insertAt = len(rest)
		}
		if !moved[task.ID] {
			rest = append(rest, task)
		}
	}
	if insertAt < 0 {
		insertAt = 0
	}
	ordered := make([]protocol.Task, 0, len(current))
	ordered = append(ordered, rest[:insertAt]...)
	for _, id := range ids {
		ordered = append(ordered, byID[id])
	}
	ordered = append(ordered, rest[insertAt:]...)

	var changed []protocol.Task
	for i := range ordered {
		rank := int64(len(ordered) - i)
		if ordered[i].QueueRank == rank {
			continue
		}
		ordered[i].QueueRank = rank
		ordered[i].UpdatedAt = now
		res, err := tx.ExecContext(ctx, `UPDATE tasks SET queue_rank = ?, updated_at = ? WHERE id = ? AND status = ?`,
			rank, now, ordered[i].ID, protocol.TaskStatusNew)
		if err != nil {
			return nil, nil, fmt.Errorf("updating queue rank of %s: %w", ordered[i].ID, err)
		}
		if affected, err := res.RowsAffected(); err != nil || affected == 0 {
			return nil, nil, fmt.Errorf("%w: %s is no longer NEW", ErrConflict, ordered[i].ID)
		}
		changed = append(changed, ordered[i])
	}
	for i := range changed {
		_, err := tx.ExecContext(ctx, `INSERT INTO task_events
			(task_id, from_status, to_status, actor, reason, at) VALUES (?, ?, ?, ?, ?, ?)`,
			changed[i].ID, protocol.TaskStatusNew, protocol.TaskStatusNew, protocol.TaskActorUser, "reordered", now)
		if err != nil {
			return nil, nil, fmt.Errorf("recording task reorder: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("committing task reorder: %w", err)
	}
	return ordered, changed, nil
}

// Get returns one task by id.
func (s *Store) Get(ctx context.Context, id string) (*protocol.Task, error) {
	row := s.db.QueryRowContext(ctx, selectTaskColumns+` FROM tasks WHERE id = ?`, id)
	task, err := scanTask(row)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task %s: %w", id, err)
	}
	return task, nil
}

// Attachment returns one stored file by its attachment id.
func (s *Store) Attachment(ctx context.Context, id string) (protocol.TaskAttachmentData, error) {
	var out protocol.TaskAttachmentData
	err := s.db.QueryRowContext(ctx, `SELECT id, name, mime, created_at, data FROM task_attachments WHERE id = ?`, id).
		Scan(&out.ID, &out.Name, &out.MIME, &out.CreatedAt, &out.Data)
	if errors.Is(err, sql.ErrNoRows) {
		return protocol.TaskAttachmentData{}, ErrNotFound
	}
	if err != nil {
		return protocol.TaskAttachmentData{}, fmt.Errorf("reading attachment %s: %w", id, err)
	}
	return out, nil
}

// AttachmentsForTask returns the stored bytes of every attachment of a task,
// ordered by creation time and id.
func (s *Store) AttachmentsForTask(ctx context.Context, taskID string) ([]protocol.TaskAttachmentData, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, mime, created_at, data FROM task_attachments
		WHERE task_id = ? ORDER BY created_at, id`, taskID)
	if err != nil {
		return nil, fmt.Errorf("reading attachments of task %s: %w", taskID, err)
	}
	defer func() { _ = rows.Close() }()
	var out []protocol.TaskAttachmentData
	for rows.Next() {
		var item protocol.TaskAttachmentData
		if err := rows.Scan(&item.ID, &item.Name, &item.MIME, &item.CreatedAt, &item.Data); err != nil {
			return nil, fmt.Errorf("scanning task attachment: %w", err)
		}
		out = append(out, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading attachments of task %s: %w", taskID, err)
	}
	return out, nil
}

// ExistingAttachments indexes the files already stored for a task so an edit
// can keep them without re-uploading their bytes.
func (s *Store) ExistingAttachments(ctx context.Context, taskID string) (map[string]protocol.TaskAttachmentData, error) {
	items, err := s.AttachmentsForTask(ctx, taskID)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]protocol.TaskAttachmentData, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	return byID, nil
}

// Events returns the append-only audit trail of one task.
func (s *Store) Events(ctx context.Context, id string) ([]protocol.TaskEvent, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT task_id, from_status, to_status, actor, reason, at
		FROM task_events WHERE task_id = ? ORDER BY seq`, id)
	if err != nil {
		return nil, fmt.Errorf("reading events of task %s: %w", id, err)
	}
	defer func() { _ = rows.Close() }()

	var out []protocol.TaskEvent
	for rows.Next() {
		var ev protocol.TaskEvent
		if err := rows.Scan(&ev.TaskID, &ev.FromStatus, &ev.ToStatus, &ev.Actor, &ev.Reason, &ev.At); err != nil {
			return nil, fmt.Errorf("scanning task event: %w", err)
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading task events: %w", err)
	}
	return out, nil
}

// List returns one page in board order by default: queue_rank descending, then
// created_at and id descending. StartOrder switches the equal-rank tie-break to
// created_at and id ascending for the scheduler. Cursor and Offset select the
// starting row; Total counts all rows matching the status and project filters.
func (s *Store) List(ctx context.Context, filter ListFilter) (protocol.TaskListPage, error) {
	if filter.Limit <= 0 {
		filter.Limit = defaultLimit
	}
	if filter.Offset < 0 {
		return protocol.TaskListPage{}, fmt.Errorf("offset must not be negative")
	}
	if filter.Limit > maxListLimit {
		filter.Limit = maxListLimit
	}
	offset := filter.Offset
	if filter.Cursor != "" {
		offset = 0
	}

	where := ` WHERE 1=1`
	var args []any
	if filter.Status != "" {
		where += ` AND status = ?`
		args = append(args, filter.Status)
	}
	if filter.Project != "" {
		where += ` AND project = ?`
		args = append(args, filter.Project)
	}

	query := selectTaskColumns + ` FROM tasks` + where
	queryArgs := append([]any(nil), args...)
	if filter.Cursor != "" {
		queueRank, createdAt, id, err := decodeCursor(filter.Cursor)
		if err != nil {
			return protocol.TaskListPage{}, fmt.Errorf("invalid cursor: %w", err)
		}
		if filter.StartOrder {
			query += ` AND (queue_rank < ? OR (queue_rank = ? AND (created_at > ? OR (created_at = ? AND id > ?))))`
		} else {
			query += ` AND (queue_rank < ? OR (queue_rank = ? AND (created_at < ? OR (created_at = ? AND id < ?))))`
		}
		queryArgs = append(queryArgs, queueRank, queueRank, createdAt, createdAt, id)
	}
	if filter.StartOrder {
		query += ` ORDER BY queue_rank DESC, created_at ASC, id ASC`
	} else {
		query += ` ORDER BY queue_rank DESC, created_at DESC, id DESC`
	}
	query += ` LIMIT ? OFFSET ?`
	queryArgs = append(queryArgs, filter.Limit+1, offset)

	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return protocol.TaskListPage{}, fmt.Errorf("starting list transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var total int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks`+where, args...).Scan(&total); err != nil {
		return protocol.TaskListPage{}, fmt.Errorf("counting tasks: %w", err)
	}
	rows, err := tx.QueryContext(ctx, query, queryArgs...)
	if err != nil {
		return protocol.TaskListPage{}, fmt.Errorf("listing tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var tasks []protocol.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return protocol.TaskListPage{}, fmt.Errorf("scanning task: %w", err)
		}
		tasks = append(tasks, *task)
	}
	if err := rows.Err(); err != nil {
		return protocol.TaskListPage{}, fmt.Errorf("listing tasks: %w", err)
	}
	_ = rows.Close()
	if err := tx.Commit(); err != nil {
		return protocol.TaskListPage{}, fmt.Errorf("committing list transaction: %w", err)
	}

	page := protocol.TaskListPage{Tasks: tasks, Total: total}
	if len(tasks) > filter.Limit {
		page.Tasks = tasks[:filter.Limit]
		last := page.Tasks[len(page.Tasks)-1]
		page.NextCursor = encodeCursor(last.QueueRank, last.CreatedAt, last.ID)
	}
	return page, nil
}

// All returns every task in creation order, used by startup recovery and status.
func (s *Store) All(ctx context.Context) ([]protocol.Task, error) {
	rows, err := s.db.QueryContext(ctx, selectTaskColumns+` FROM tasks ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("reading all tasks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var out []protocol.Task
	for rows.Next() {
		task, err := scanTask(rows)
		if err != nil {
			return nil, fmt.Errorf("scanning task: %w", err)
		}
		out = append(out, *task)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading all tasks: %w", err)
	}
	return out, nil
}

// HasActiveInProject reports whether any task holds the exclusive project lock.
func (s *Store) HasActiveInProject(ctx context.Context, project string) (bool, error) {
	return s.HasActiveInProjectExcept(ctx, project, "")
}

// HasActiveInProjectExcept reports whether a task other than excludeID holds
// the lock of project, so a paused task can resume into its own lock.
func (s *Store) HasActiveInProjectExcept(ctx context.Context, project, excludeID string) (bool, error) {
	var one int
	err := s.db.QueryRowContext(ctx, `SELECT 1 FROM tasks WHERE project = ? AND id != ? AND
		status IN (?, ?, ?) LIMIT 1`,
		project, excludeID, protocol.TaskStatusInProgress, protocol.TaskStatusCodeReview, protocol.TaskStatusPending).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("checking project lock: %w", err)
	}
	return true, nil
}

// ClearReservations drops every pause reservation at startup.
func (s *Store) ClearReservations(ctx context.Context, now int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET pause_reservation_until = 0, updated_at = ?
		WHERE status = ? AND pause_reservation_until > 0`, now, protocol.TaskStatusPending)
	if err != nil {
		return fmt.Errorf("clearing pause reservations: %w", err)
	}
	return nil
}

// SetReservation changes only the reservation deadline and updatedAt of a
// paused task, without changing its status or lock.
func (s *Store) SetReservation(ctx context.Context, id string, until, now int64) (*protocol.Task, error) {
	res, err := s.db.ExecContext(ctx, `UPDATE tasks SET pause_reservation_until = ?, updated_at = ?
		WHERE id = ? AND status = ?`, until, now, id, protocol.TaskStatusPending)
	if err != nil {
		return nil, fmt.Errorf("setting pause reservation: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return nil, fmt.Errorf("checking pause reservation: %w", err)
	}
	if affected == 0 {
		return nil, ErrNotFound
	}
	return s.Get(ctx, id)
}

// Transition validates and applies one status change plus its audit row in a
// single transaction. mutate runs after validation and before the update, so
// callers can attach session paths or reservation deadlines atomically.
func (s *Store) Transition(ctx context.Context, id, expect, to, actor, reason string,
	mutate func(*protocol.Task), now int64) (*protocol.Task, error) {
	return s.update(ctx, id, expect, to, actor, reason, mutate, now, false)
}

// UpdateInPlace records a resume in the same status, without a status change.
func (s *Store) UpdateInPlace(ctx context.Context, id, expect, actor, reason string,
	mutate func(*protocol.Task), now int64) (*protocol.Task, error) {
	return s.update(ctx, id, expect, "", actor, reason, mutate, now, true)
}

func (s *Store) update(ctx context.Context, id, expect, to, actor, reason string,
	mutate func(*protocol.Task), now int64, allowSameStatus bool) (*protocol.Task, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("starting task transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	task, err := scanTask(tx.QueryRowContext(ctx, selectTaskColumns+` FROM tasks WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading task %s: %w", id, err)
	}
	if expect != "" && task.Status != expect {
		return nil, fmt.Errorf("%w: %s is %s, expected %s", ErrConflict, id, task.Status, expect)
	}

	from := task.Status
	target := to
	if allowSameStatus {
		if from != protocol.TaskStatusInProgress && from != protocol.TaskStatusCodeReview {
			return nil, fmt.Errorf("resume is only allowed from IN PROGRESS or CODE REVIEW")
		}
		if actor != protocol.TaskActorUser && actor != protocol.TaskActorManager {
			return nil, fmt.Errorf("only the user or manager can resume a task")
		}
		target = from
	} else {
		if err := ValidateTransition(task, target, actor, reason); err != nil {
			return nil, err
		}
	}
	if mutate != nil {
		mutate(task)
	}
	task.Status = target
	if target != protocol.TaskStatusNew {
		task.QueueRank = 0
	}
	task.UpdatedAt = now

	_, err = tx.ExecContext(ctx, `UPDATE tasks SET
		status = ?, previous_status = ?, pending_text = ?, session_path = ?,
		review_session_path = ?, pause_reservation_until = ?, queue_rank = ?, updated_at = ?
		WHERE id = ?`,
		task.Status, task.PreviousStatus, task.PendingText, task.SessionPath,
		task.ReviewSessionPath, task.PauseReservationUntil, task.QueueRank, task.UpdatedAt, task.ID)
	if err != nil {
		return nil, fmt.Errorf("updating task %s: %w", id, err)
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO task_events
		(task_id, from_status, to_status, actor, reason, at) VALUES (?, ?, ?, ?, ?, ?)`,
		id, from, target, actor, reason, now)
	if err != nil {
		return nil, fmt.Errorf("recording task event: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing task transition: %w", err)
	}
	return task, nil
}

const selectTaskColumns = `SELECT id, project, description, type, lang, style, commit_on_done, advisor, model, reasoning_effort, status, previous_status,
	pending_text, session_path, review_session_path, pause_reservation_until, created_at, queue_rank, updated_at, attachments`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanTask(row rowScanner) (*protocol.Task, error) {
	var t protocol.Task
	var rawAttachments string
	err := row.Scan(&t.ID, &t.Project, &t.Description, &t.Type, &t.Lang, &t.Style, &t.CommitOnDone, &t.Advisor, &t.Model, &t.ReasoningEffort, &t.Status, &t.PreviousStatus,
		&t.PendingText, &t.SessionPath, &t.ReviewSessionPath, &t.PauseReservationUntil,
		&t.CreatedAt, &t.QueueRank, &t.UpdatedAt, &rawAttachments)
	if err != nil {
		return nil, err
	}
	t.Attachments, err = decodeAttachmentMeta(rawAttachments)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func preparedMeta(items []preparedAttachment) []protocol.TaskAttachment {
	if len(items) == 0 {
		return nil
	}
	out := make([]protocol.TaskAttachment, 0, len(items))
	for _, item := range items {
		out = append(out, item.meta())
	}
	return out
}

func insertAttachments(ctx context.Context, tx *sql.Tx, taskID string, items []preparedAttachment) error {
	for _, item := range items {
		if _, err := tx.ExecContext(ctx, `INSERT INTO task_attachments
			(id, task_id, name, mime, size, data, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			item.ID, taskID, item.Name, item.MIME, len(item.Data), item.Data, item.CreatedAt); err != nil {
			return fmt.Errorf("storing attachment %s: %w", item.Name, err)
		}
	}
	return nil
}

func deleteAttachments(ctx context.Context, tx *sql.Tx, taskID string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM task_attachments WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("deleting attachments of task %s: %w", taskID, err)
	}
	return nil
}

func newID() (string, error) {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("generating task id: %w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

func encodeCursor(queueRank, createdAt int64, id string) string {
	raw := strconv.FormatInt(queueRank, 10) + ":" + strconv.FormatInt(createdAt, 10) + ":" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(cursor string) (int64, int64, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return 0, 0, "", err
	}
	// Cursors issued before queue_rank carried only "<createdAt>:<id>".
	queueRank := int64(0)
	rest := string(raw)
	if strings.Count(rest, ":") == 2 {
		var queueRankText string
		queueRankText, rest, _ = strings.Cut(rest, ":")
		queueRank, err = strconv.ParseInt(queueRankText, 10, 64)
		if err != nil {
			return 0, 0, "", fmt.Errorf("malformed cursor: %w", err)
		}
	}
	createdAtText, id, ok := strings.Cut(rest, ":")
	if !ok || id == "" || strings.Contains(id, ":") {
		return 0, 0, "", fmt.Errorf("malformed cursor")
	}
	createdAt, err := strconv.ParseInt(createdAtText, 10, 64)
	if err != nil {
		return 0, 0, "", fmt.Errorf("malformed cursor: %w", err)
	}
	return queueRank, createdAt, id, nil
}

// migrateTaskColumns adds columns introduced after the tasks table was created,
// keeping rows written by earlier versions of ksh intact.
func migrateTaskColumns(db *sql.DB) error {
	rows, err := db.Query("PRAGMA table_info(tasks)")
	if err != nil {
		return fmt.Errorf("reading tasks columns: %w", err)
	}
	defer func() { _ = rows.Close() }()

	existing := map[string]bool{}
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var def sql.NullString
		if err := rows.Scan(&cid, &name, &typ, &notNull, &def, &pk); err != nil {
			return fmt.Errorf("scanning tasks column: %w", err)
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("reading tasks columns: %w", err)
	}
	_ = rows.Close()

	for _, column := range []struct{ name, def string }{
		{"lang", "TEXT NOT NULL DEFAULT ''"},
		{"style", "TEXT NOT NULL DEFAULT ''"},
		{"commit_on_done", "INTEGER NOT NULL DEFAULT 0"},
		{"advisor", "INTEGER NOT NULL DEFAULT 0"},
		{"model", "TEXT NOT NULL DEFAULT ''"},
		{"reasoning_effort", "TEXT NOT NULL DEFAULT ''"},
		{"queue_rank", "INTEGER NOT NULL DEFAULT 0"},
		{"attachments", "TEXT NOT NULL DEFAULT '[]'"},
	} {
		if existing[column.name] {
			continue
		}
		if err := execBusyRetry(db, "ALTER TABLE tasks ADD COLUMN "+column.name+" "+column.def); err != nil {
			return fmt.Errorf("adding tasks column %s: %w", column.name, err)
		}
	}
	if !existing["commit_on_done"] {
		if err := execBusyRetry(db, "UPDATE tasks SET commit_on_done = 1 WHERE type = 'coding'"); err != nil {
			return fmt.Errorf("enabling commit on existing coding tasks: %w", err)
		}
	}
	if err := execBusyRetry(db, "CREATE INDEX IF NOT EXISTS idx_tasks_status_rank ON tasks(status, queue_rank DESC)"); err != nil {
		return fmt.Errorf("creating queue rank index: %w", err)
	}
	return nil
}

func execBusyRetry(db *sql.DB, statement string) error {
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if _, err = db.Exec(statement); err == nil || !isBusyErr(err) {
			return err
		}
		time.Sleep(25 * time.Millisecond)
	}
	return err
}

func isBusyErr(err error) bool {
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "sqlite_busy") || strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}
