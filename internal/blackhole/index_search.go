package blackhole

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"

	_ "modernc.org/sqlite"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// The SQLite FTS5 index is a derived cache next to the JSONL session file: the
// session stays the source of truth, the index can be deleted and rebuilt.
// Search goes through it when enabled; any index error falls back to the
// in-memory BM25 path, so a broken index never changes an answer.

const indexSchemaVersion = "1"

const (
	metaSchema       = "schema"
	metaSourcePath   = "source_path"
	metaTipID        = "tip_id"
	metaIndexedCount = "indexed_count"
)

// indexLayout is the DDL of the index. It runs on a fresh file and again after
// a schema drop, so both paths build exactly the same tables.
const indexLayout = `
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS docs (
  id        INTEGER PRIMARY KEY,
  entry_id  TEXT NOT NULL,
  role      TEXT NOT NULL,
  name      TEXT NOT NULL DEFAULT '',
  ts        TEXT NOT NULL,
  doc       TEXT NOT NULL,
  doc_file  TEXT NOT NULL DEFAULT ''
);
CREATE VIRTUAL TABLE IF NOT EXISTS docs_fts USING fts5(
  doc, content='docs', content_rowid='id',
  tokenize="unicode61 tokenchars '_'");
CREATE VIRTUAL TABLE IF NOT EXISTS docs_file_fts USING fts5(
  doc_file, content='docs', content_rowid='id',
  tokenize="unicode61 tokenchars '_'");
CREATE TRIGGER IF NOT EXISTS docs_ai AFTER INSERT ON docs BEGIN
  INSERT INTO docs_fts(rowid, doc) VALUES (new.id, new.doc);
  INSERT INTO docs_file_fts(rowid, doc_file) VALUES (new.id, new.doc_file);
END;
CREATE TRIGGER IF NOT EXISTS docs_ad AFTER DELETE ON docs BEGIN
  INSERT INTO docs_fts(docs_fts, rowid, doc) VALUES('delete', old.id, old.doc);
  INSERT INTO docs_file_fts(docs_file_fts, rowid, doc_file) VALUES('delete', old.id, old.doc_file);
END;
CREATE TRIGGER IF NOT EXISTS docs_au AFTER UPDATE ON docs BEGIN
  INSERT INTO docs_fts(docs_fts, rowid, doc) VALUES('delete', old.id, old.doc);
  INSERT INTO docs_fts(rowid, doc) VALUES (new.id, new.doc);
  INSERT INTO docs_file_fts(docs_file_fts, rowid, doc_file) VALUES('delete', old.id, old.doc_file);
  INSERT INTO docs_file_fts(rowid, doc_file) VALUES (new.id, new.doc_file);
END;
`

// indexPath is the index file next to the session: session.db -> session.idx.db.
func indexPath(sessPath string) string {
	if strings.HasSuffix(sessPath, ".jsonl") {
		return strings.TrimSuffix(sessPath, ".jsonl") + ".idx.db"
	}
	if strings.HasSuffix(sessPath, ".db") {
		return strings.TrimSuffix(sessPath, ".db") + ".idx.db"
	}
	return sessPath + ".idx.db"
}

// openIndex opens the index file, creating the layout on a fresh file.
func openIndex(path string) (*sql.DB, error) {
	db, err := sql.Open("sqlite", indexDSN(path))
	if err != nil {
		return nil, fmt.Errorf("opening index %s: %w", path, err)
	}
	// One connection is the writer and the reader at once: a pool would open a
	// second writer, and SQLite refuses it even in WAL mode.
	db.SetMaxOpenConns(1)
	if err := migrateIndex(db); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

// indexDSN carries the pragmas in the DSN so every connection the pool opens
// gets them, not just the first one.
func indexDSN(path string) string {
	params := url.Values{}
	params.Add("_pragma", "journal_mode(WAL)")
	params.Add("_pragma", "synchronous(NORMAL)")
	params.Add("_pragma", "busy_timeout(5000)")
	return path + "?" + params.Encode()
}

// migrateIndex creates the layout and drops it when the stored schema version
// differs: the rows are derived, so rebuilding is cheaper than migrating.
func migrateIndex(db *sql.DB) error {
	if _, err := db.Exec(indexLayout); err != nil {
		return fmt.Errorf("creating the index layout: %w", err)
	}
	stored, err := metaGet(db, metaSchema)
	if err != nil {
		return err
	}
	if stored != "" && stored != indexSchemaVersion {
		for _, statement := range []string{
			`DROP TABLE IF EXISTS docs_fts`,
			`DROP TABLE IF EXISTS docs_file_fts`,
			`DROP TABLE IF EXISTS docs`,
			`DROP TABLE IF EXISTS meta`,
		} {
			if _, err := db.Exec(statement); err != nil {
				return fmt.Errorf("dropping an old index: %w", err)
			}
		}
		if _, err := db.Exec(indexLayout); err != nil {
			return fmt.Errorf("recreating the index layout: %w", err)
		}
	}
	return metaSet(db, metaSchema, indexSchemaVersion)
}

func metaGet(db *sql.DB, key string) (string, error) {
	var value string
	err := db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading index meta %s: %w", key, err)
	}
	return value, nil
}

