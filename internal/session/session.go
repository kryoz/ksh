// Package session stores every conversation of a project in one append-only
// SQLite database: each session is a row of sessions and a tree of entries in
// entries, where every entry points at its parent and the latest entry selects
// the branch.
package session

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"github.com/kryoz/ksh/internal/provider"
)

// Entry types stored in a session file.
const (
	EntryMessage     = "message"
	EntryModelChange = "model_change"
	EntryCompaction  = "compaction"
	EntrySessionInfo = "session_info"
	EntryCustom      = "entry"
)

// Session kinds. Only main sessions are listed and resumed by clients; child
// runs and the advisor keep their own kind so they never look like a
// conversation of the user.
const (
	KindMain    = "main"
	KindAdvisor = "advisor"
)

const (
	// sessionExt is the extension of a project's session database.
	sessionExt = ".db"
	// legacyExt is the extension of the per-session JSONL files an older
	// version wrote. They are only read by the migration utility.
	legacyExt = ".jsonl"
	// legacyIndexExt is the sidecar FTS index an older version kept beside a
	// session file; the migration utility removes it with the old file.
	legacyIndexExt = ".idx.db"
	// handleSep separates the project database path from the session id.
	handleSep = "#"
)

// stampLayout is the clock a legacy session file name carried. A migrated
// session keeps that clock as its creation time so a resumed conversation
// stamps its environment layer with the time its own session began.
const stampLayout = "20060102-150405.000"

// interruptedResult stands in for a tool call whose result was never
// recorded, which is what a run cut short after the model asked for tools
// leaves behind.
const interruptedResult = "[interrupted: no result was recorded for this call]"

// busyTimeoutMs is how long a writer waits for the one SQLite write lock.
const busyTimeoutMs = 5000

// storeLayout is the schema of a project database. sessions holds one row per
// conversation and entries its append-only tree.
const storeLayout = `
CREATE TABLE IF NOT EXISTS sessions (
	id         TEXT PRIMARY KEY,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL,
	kind       TEXT NOT NULL DEFAULT 'main',
	legacy_name TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS sessions_kind_updated ON sessions(kind, updated_at);
CREATE UNIQUE INDEX IF NOT EXISTS sessions_legacy ON sessions(legacy_name) WHERE legacy_name != '';
CREATE TABLE IF NOT EXISTS entries (
	session_id TEXT NOT NULL,
	seq        INTEGER PRIMARY KEY AUTOINCREMENT,
	id         TEXT NOT NULL,
	parent     TEXT NOT NULL DEFAULT '',
	ts         TEXT NOT NULL,
	type       TEXT NOT NULL,
	payload    BLOB NOT NULL,
	UNIQUE(session_id, id)
);
CREATE INDEX IF NOT EXISTS entries_session_seq ON entries(session_id, seq);
`

