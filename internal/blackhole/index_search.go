package blackhole

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// The recall index lives in derived tables of the project session database:
// the session stays the source of truth, the tables can be dropped and rebuilt.
// Search goes through them when enabled; any index error falls back to the
// in-memory BM25 path, so a broken index never changes an answer.

const recallSchemaVersion = "1"

// recallLayout is the DDL of the derived index. It runs on a fresh database
// and again after a schema drop, so both paths build exactly the same tables.
const recallLayout = `
CREATE TABLE IF NOT EXISTS recall_meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS recall_state (
  session_id    TEXT PRIMARY KEY,
  tip_id        TEXT NOT NULL DEFAULT '',
  indexed_count INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE IF NOT EXISTS recall_docs (
  id         INTEGER PRIMARY KEY AUTOINCREMENT,
  session_id TEXT NOT NULL,
  ordinal    INTEGER NOT NULL,
  entry_id   TEXT NOT NULL,
  role       TEXT NOT NULL,
  name       TEXT NOT NULL DEFAULT '',
  ts         TEXT NOT NULL,
  doc        TEXT NOT NULL,
  doc_file   TEXT NOT NULL DEFAULT '',
  UNIQUE(session_id, entry_id)
);
CREATE INDEX IF NOT EXISTS recall_docs_session ON recall_docs(session_id, ordinal);
CREATE VIRTUAL TABLE IF NOT EXISTS recall_docs_fts USING fts5(
  doc, content='recall_docs', content_rowid='id',
  tokenize="unicode61 tokenchars '_'");
CREATE VIRTUAL TABLE IF NOT EXISTS recall_docs_file_fts USING fts5(
  doc_file, content='recall_docs', content_rowid='id',
  tokenize="unicode61 tokenchars '_'");
CREATE TRIGGER IF NOT EXISTS recall_docs_ai AFTER INSERT ON recall_docs BEGIN
  INSERT INTO recall_docs_fts(rowid, doc) VALUES (new.id, new.doc);
  INSERT INTO recall_docs_file_fts(rowid, doc_file) VALUES (new.id, new.doc_file);
END;
CREATE TRIGGER IF NOT EXISTS recall_docs_ad AFTER DELETE ON recall_docs BEGIN
  INSERT INTO recall_docs_fts(recall_docs_fts, rowid, doc) VALUES('delete', old.id, old.doc);
  INSERT INTO recall_docs_file_fts(recall_docs_file_fts, rowid, doc_file) VALUES('delete', old.id, old.doc_file);
END;
CREATE TRIGGER IF NOT EXISTS recall_docs_au AFTER UPDATE ON recall_docs BEGIN
  INSERT INTO recall_docs_fts(recall_docs_fts, rowid, doc) VALUES('delete', old.id, old.doc);
  INSERT INTO recall_docs_fts(rowid, doc) VALUES (new.id, new.doc);
  INSERT INTO recall_docs_file_fts(recall_docs_file_fts, rowid, doc_file) VALUES('delete', old.id, old.doc_file);
  INSERT INTO recall_docs_file_fts(rowid, doc_file) VALUES (new.id, new.doc_file);
END;
`