func metaSet(db *sql.DB, key, value string) error {
	if _, err := db.Exec(
		`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value); err != nil {
		return fmt.Errorf("writing index meta %s: %w", key, err)
	}
	return nil
}

// indexedSearch answers a text query through the FTS5 index. The second
// result is false when the index could not serve the query and the caller
// falls back to the in-memory search.
func (f *Feature) indexedSearch(sess *session.Session, q Query, budget int) (string, bool) {
	path := indexPath(sess.Path())
	db, count, err := openAndCatchUp(path, sess)
	if err != nil {
		// A broken file is a cache miss, not an error: delete it and build
		// fresh once, and only then give up on the index.
		removeIndexFiles(path)
		db, count, err = openAndCatchUp(path, sess)
	}
	if err != nil {
		return "", false
	}
	defer func() { _ = db.Close() }()
	if count == 0 {
		return "", false
	}
	if looksRegex(q.Text) {
		hits, ok := regexFromIndex(db, sess, q)
		if !ok {
			return "", false
		}
		return renderSearchResults(hits, q, budget), true
	}
	hits, ok := ftsSearch(db, sess, q)
	if !ok {
		return "", false
	}
	return renderSearchResults(hits, q, budget), true
}

// openAndCatchUp opens the index and brings it up to the session branch. The
// connection is closed by this helper on failure so an error never leaks it.
func openAndCatchUp(path string, sess *session.Session) (*sql.DB, int, error) {
	db, err := openIndex(path)
	if err != nil {
		return nil, 0, err
	}
	count, err := catchUp(db, sess)
	if err != nil {
		_ = db.Close()
		return nil, 0, err
	}
	return db, count, nil
}

func removeIndexFiles(path string) {
	_ = os.Remove(path)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")
}

// catchUp indexes the message records the index has not seen yet. The tip is
// the last indexed record id; a tip that is not on the branch (a Navigate, a
// replaced file) rebuilds the whole index. Returns the number of message
// records on the branch.
func catchUp(db *sql.DB, sess *session.Session) (int, error) {
	tip, err := metaGet(db, metaTipID)
	if err != nil {
		return 0, err
	}
	source, err := metaGet(db, metaSourcePath)
	if err != nil {
		return 0, err
	}
	// The file reused for another session rebuilds from scratch: a reset tip
	// alone would leave the old rows in place and the insert of the new
	// records would fail on the primary key.
	rebuild := source != "" && source != sess.Path()

	var records []*session.Entry
	for _, record := range sess.Branch() {
		if record.Type == session.EntryMessage {
			records = append(records, record)
		}
	}
	start := 0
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
		return 0, fmt.Errorf("starting the catch-up transaction: %w", err)
	}
	if rebuild {
		if _, err := tx.Exec(`DELETE FROM docs`); err != nil {
			_ = tx.Rollback()
			return 0, fmt.Errorf("clearing the index for a rebuild: %w", err)
		}
		start = 0
	}
	stmt, err := tx.Prepare(`INSERT INTO docs(id, entry_id, role, name, ts, doc, doc_file) VALUES (?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("preparing the catch-up insert: %w", err)
	}
	for i := start; i < len(records); i++ {
		entry, err := parseMessageRecord(records[i], i+1)
		if err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, err
		}
		if _, err := stmt.Exec(entry.Index, entry.ID, entry.Role, entry.Name,
			records[i].TS.Format("2006-01-02T15:04:05Z07:00"),
			docText(entry, ModeAll), docText(entry, ModeFile)); err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("indexing entry #%d: %w", entry.Index, err)
		}
	}
	_ = stmt.Close()
	if len(records) > 0 || rebuild {
		tip := ""
		if len(records) > 0 {
			tip = records[len(records)-1].ID
		}
		if err := metaSetTx(tx, metaTipID, tip); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if err := metaSetTx(tx, metaIndexedCount, fmt.Sprint(len(records))); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		if err := metaSetTx(tx, metaSourcePath, sess.Path()); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing the catch-up: %w", err)
	}
	return len(records), nil
}

func metaSetTx(tx *sql.Tx, key, value string) error {
	if _, err := tx.Exec(
		`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value); err != nil {
		return fmt.Errorf("writing index meta %s: %w", key, err)
	}
	return nil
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
	table, docColumn := "docs_fts", "doc"
	if q.Mode == ModeFile {
		table, docColumn = "docs_file_fts", "doc_file"
	}
	expr := make([]string, 0, len(terms))
	for _, term := range terms {
		expr = append(expr, `"`+term+`"`)
	}
	match := strings.Join(expr, " OR ")
	query := fmt.Sprintf(
		`SELECT docs.id, bm25(%s), docs.%s FROM %s JOIN docs ON docs.id = %s.rowid WHERE %s MATCH ? ORDER BY bm25(%s) ASC, docs.id DESC`,
		table, docColumn, table, table, table, table)
	rows, err := db.Query(query, match)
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
	rows, err := db.Query(fmt.Sprintf(`SELECT id, %s FROM docs ORDER BY id`, column))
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