// Entry is one node of a session tree.
type Entry struct {
	ID      string          `json:"id"`
	Parent  string          `json:"parent,omitempty"`
	TS      time.Time       `json:"ts"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Compaction is the payload of EntryCompaction: a summary that stands in for
// messages before Boundary. Older entries stay in the database, per the
// append-only invariant.
type Compaction struct {
	Summary  string `json:"summary"`
	Boundary string `json:"boundary"`
}

// ModelChange is the payload of EntryModelChange.
type ModelChange struct {
	Model string `json:"model"`
}

// Summary is one session of a project, described for a picker: Path is the
// handle a later resume_session command uses.
type Summary struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	ModifiedAt time.Time `json:"modified_at"`
	Messages   int       `json:"messages"`
	FirstText  string    `json:"first_text,omitempty"`
	Model      string    `json:"model,omitempty"`
	Active     bool      `json:"active,omitempty"`
	// LegacyPath is the old session file a migrated session came from, so a
	// client holding an id derived from that path still finds the session.
	LegacyPath string `json:"legacy_path,omitempty"`
}

// Session is one thread of a project database with its in-memory tree index.
// Every method takes mu: the agent loop appends on its own goroutine while the
// transport loop switches models or reads the history on another, and two
// appends racing on current would split the tree.
type Session struct {
	dbPath     string
	id         string
	kind       string
	legacyName string
	createdAt  time.Time
	updatedAt  time.Time
	entries    []*Entry
	byID       map[string]*Entry
	current    *Entry
	db         *sql.DB

	mu sync.Mutex
}

// New returns a fresh, unbound session of the project database. The database
// file appears with the first append, so a run that writes nothing leaves no
// file behind.
func New(dbPath, kind string) (*Session, error) {
	if strings.TrimSpace(dbPath) == "" {
		return nil, errors.New("creating a session: database path is empty")
	}

	return newUnbound(dbPath, newID(), kind, time.Now().UTC().Truncate(time.Millisecond)), nil
}

// OpenOrNew opens the session a handle names, or returns an unbound session
// with that id when the database does not hold it yet.
func OpenOrNew(handle, kind string) (*Session, error) {
	dbPath, id, ok := ParseHandle(handle)
	if !ok {
		return nil, fmt.Errorf("opening session %q: it is not a \"<database>#<session id>\" handle", handle)
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return newUnbound(dbPath, id, kind, time.Now().UTC().Truncate(time.Millisecond)), nil
		}

		return nil, fmt.Errorf("reading session database: %w", err)
	}

	sess, err := openExisting(dbPath, id)
	if err == nil {
		return sess, nil
	}
	if !errors.Is(err, errSessionNotFound) {
		return nil, err
	}

	return newUnbound(dbPath, id, kind, time.Now().UTC().Truncate(time.Millisecond)), nil
}

// Open loads the session a handle names. A legacy session file path is
// resolved through the project database it was migrated into; an old file that
// was never migrated is an error that points at the migration utility.
func Open(ref string) (*Session, error) {
	if dbPath, id, ok := ParseHandle(ref); ok {
		return openExisting(dbPath, id)
	}

	return openLegacyPath(ref)
}

// Handle joins a project database path and a session id into the opaque handle
// a client holds as session_path.
func Handle(dbPath, id string) string {
	return dbPath + handleSep + id
}

// ParseHandle splits a handle into the project database path and the session
// id inside it. A path containing a hash mark is kept whole because only the
// last hash separates the id.
func ParseHandle(handle string) (dbPath, id string, ok bool) {
	idx := strings.LastIndex(handle, handleSep)
	if idx <= 0 || idx == len(handle)-1 {
		return "", "", false
	}

	return handle[:idx], handle[idx+1:], true
}

// DBPath returns the project database path of this session.
func (s *Session) DBPath() string {
	return s.dbPath
}

// ID returns the stable identifier of this session inside its project database.
func (s *Session) ID() string {
	return s.id
}

// Kind returns the kind of the session: main, a child role or the advisor.
func (s *Session) Kind() string {
	return s.kind
}

// Handle returns the opaque session_path clients hold, "<database>#<id>".
func (s *Session) Handle() string {
	return Handle(s.dbPath, s.id)
}

// LegacyName returns the old session file a migrated session came from,
// relative to the sessions directory, or empty when it was born in the database.
func (s *Session) LegacyName() string {
	return s.legacyName
}

// Stamp returns the creation clock of the session, which the prompt compiler
// pins in the environment layer.
func (s *Session) Stamp() time.Time {
	return s.createdAt
}

// DB returns the project database connection of an opened session, nil for a
// session that has not written its first entry yet. It is how the derived
// recall index lives in the same file as the session itself.
func (s *Session) DB() *sql.DB {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.db
}

// Close flushes and closes the database connection. A session that was never
// written to has no connection, and closing one is a no-op.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("closing session database: %w", err)
	}
	s.db = nil

	return nil
}

// Current returns the deepest entry of the active branch, or nil when empty.
func (s *Session) Current() *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.current
}

// EntryByID returns the entry with the given id, or nil when the session holds
// no such entry. The id is the stable handle a memory record names.
func (s *Session) EntryByID(id string) *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.byID[id]
}

// Append writes one entry as a child of the current entry and makes it current.
func (s *Session) Append(typ string, payload any) (*Entry, error) {
	raw, err := encodePayload(payload)
	if err != nil {
		return nil, err
	}
	entry := &Entry{
		ID:      newID(),
		TS:      time.Now().UTC(),
		Type:    typ,
		Payload: raw,
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.ensure(); err != nil {
		return nil, err
	}
	if s.current != nil {
		entry.Parent = s.current.ID
	}

	ts := entry.TS.Format(time.RFC3339Nano)
	created := s.createdAt.Format(time.RFC3339Nano)
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("starting the session write: %w", err)
	}
	// The insert carries the session row so a fresh database and a restored
	// session row follow the same path; on a conflict only the activity clock
	// moves, never the creation time or the legacy alias.
	if _, err := tx.Exec(`INSERT INTO sessions(id, created_at, updated_at, kind, legacy_name) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET updated_at = excluded.updated_at`,
		s.id, created, ts, s.kind, s.legacyName); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("writing session row: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO entries(session_id, id, parent, ts, type, payload) VALUES (?, ?, ?, ?, ?, ?)`,
		s.id, entry.ID, entry.Parent, ts, entry.Type, entry.Payload); err != nil {
		_ = tx.Rollback()
		return nil, fmt.Errorf("writing session entry: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("committing session entry: %w", err)
	}

	s.updatedAt = entry.TS
	s.index(entry)

	return entry, nil
}