// ensureRecallIndex creates the derived tables and drops them when the stored
// schema version differs: the rows are derived, so rebuilding is cheaper than
// migrating.
func ensureRecallIndex(db *sql.DB) error {
	if _, err := db.Exec(recallLayout); err != nil {
		return fmt.Errorf("creating the recall index layout: %w", err)
	}
	var stored string
	err := db.QueryRow(`SELECT value FROM recall_meta WHERE key = ?`, "schema").Scan(&stored)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("reading the recall index schema: %w", err)
	}
	if stored != "" && stored != recallSchemaVersion {
		if err := dropRecallIndex(db); err != nil {
			return err
		}
		if _, err := db.Exec(recallLayout); err != nil {
			return fmt.Errorf("recreating the recall index layout: %w", err)
		}
	}
	if _, err := db.Exec(`INSERT INTO recall_meta(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, "schema", recallSchemaVersion); err != nil {
		return fmt.Errorf("writing the recall index schema: %w", err)
	}

	return nil
}

func dropRecallIndex(db *sql.DB) error {
	for _, statement := range []string{
		`DROP TRIGGER IF EXISTS recall_docs_ai`,
		`DROP TRIGGER IF EXISTS recall_docs_ad`,
		`DROP TRIGGER IF EXISTS recall_docs_au`,
		`DROP TABLE IF EXISTS recall_docs_fts`,
		`DROP TABLE IF EXISTS recall_docs_file_fts`,
		`DROP TABLE IF EXISTS recall_docs`,
		`DROP TABLE IF EXISTS recall_state`,
		`DROP TABLE IF EXISTS recall_meta`,
	} {
		if _, err := db.Exec(statement); err != nil {
			return fmt.Errorf("dropping the recall index: %w", err)
		}
	}

	return nil
}

// indexedHits answers a text query through the derived FTS5 tables. The second
// result is false when the index could not serve the query and the caller
// falls back to the in-memory search.
func (f *Feature) indexedHits(sess *session.Session, q Query) ([]hit, bool) {
	db := sess.DB()
	if db == nil {
		return nil, false
	}
	count, err := openAndCatchUp(db, sess)
	if err != nil {
		// A broken layout is a cache miss, not an error: reset the derived
		// tables and build them fresh once, then give up on the index.
		if resetErr := resetRecallIndex(db); resetErr != nil {
			return nil, false
		}
		count, err = openAndCatchUp(db, sess)
	}
	if err != nil || count == 0 {
		return nil, false
	}
	if looksRegex(q.Text) {
		hits, ok := regexFromIndex(db, sess, q)
		if !ok {
			return nil, false
		}

		return hits, true
	}

	return ftsSearch(db, sess, q)
}

func resetRecallIndex(db *sql.DB) error {
	if err := dropRecallIndex(db); err != nil {
		return err
	}

	return ensureRecallIndex(db)
}

// openAndCatchUp ensures the derived layout and brings the session rows up to
// the active branch.
func openAndCatchUp(db *sql.DB, sess *session.Session) (int, error) {
	if err := ensureRecallIndex(db); err != nil {
		return 0, err
	}

	return catchUp(db, sess)
}

// catchUp indexes the message records the session has not seen yet. The tip is
// the last indexed record id; a tip that is not on the branch (a Navigate, a
// truncated history) rebuilds the session rows. Returns the number of message
// records on the branch.
func catchUp(db *sql.DB, sess *session.Session) (int, error) {
	var tip string
	var indexed int
	err := db.QueryRow(`SELECT tip_id, indexed_count FROM recall_state WHERE session_id = ?`, sess.ID()).
		Scan(&tip, &indexed)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading the recall state: %w", err)
	}

	var records []*session.Entry
	for _, record := range sess.Branch() {
		if record.Type == session.EntryMessage {
			records = append(records, record)
		}
	}
	start := 0
	rebuild := false
	if tip != "" {
		found := -1
		for i, record := range records {
			if record.ID == tip {
				found = i

				break
			}
		}
		if found < 0 {
			rebuild = true
		} else {
			start = found + 1
		}
	}
	if !rebuild && start >= len(records) {
		return len(records), nil
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting the recall catch-up: %w", err)
	}
	if rebuild {
		if _, err := tx.Exec(`DELETE FROM recall_docs WHERE session_id = ?`, sess.ID()); err != nil {
			_ = tx.Rollback()
			return 0, fmt.Errorf("clearing the session index rows: %w", err)
		}
		start = 0
	}
	stmt, err := tx.Prepare(`INSERT INTO recall_docs(session_id, ordinal, entry_id, role, name, ts, doc, doc_file)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("preparing the recall catch-up insert: %w", err)
	}
	for i := start; i < len(records); i++ {
		entry, err := parseMessageRecord(records[i], i+1)
		if err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, err
		}
		if _, err := stmt.Exec(sess.ID(), entry.Index, entry.ID, entry.Role, entry.Name,
			records[i].TS.Format("2006-01-02T15:04:05Z07:00"),
			docText(entry, ModeAll), docText(entry, ModeFile)); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("indexing entry #%d: %w", entry.Index, err)
		}
	}
	_ = stmt.Close()
	stateTip := ""
	if len(records) > 0 {
		stateTip = records[len(records)-1].ID
	}
	if _, err := tx.Exec(`INSERT INTO recall_state(session_id, tip_id, indexed_count) VALUES (?, ?, ?)
		ON CONFLICT(session_id) DO UPDATE SET tip_id = excluded.tip_id, indexed_count = excluded.indexed_count`,
		sess.ID(), stateTip, len(records)); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("writing the recall state: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing the recall catch-up: %w", err)
	}

	return len(records), nil
}

// parseMessageRecord decodes one message record into the Entry the search
// works on. The index number is the ordinal among message records of the
// branch, the same numbering Load assigns.
func parseMessageRecord(record *session.Entry, index int) (Entry, error) {
	var msg provider.Message
	if err := json.Unmarshal(record.Payload, &msg); err != nil {
		return Entry{}, fmt.Errorf("parsing session entry %s: %w", record.ID, err)
	}

	return Entry{
		Index: index,
		ID:    record.ID,
		Role:  msg.Role,
		Name:  msg.Name,
		Text:  msg.Content,
		Calls: msg.ToolCalls,
	}, nil
}

