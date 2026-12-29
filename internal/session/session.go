// Package session stores a conversation as an append-only SQLite tree, where
// every entry points at its parent and the current entry selects the branch.
// Legacy JSONL session files are migrated to SQLite on first append.
package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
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

// sessionExt is the file extension that marks a session file of a family.
const sessionExt = ".db"

// legacyExt is the extension of the JSONL session files an older version
// wrote. They are read on open and migrated to SQLite on the first append.
const legacyExt = ".jsonl"

// indexExt is the suffix of the derived recall index beside a session file.
const indexExt = ".idx.db"

// maxLineBytes bounds one line of a session file. A message carries its
// images base64-encoded, so the bound sits above the protocol record limit
// that caps what a client can put into one message.
const maxLineBytes = 64 << 20

// interruptedResult stands in for a tool call whose result was never
// recorded, which is what a run cut short after the model asked for tools
// leaves behind.
const interruptedResult = "[interrupted: no result was recorded for this call]"

// Entry is one line of a session file.
type Entry struct {
	ID      string          `json:"id"`
	Parent  string          `json:"parent,omitempty"`
	TS      time.Time       `json:"ts"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Compaction is the payload of EntryCompaction: a summary that stands in for
// messages before Boundary. Older entries stay in the file, per the
// append-only invariant.
type Compaction struct {
	Summary  string `json:"summary"`
	Boundary string `json:"boundary"`
}

// ModelChange is the payload of EntryModelChange.
type ModelChange struct {
	Model string `json:"model"`
}

// Session is an open session file with its in-memory tree index. Every
// method takes mu: the agent loop appends on its own goroutine while the
// transport loop switches models or reads the history on another, and two
// appends racing on current would split the tree.
type Session struct {
	path    string
	entries []*Entry
	byID    map[string]*Entry
	current *Entry
	db      *sql.DB

	mu sync.Mutex
}

// Open loads the session at path when the file exists and stays unbound when it
// does not: a run that never writes an entry must not leave an empty file
// behind, so the file appears with the first Append. A legacy JSONL file is
// read into memory and migrated to SQLite on the first append, so opening a
// session for a listing never rewrites it.
func Open(path string) (*Session, error) {
	sess := &Session{
		path: path,
		byID: map[string]*Entry{},
	}
	info, err := os.Stat(path)
	switch {
	case err == nil && info.IsDir():
		return nil, fmt.Errorf("opening session file: %s is a directory", filepath.Base(path))
	case err == nil && strings.HasSuffix(path, legacyExt):
		if err := sess.loadJSONL(path); err != nil {
			return nil, err
		}
	case err == nil:
		if err := sess.openStore(path); err != nil {
			return nil, err
		}
		if err := sess.loadDB(); err != nil {
			_ = sess.Close()
			return nil, err
		}
	case errors.Is(err, os.ErrNotExist):
		// Unbound: the file of this session is written by its first entry.
		if strings.HasSuffix(path, legacyExt) {
			if _, serr := os.Stat(dbPathFor(path)); serr == nil {
				if err := sess.openStore(dbPathFor(path)); err != nil {
					return nil, err
				}
				if err := sess.loadDB(); err != nil {
					_ = sess.Close()
					return nil, err
				}
				sess.path = dbPathFor(path)
			}
		}
	default:
		return nil, fmt.Errorf("reading session file: %w", err)
	}
	return sess, nil
}

// openStore opens the SQLite database at path, creating the entries table on
// a fresh file.
func (s *Session) openStore(path string) error {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return fmt.Errorf("opening session database: %w", err)
	}
	// One connection is the writer and the reader at once: a pool would open a
	// second writer, and SQLite refuses it even in WAL mode.
	db.SetMaxOpenConns(1)
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		_ = db.Close()
		return fmt.Errorf("enabling WAL on session database: %w", err)
	}
	if _, err := db.Exec(`PRAGMA synchronous = FULL`); err != nil {
		_ = db.Close()
		return fmt.Errorf("setting synchronous on session database: %w", err)
	}
	if _, err := db.Exec(`PRAGMA busy_timeout = 5000`); err != nil {
		_ = db.Close()
		return fmt.Errorf("setting busy_timeout on session database: %w", err)
	}
	if _, err := db.Exec(`CREATE TABLE IF NOT EXISTS entries (
		seq INTEGER PRIMARY KEY AUTOINCREMENT,
		id TEXT NOT NULL UNIQUE,
		parent TEXT NOT NULL DEFAULT '',
		ts TEXT NOT NULL,
		type TEXT NOT NULL,
		payload BLOB NOT NULL
	)`); err != nil {
		_ = db.Close()
		return fmt.Errorf("creating the session table: %w", err)
	}
	s.db = db
	return nil
}

// ensure is the lazy half of Open: an unbound session has no file, so the first
// write makes the directory and the database. It runs under mu, where appends
// are serialized, so one database is opened once. A session opened from a
// legacy JSONL file migrates here: the entries already in memory go into the
// new database, and the JSONL file is removed.
func (s *Session) ensure() error {
	if s.db != nil {
		return nil
	}
	target := dbPathFor(s.path)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return fmt.Errorf("creating session directory: %w", err)
	}
	_, statErr := os.Stat(target)
	if err := s.openStore(target); err != nil {
		return err
	}
	if statErr == nil {
		// Another handle or an earlier migration created the database: read
		// what it holds so the append chains onto its tip and no row is lost.
		if err := s.loadDB(); err != nil {
			return err
		}
	}
	if len(s.entries) > 0 {
		if err := s.migrateEntries(); err != nil {
			return err
		}
	}
	if target != s.path {
		s.path = target
		if strings.HasSuffix(target, sessionExt) {
			_ = os.Remove(strings.TrimSuffix(target, sessionExt) + legacyExt)
		}
	}
	return nil
}

// migrateEntries writes the entries loaded from a legacy JSONL file into the
// new database, in one transaction.
func (s *Session) migrateEntries() error {
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("starting the migration transaction: %w", err)
	}
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO entries(id, parent, ts, type, payload) VALUES (?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("preparing the migration insert: %w", err)
	}
	for _, entry := range s.entries {
		if _, err := stmt.Exec(entry.ID, entry.Parent, entry.TS.Format(time.RFC3339Nano), entry.Type, entry.Payload); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return fmt.Errorf("migrating entry %s: %w", entry.ID, err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return fmt.Errorf("closing the migration insert: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("committing the migration: %w", err)
	}
	return nil
}

// dbPathFor is the SQLite database of a session path: a legacy JSONL path
// maps to its .db sibling, any other path is already the database.
func dbPathFor(path string) string {
	if strings.HasSuffix(path, legacyExt) {
		return strings.TrimSuffix(path, legacyExt) + sessionExt
	}
	return path
}

// Path returns the file backing this session.
func (s *Session) Path() string {
	return s.path
}

// Latest returns the newest session file of a family: the files in dir whose
// name starts with prefix. Newest means last modified, with the name as the
// tie-break so two files written in the same second resolve the same way on
// every run. found is false when the family is empty.
func Latest(dir, prefix string) (path string, found bool, err error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	type candidate struct {
		path    string
		modTime time.Time
	}
	var newest candidate

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !isSessionFile(name) {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return "", false, fmt.Errorf("reading session info for %s: %w", name, statErr)
		}
		candidatePath := filepath.Join(dir, name)
		if newest.path == "" || info.ModTime().After(newest.modTime) ||
			(info.ModTime().Equal(newest.modTime) && name > filepath.Base(newest.path)) {
			newest = candidate{path: candidatePath, modTime: info.ModTime()}
		}
	}

	return newest.path, newest.path != "", nil
}

// firstTextRunes caps the title a picker shows for one session.
const firstTextRunes = 70

// Summary is one session file of a family, described for a picker: the client
// shows the list, the path is the handle a later resume_session command uses.
type Summary struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	ModifiedAt time.Time `json:"modified_at"`
	Messages   int       `json:"messages"`
	FirstText  string    `json:"first_text,omitempty"`
	Model      string    `json:"model,omitempty"`
	Active     bool      `json:"active,omitempty"`
}

// List describes every session file of a family, newest first, which is the
// order a picker wants. Reading a file is best effort: a session that cannot
// be parsed is reported with what is known about it, because a broken history
// is still a history the user may want to see and delete.
func List(dir, prefix, activePath string) ([]Summary, error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return nil, nil
		}

		return nil, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	summaries := make([]Summary, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !isSessionFile(name) {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil, fmt.Errorf("reading session info for %s: %w", name, statErr)
		}

		path := filepath.Join(dir, name)
		summary := Summary{Path: path, Name: name, ModifiedAt: info.ModTime()}
		if opened, openErr := Open(path); openErr == nil {
			summary.Messages, summary.FirstText, summary.Model = describe(opened)
			_ = opened.Close()
		}
		summary.Active = sameFile(path, activePath)
		summaries = append(summaries, summary)
	}

	sort.Slice(summaries, func(i, j int) bool {
		if !summaries[i].ModifiedAt.Equal(summaries[j].ModifiedAt) {
			return summaries[i].ModifiedAt.After(summaries[j].ModifiedAt)
		}

		return summaries[i].Name > summaries[j].Name
	})

	return summaries, nil
}

// describe reports what a picker shows about one session: how many messages it
// holds, the first user line as its title, and the model it last used.
func describe(s *Session) (messages int, firstText, model string) {
	for _, msg := range s.Messages() {
		if msg.Role == provider.RoleUser {
			messages++
			if firstText == "" {
				firstText = oneLine(msg.Content, firstTextRunes)
			}
		}
	}

	return messages, firstText, s.Model()
}

// oneLine flattens text to a single line of at most limit runes.
func oneLine(text string, limit int) string {
	flattened := strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " ")
	runes := []rune(flattened)
	if len(runes) > limit {
		return string(runes[:limit]) + "..."
	}

	return flattened
}

// sameFile compares two paths as the same file, tolerating an empty side.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)

	return errA == nil && errB == nil && absA == absB
}

// FamilyPath resolves a path a client named into one file of the project's
// session family, refusing anything outside it: the path arrives from a client,
// and the agent must not be steered into an arbitrary file of the session
// directory.
func FamilyPath(dir, prefix, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolving session path: %w", err)
	}
	if filepath.Dir(abs) != dir || !strings.HasPrefix(filepath.Base(abs), prefix) || !isSessionFile(abs) {
		return "", fmt.Errorf("session %s does not belong to the family %s", filepath.Base(abs), prefix)
	}

	return abs, nil
}

// Delete removes one session file of a family, named by path. The open session
// is refused: its file is held by the running agent, and an unlinked file keeps
// taking writes a reader will never see.
func Delete(dir, prefix, path, activePath string) (string, error) {
	abs, err := FamilyPath(dir, prefix, path)
	if err != nil {
		return "", err
	}
	if sameFile(abs, activePath) {
		return "", fmt.Errorf("session %s is the open session: open another one before deleting it",
			filepath.Base(abs))
	}
	if err := os.Remove(abs); err != nil {
		return "", fmt.Errorf("deleting session %s: %w", filepath.Base(abs), err)
	}
	removeIndexSidecars(abs)

	return abs, nil
}

// DeleteAll removes every session file of a family except the open one, and
// reports how many files went.
func DeleteAll(dir, prefix, activePath string) (int, error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, nil
		}

		return 0, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !isSessionFile(name) {
			continue
		}
		path := filepath.Join(dir, name)
		if sameFile(path, activePath) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("deleting session %s: %w", name, err)
		}
		removeIndexSidecars(path)
		removed++
	}

	return removed, nil
}

// isSessionFile reports a name that marks a session file of a family: a
// current SQLite database or a legacy JSONL file.
func isSessionFile(name string) bool {
	if strings.HasSuffix(name, indexExt) {
		return false
	}
	return strings.HasSuffix(name, sessionExt) || strings.HasSuffix(name, legacyExt)
}

// sessionStampLayout is the clock a session file name carries: the family
// prefix is the stem with the stamp stripped.
const sessionStampLayout = "20060102-150405.000"

// FamilyOf returns the directory and name prefix of the family a session path
// belongs to. A stamped name (prefix + stamp + extension) yields the family
// prefix; an unstamped name yields its whole stem, so List with that prefix
// finds only identically named files.
func FamilyOf(path string) (dir, prefix string) {
	dir = filepath.Dir(path)
	stem := strings.TrimSuffix(strings.TrimSuffix(filepath.Base(path), sessionExt), legacyExt)
	if len(stem) > len(sessionStampLayout)+1 {
		if _, err := time.Parse(sessionStampLayout, stem[len(stem)-len(sessionStampLayout):]); err == nil {
			return dir, stem[:len(stem)-len(sessionStampLayout)-1]
		}
	}
	return dir, stem
}

// removeIndexSidecars drops the derived recall index of a session file: the
// .idx.db and its WAL sidecars, plus the WAL sidecars of a SQLite session
// database itself. A missing index is not an error: most sessions are never
// searched, so no index was ever built.
func removeIndexSidecars(path string) {
	base := strings.TrimSuffix(strings.TrimSuffix(path, sessionExt), legacyExt) + indexExt
	_ = os.Remove(base)
	_ = os.Remove(base + "-wal")
	_ = os.Remove(base + "-shm")
	if strings.HasSuffix(path, sessionExt) {
		_ = os.Remove(path + "-wal")
		_ = os.Remove(path + "-shm")
	}
}

// Close flushes and closes the backing file. A session that was never written
// to has no file, and closing one is a no-op.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.db == nil {
		return nil
	}
	if err := s.db.Close(); err != nil {
		return fmt.Errorf("closing session database: %w", err)
	}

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
	if _, err := s.db.Exec(`INSERT INTO entries(id, parent, ts, type, payload) VALUES (?, ?, ?, ?, ?)`,
		entry.ID, entry.Parent, entry.TS.Format(time.RFC3339Nano), entry.Type, entry.Payload); err != nil {
		return nil, fmt.Errorf("writing session entry: %w", err)
	}

	s.index(entry)
	return entry, nil
}

// AppendMessage stores one conversation message.
func (s *Session) AppendMessage(msg provider.Message) (*Entry, error) {
	return s.Append(EntryMessage, msg)
}

// Branch returns the active branch from root to current, oldest first.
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
	// ensure may have reloaded the database: re-check the tip, since a reload
	// keeps the same branch, so idx still names the same entry.
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting the truncate transaction: %w", err)
	}
	stmt, err := tx.Prepare(`DELETE FROM entries WHERE id = ?`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("preparing the truncate delete: %w", err)
	}
	for _, entry := range dropped {
		if _, err := stmt.Exec(entry.ID); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("deleting entry %s: %w", entry.ID, err)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("closing the truncate delete: %w", err)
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
	return len(dropped), nil
}

// loadDB indexes every entry of the database, oldest first. A crash between
// an INSERT and its commit leaves no torn row: the transaction either landed
// or it did not.
func (s *Session) loadDB() error {
	rows, err := s.db.Query(`SELECT id, parent, ts, type, payload FROM entries ORDER BY seq`)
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

// loadJSONL indexes a legacy JSONL session file. A crash between a write and
// its sync can leave a torn line at the very end; it is dropped, because the
// file is migrated to SQLite on the first append and a session that cannot be
// opened loses everything before that line as well.
func (s *Session) loadJSONL(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("reading session file: %w", err)
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	scanner.Split(splitLines)
	line := 0
	for scanner.Scan() {
		raw := scanner.Bytes()
		line++
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}
		var entry Entry
		if err := json.Unmarshal(raw, &entry); err != nil || entry.ID == "" {
			if !bytes.HasSuffix(raw, []byte("\n")) {
				break // torn tail: drop the fragment, keep what is before it
			}
			if err != nil {
				return fmt.Errorf("parsing session file line %d: %w", line, err)
			}
			return fmt.Errorf("parsing session file line %d: entry has no id", line)
		}
		s.index(&entry)
	}
	return scanner.Err()
}

func (s *Session) index(entry *Entry) {
	s.entries = append(s.entries, entry)
	s.byID[entry.ID] = entry
	s.current = entry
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

// splitLines yields lines with their terminator, so the byte offset of
// every line is exact and a final line without one is recognizable.
func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	return 0, nil, nil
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

// newID returns a sortable, collision-resistant entry identifier.
func newID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(buf[:]))
}