// AppendMessage stores one conversation message.
func (s *Session) AppendMessage(msg provider.Message) (*Entry, error) {
	return s.Append(EntryMessage, msg)
}

// AppendArtifact stores a replayable visual block beside the conversation. It
// is harness state, not a message: the model never reads it back.
func (s *Session) AppendArtifact(kind, after string, data json.RawMessage) (*Entry, error) {
	if kind != provider.ArtifactAdvisor && kind != provider.ArtifactActivity {
		return nil, fmt.Errorf("appending artifact: unknown kind %q", kind)
	}
	if !json.Valid(data) {
		return nil, errors.New("appending artifact: data is not valid JSON")
	}
	return s.Append(EntryCustom, provider.Artifact{Kind: kind, After: after, Data: data})
}

// Artifacts returns the artifacts of the active branch in append order.
func (s *Session) Artifacts() []provider.Artifact {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []provider.Artifact
	for _, entry := range s.branch() {
		if entry.Type != EntryCustom {
			continue
		}
		var art provider.Artifact
		if err := json.Unmarshal(entry.Payload, &art); err != nil || len(art.Data) == 0 ||
			(art.Kind != provider.ArtifactAdvisor && art.Kind != provider.ArtifactActivity) {
			continue
		}
		ts := entry.TS
		art.TS = &ts
		out = append(out, art)
	}

	return out
}

// LastMessageID returns the entry id of the nearest message on the active
// branch, which anchors an artifact written between messages.
func (s *Session) LastMessageID() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	for node := s.current; node != nil; node = s.byID[node.Parent] {
		if node.Type == EntryMessage {
			return node.ID
		}
	}

	return ""
}

func (s *Session) Branch() []*Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.branch()
}

// branch is Branch without the lock, for the methods that already hold it.
func (s *Session) branch() []*Entry {
	var reversed []*Entry
	for node := s.current; node != nil; {
		reversed = append(reversed, node)
		node = s.byID[node.Parent]
	}
	branch := make([]*Entry, 0, len(reversed))
	for i := len(reversed) - 1; i >= 0; i-- {
		branch = append(branch, reversed[i])
	}

	return branch
}

// Messages returns the model-visible conversation of the active branch. A
// compaction entry truncates history: its summary is returned in place of
// everything before its boundary.
// Every message carries the time its entry was written, which is what a client
// names a message by; a stand-in result of a cut short run carries none.
func (s *Session) Messages() []provider.Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	branch := s.branch()

	start := 0
	var summary provider.Message
	for _, entry := range branch {
		if entry.Type != EntryCompaction {
			continue
		}
		var compaction Compaction
		if err := json.Unmarshal(entry.Payload, &compaction); err != nil {
			continue
		}
		boundary, found := indexOfEntry(branch, compaction.Boundary)
		if !found {
			continue
		}
		start = boundary
		summary = provider.Message{Role: provider.RoleUser, Content: compaction.Summary}
		summary.TS = &entry.TS
	}

	messages := make([]provider.Message, 0, len(branch))
	if start > 0 {
		messages = append(messages, summary)
	}
	for _, entry := range branch[start:] {
		if entry.Type != EntryMessage {
			continue
		}
		var msg provider.Message
		if err := json.Unmarshal(entry.Payload, &msg); err != nil {
			continue
		}
		msg.TS = &entry.TS
		msg.EntryID = entry.ID
		messages = append(messages, msg)
	}

	return completeToolCalls(messages)
}