// ftsSearch ranks entries by FTS5 bm25 over the query terms, newest first on
// a tie, and drops the hits under a fifth of the best score, like bm25Hits.
func ftsSearch(db *sql.DB, sess *session.Session, q Query) ([]hit, bool) {
	terms := uniqueTerms(tokenize(q.Text))
	if len(terms) == 0 {
		return nil, false
	}
	table, docColumn := "recall_docs_fts", "doc"
	if q.Mode == ModeFile {
		table, docColumn = "recall_docs_file_fts", "doc_file"
	}
	expr := make([]string, 0, len(terms))
	for _, term := range terms {
		expr = append(expr, `"`+term+`"`)
	}
	match := strings.Join(expr, " OR ")
	query := fmt.Sprintf(
		`SELECT d.ordinal, bm25(%s), d.%s FROM %s JOIN recall_docs d ON d.id = %s.rowid `+
			`WHERE %s MATCH ? AND d.session_id = ? ORDER BY bm25(%s) ASC, d.ordinal DESC`,
		table, docColumn, table, table, table, table)
	rows, err := db.Query(query, match, sess.ID())
	if err != nil {
		return nil, false
	}
	defer func() { _ = rows.Close() }()

	type scored struct {
		id    int
		score float64
		doc   string
	}
	var found []scored
	for rows.Next() {
		var item scored
		if err := rows.Scan(&item.id, &item.score, &item.doc); err != nil {
			return nil, false
		}
		item.score = -item.score
		found = append(found, item)
	}
	if err := rows.Err(); err != nil {
		return nil, false
	}
	if len(found) == 0 {
		return nil, true
	}
	floor := found[0].score * relativeFloor
	kept := found[:0]
	for _, item := range found {
		if item.score >= floor {
			kept = append(kept, item)
		}
	}
	found = kept

	want := make(map[int]string, len(found))
	for _, item := range found {
		want[item.id] = item.doc
	}
	entries, ok := resolveEntries(sess, want)
	if !ok {
		return nil, false
	}
	pattern := termPattern(terms)
	hits := make([]hit, 0, len(found))
	for _, item := range found {
		entry, ok := entries[item.id]
		if !ok {
			continue
		}
		hits = append(hits, hit{Entry: entry, Snippet: snippet(item.doc, pattern), Score: item.score})
	}

	return hits, true
}

// resolveEntries parses only the branch records the index named, in one pass
// over the branch, so a hit set never pays for the whole history.
func resolveEntries(sess *session.Session, want map[int]string) (map[int]Entry, bool) {
	entries := make(map[int]Entry, len(want))
	next := 0
	for _, record := range sess.Branch() {
		if record.Type != session.EntryMessage {
			continue
		}
		next++
		if _, ok := want[next]; !ok {
			continue
		}
		entry, err := parseMessageRecord(record, next)
		if err != nil {
			return nil, false
		}
		entries[next] = entry
	}

	return entries, true
}

// regexFromIndex matches a pattern against the docs the index holds, so a
// regex query reads the cache instead of re-parsing the whole file. Only the
// matched records are parsed into entries.
func regexFromIndex(db *sql.DB, sess *session.Session, q Query) ([]hit, bool) {
	pattern := compileRegex(q.Text)
	if pattern == nil {
		return nil, true
	}
	column := "doc"
	if q.Mode == ModeFile {
		column = "doc_file"
	}
	rows, err := db.Query(fmt.Sprintf(`SELECT ordinal, %s FROM recall_docs WHERE session_id = ? ORDER BY ordinal`, column), sess.ID())
	if err != nil {
		return nil, false
	}
	defer func() { _ = rows.Close() }()
	want := make(map[int]string)
	scores := make(map[int]float64)
	for rows.Next() {
		var id int
		var doc string
		if err := rows.Scan(&id, &doc); err != nil {
			return nil, false
		}
		matches := pattern.FindAllStringIndex(doc, -1)
		if len(matches) == 0 {
			continue
		}
		want[id] = doc
		scores[id] = float64(len(matches))
	}
	if err := rows.Err(); err != nil {
		return nil, false
	}
	entries, ok := resolveEntries(sess, want)
	if !ok {
		return nil, false
	}
	hits := make([]hit, 0, len(want))
	for id, doc := range want {
		entry, ok := entries[id]
		if !ok {
			continue
		}
		hits = append(hits, hit{Entry: entry, Snippet: snippet(doc, pattern), Score: scores[id]})
	}
	sortHits(hits)

	return hits, true
}