// Model returns the most recent model id on the active branch.
func (s *Session) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	model := ""
	for _, entry := range s.branch() {
		if entry.Type != EntryModelChange {
			continue
		}
		var change ModelChange
		if err := json.Unmarshal(entry.Payload, &change); err == nil && change.Model != "" {
			model = change.Model
		}
	}

	return model
}

// Navigate moves the active branch to the given entry and returns it.
func (s *Session) Navigate(id string) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.byID[id]
	if !ok {
		return nil, fmt.Errorf("session entry %q not found", id)
	}
	s.current = entry

	return entry, nil
}

// TruncateTo rewinds the session to the message entry id and deletes every
// entry after it on the active branch, in the database and in memory. The
// chosen message stays the tip, so the next append continues from it and the
// dropped history is gone, not branched off: this is a fork without a copy.
// Entries on other branches are left alone. It returns how many entries went.
func (s *Session) TruncateTo(id string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	branch := s.branch()
	idx, found := indexOfEntry(branch, id)
	if !found {
		return 0, fmt.Errorf("session entry %q not found on the active branch", id)
	}
	if branch[idx].Type != EntryMessage {
		return 0, fmt.Errorf("session entry %q is not a message", id)
	}
	if idx == len(branch)-1 {
		return 0, fmt.Errorf("session entry %q is already the last entry", id)
	}
	dropped := branch[idx+1:]

	if err := s.ensure(); err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting the truncate transaction: %w", err)
	}
	stmt, err := tx.Prepare(`DELETE FROM entries WHERE session_id = ? AND id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("preparing the truncate delete: %w", err)
	}
	for _, entry := range dropped {
		if _, err := stmt.Exec(s.id, entry.ID); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("deleting entry %s: %w", entry.ID, err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("closing the truncate delete: %w", err)
	}
	if _, err := tx.Exec(`UPDATE sessions SET updated_at = ? WHERE id = ?`,
		branch[idx].TS.Format(time.RFC3339Nano), s.id); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("updating the session clock: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing the truncate: %w", err)
	}

	droppedIDs := make(map[string]bool, len(dropped))
	for _, entry := range dropped {
		droppedIDs[entry.ID] = true
		delete(s.byID, entry.ID)
	}
	kept := s.entries[:0]
	for _, entry := range s.entries {
		if !droppedIDs[entry.ID] {
			kept = append(kept, entry)
		}
	}
	s.entries = kept
	s.current = branch[idx]
	s.updatedAt = branch[idx].TS

	return len(dropped), nil
}

// ensure is the lazy half of a session: an unbound session has no database
// connection, so the first write opens the project database and creates its
// schema. It runs under mu, where appends are serialized.
func (s *Session) ensure() error {
	if s.db != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.dbPath), 0o755); err != nil {
		return fmt.Errorf("creating session directory: %w", err)
	}
	db, err := openStore(s.dbPath)
	if err != nil {
		return err
	}
	s.db = db

	return nil
}

// loadDB indexes every entry of one session, oldest first. A crash between an
// INSERT and its commit leaves no torn row: the transaction either landed or
// it did not.
func (s *Session) loadDB() error {
	rows, err := s.db.Query(`SELECT id, parent, ts, type, payload FROM entries WHERE session_id = ? ORDER BY seq`, s.id)
	if err != nil {
		return fmt.Errorf("reading session entries: %w", err)
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var entry Entry
		var ts string
		if err := rows.Scan(&entry.ID, &entry.Parent, &ts, &entry.Type, &entry.Payload); err != nil {
			return fmt.Errorf("reading session entry: %w", err)
		}
		if _, known := s.byID[entry.ID]; known {
			continue
		}
		parsed, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return fmt.Errorf("parsing session entry time %q: %w", ts, err)
		}
		entry.TS = parsed
		s.index(&entry)
	}

	return rows.Err()
}

func (s *Session) index(entry *Entry) {
	s.entries = append(s.entries, entry)
	s.byID[entry.ID] = entry
	s.current = entry
}

// openExisting opens one session of an existing project database. The sentinel
// lets OpenOrNew tell a missing session from a broken database.
func openExisting(dbPath, id string) (*Session, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("opening session %q: %w", id, errSessionNotFound)
		}

		return nil, fmt.Errorf("reading session database: %w", err)
	}
	db, err := openSQL(dbPath)
	if err != nil {
		return nil, err
	}
	sess, err := loadSession(db, dbPath, id)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	sess.db = db

	return sess, nil
}

// loadSession reads the row and the entries of one session from db.
func loadSession(db *sql.DB, dbPath, id string) (*Session, error) {
	sess := &Session{
		dbPath: dbPath,
		id:     id,
		byID:   map[string]*Entry{},
		db:     db,
	}
	var createdAt, updatedAt string
	err := db.QueryRow(`SELECT created_at, updated_at, kind, legacy_name FROM sessions WHERE id = ?`, id).
		Scan(&createdAt, &updatedAt, &sess.kind, &sess.legacyName)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("session %q in %s: %w", id, filepath.Base(dbPath), errSessionNotFound)
	}
	if err != nil {
		return nil, fmt.Errorf("reading session row: %w", err)
	}
	sess.createdAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return nil, fmt.Errorf("parsing session creation time %q: %w", createdAt, err)
	}
	sess.updatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return nil, fmt.Errorf("parsing session activity time %q: %w", updatedAt, err)
	}
	if sess.kind == "" {
		sess.kind = KindMain
	}
	if err := sess.loadDB(); err != nil {
		return nil, err
	}

	return sess, nil
}

var errSessionNotFound = errors.New("session not found")

// openLegacyPath resolves an old per-session file path to the session it was
// migrated into. The file itself is never read or rewritten by a run.
func openLegacyPath(path string) (*Session, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolving session path: %w", err)
	}
	base := filepath.Base(abs)
	stem := strings.TrimSuffix(strings.TrimSuffix(base, sessionExt), legacyExt)
	prefix, ok := legacyFamilyPrefix(stem)
	if !ok {
		return nil, fmt.Errorf("opening session %s: not a session handle or a legacy session file", path)
	}
	dbPath := filepath.Join(filepath.Dir(abs), prefix+sessionExt)
	if dbPath == abs {
		return nil, fmt.Errorf("opening session %s: a project database path needs a \"#<session id>\" handle", path)
	}

	return openAlias(dbPath, base, stem, abs)
}

// openAlias finds a migrated session by its old file name or its old stem id.
func openAlias(dbPath, legacyName, id, original string) (*Session, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Stat(original); statErr == nil {
				return nil, fmt.Errorf("session %s has not been migrated: run ksh sessions migrate", filepath.Base(original))
			}

			return nil, fmt.Errorf("session %s not found in %s", filepath.Base(original), filepath.Base(dbPath))
		}

		return nil, fmt.Errorf("reading session database: %w", err)
	}
	db, err := openSQL(dbPath)
	if err != nil {
		return nil, err
	}
	var foundID string
	err = db.QueryRow(`SELECT id FROM sessions WHERE legacy_name = ? OR id = ? LIMIT 1`, legacyName, id).Scan(&foundID)
	if errors.Is(err, sql.ErrNoRows) {
		_ = db.Close()
		if _, statErr := os.Stat(original); statErr == nil {
			return nil, fmt.Errorf("session %s has not been migrated: run ksh sessions migrate", filepath.Base(original))
		}

		return nil, fmt.Errorf("session %s not found in %s", filepath.Base(original), filepath.Base(dbPath))
	}
	if err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("reading session row: %w", err)
	}
	sess, err := loadSession(db, dbPath, foundID)
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	sess.db = db

	return sess, nil
}

// openStore opens or creates a project database and creates its schema. The
// WAL switch and the schema creation take the database write lock, so both wait
// out the short busy window two connections can hit while the same project
// database is born.
func openStore(dbPath string) (*sql.DB, error) {
	db, err := openSQL(dbPath)
	if err != nil {
		return nil, err
	}
	if err := execBusyRetry(db, `PRAGMA journal_mode = WAL`); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("enabling WAL on session database: %w", err)
	}
	if err := execBusyRetry(db, storeLayout); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("creating the session layout: %w", err)
	}

	return db, nil
}

// openSQL opens one connection to a project database with the pragmas every
// writer and reader needs: a busy timeout so concurrent processes wait for the
// one write lock instead of failing, and FULL sync so an acknowledged entry
// survives a crash. WAL is a property of the database file and is enabled by
// openStore when the file is born.
func openSQL(dbPath string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", storeDSN(dbPath))
	if err != nil {
		return nil, fmt.Errorf("opening session database: %w", err)
	}
	// One connection per handle: the pool would open a second writer to the
	// same file, and SQLite allows one writer at a time.
	db.SetMaxOpenConns(1)

	return db, nil
}

func storeDSN(dbPath string) string {
	params := url.Values{}
	params.Set("_busy_timeout", fmt.Sprint(busyTimeoutMs))
	params.Set("_synchronous", "FULL")

	return dbPath + "?" + params.Encode()
}

// busyRetryAttempts and busyRetryDelay bound the retry around the database
// bootstrap statements, where SQLite can report SQLITE_BUSY before the busy
// timeout gets a chance to wait.
const (
	busyRetryAttempts = 5
	busyRetryDelay    = 25 * time.Millisecond
)

func execBusyRetry(db *sql.DB, statement string) error {
	var err error
	for attempt := 0; attempt < busyRetryAttempts; attempt++ {
		if _, err = db.Exec(statement); err == nil || !isBusyErr(err) {
			return err
		}
		time.Sleep(busyRetryDelay)
	}

	return err
}

func isBusyErr(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()

	return strings.Contains(msg, "SQLITE_BUSY") || strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked")
}

func newUnbound(dbPath, id, kind string, at time.Time) *Session {
	if kind == "" {
		kind = KindMain
	}

	return &Session{
		dbPath:    dbPath,
		id:        id,
		kind:      kind,
		createdAt: at,
		updatedAt: at,
		byID:      map[string]*Entry{},
	}
}

// indexOfEntry returns the position of id within branch.
func indexOfEntry(branch []*Entry, id string) (int, bool) {
	for i, entry := range branch {
		if entry.ID == id {
			return i, true
		}
	}

	return 0, false
}

// completeToolCalls makes the history one an endpoint accepts: every tool
// call is answered and no tool result is orphaned. A run cut short after
// the model asked for tools leaves calls without results, and an endpoint
// rejects the whole request for them. The file is not touched: the repair
// is on the model-visible copy only.
func completeToolCalls(messages []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if len(msg.ToolCalls) == 0 {
			if msg.Role != provider.RoleTool {
				out = append(out, msg)
			}
			continue
		}

		wanted := make(map[string]bool, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			wanted[call.ID] = true
		}
		answered := make(map[string]bool, len(msg.ToolCalls))
		var results []provider.Message
		j := i + 1
		for ; j < len(messages) && messages[j].Role == provider.RoleTool; j++ {
			id := messages[j].ToolCallID
			if !wanted[id] || answered[id] {
				continue
			}
			answered[id] = true
			results = append(results, messages[j])
		}

		out = append(out, msg)
		out = append(out, results...)
		for _, call := range msg.ToolCalls {
			if !answered[call.ID] {
				out = append(out, provider.Message{
					Role:       provider.RoleTool,
					ToolCallID: call.ID,
					Name:       call.Name,
					Content:    interruptedResult,
				})
			}
		}
		i = j - 1
	}

	return out
}

func encodePayload(payload any) (json.RawMessage, error) {
	if payload == nil {
		return nil, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encoding session payload: %w", err)
	}

	return raw, nil
}

// newID returns a sortable, collision-resistant identifier used for session
// and entry ids.
func newID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}

	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(buf[:]))
}
