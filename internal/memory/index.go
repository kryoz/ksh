package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/memory/analyze"

	_ "modernc.org/sqlite"
)

// Index is the derived search half of the memory. Every row of it can be thrown
// away and rebuilt from the record files, which is what makes the files the
// source of truth and the index a cache.
type Index interface {
	Rebuild(ctx context.Context, rs []Record) error
	Upsert(ctx context.Context, r Record) error
	// Remove drops the rows of one record. A record that left the notes tier is
	// not recalled, and a rebuild would not bring it back.
	Remove(ctx context.Context, id string) error
	Search(ctx context.Context, q string, f Filter, limit int) ([]Hit, error)
	// MostSimilar returns the active note closest to the query by cosine and
	// its raw similarity, or nil when the embeddings are off. The fused score
	// of Search mixes ranks and is not a similarity, so a caller that compares
	// against a threshold asks here.
	MostSimilar(ctx context.Context, q string, f Filter) (*Hit, error)
	// SetMarks applies the marks of one check in one write: the batch check of
	// thousands of records does not write one by one.
	SetMarks(ctx context.Context, marks map[string]string) error
	// Stale returns the reason a record is marked stale, "" while it is not.
	Stale(ctx context.Context, id string) (string, error)
	// Marks returns the reason of every marked record in one read: the batch
	// check of thousands of records does not ask one by one.
	Marks(ctx context.Context) (map[string]string, error)
	// StaleCounts returns how many indexed records carry a mark, by reason.
	StaleCounts(ctx context.Context) (map[string]int, error)
	// NeedsRebuild reports the stored rows were written by another version of
	// the analyzer, so their terms are not comparable with a new query.
	NeedsRebuild() bool
	// SetEmbedder attaches the semantic half of the search. Vectors made by
	// another model are dropped: they answer a query of this one with noise.
	SetEmbedder(e Embedder) error
	// SetVectors replaces the whole vector set in one write, which is what a
	// reindex fills it with.
	SetVectors(ctx context.Context, model string, vectors map[string][]float32) error
	Close() error
}

// sqliteDriver is the driver name of the pure Go SQLite.
const sqliteDriver = "sqlite"

// schemaVersion names the layout of the index. A change of it drops the file:
// the rows are derived, so rebuilding is cheaper than migrating.
const schemaVersion = "1"

// layout is the DDL of the index. It runs on a fresh file and runs again after
// a schema drop, so both paths build exactly the same tables.
const layout = `
CREATE TABLE IF NOT EXISTS meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS records (
  id         TEXT PRIMARY KEY,
  tier       TEXT NOT NULL,
  type       TEXT NOT NULL,
  status     TEXT NOT NULL,
  payload    TEXT NOT NULL,
  stale      TEXT NOT NULL,
  updated_ms INTEGER NOT NULL
);
CREATE VIRTUAL TABLE IF NOT EXISTS search USING fts5(
  id     UNINDEXED,
  status UNINDEXED,
  stem
);
CREATE TABLE IF NOT EXISTS vectors (
  id   TEXT PRIMARY KEY,
  blob BLOB NOT NULL
);
`

// FTSIndex is the SQLite FTS5 implementation of Index.
type FTSIndex struct {
	// mu guards the writer: SQLite takes one writer at a time, and a reader
	// running while the agent writes is what WAL is for.
	mu sync.Mutex
	db *sql.DB
	// rebuild is set when the stored rows came from another analyzer.
	rebuild bool
	// embedder is the semantic half of the search, nil until a project turns
	// the embeddings on.
	embedder Embedder
}

// NewIndex opens the index of one memory root, creating the file and its
// directory when they are missing.
func NewIndex(root string) (*FTSIndex, error) {
	dir := filepath.Join(root, indexDir)
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return nil, fmt.Errorf("memory: creating %s: %w", dir, err)
	}

	path := filepath.Join(dir, "memory.db")
	db, err := sql.Open(sqliteDriver, path)
	if err != nil {
		return nil, fmt.Errorf("memory: opening %s: %w", path, err)
	}
	// One connection is the writer and the reader at once: a pool would open a
	// second writer, and SQLite refuses it even in WAL mode.
	db.SetMaxOpenConns(1)

	index := &FTSIndex{db: db}
	if err := index.migrate(); err != nil {
		_ = db.Close()

		return nil, err
	}

	return index, nil
}

// migrate creates the layout and checks that the rows it holds were written by
// this version of the analyzer.
func (ix *FTSIndex) migrate() error {
	// WAL is a pragma that answers, so it runs on its own: a statement that
	// returns a row ends a multi-statement batch and the tables never appear.
	if _, err := ix.db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		return fmt.Errorf("memory: enabling WAL: %w", err)
	}

	if _, err := ix.db.Exec(layout); err != nil {
		return fmt.Errorf("memory: creating the index layout: %w", err)
	}

	stored, err := ix.readMeta("schema")
	if err != nil {
		return err
	}
	// An empty version is a fresh index, not an old one: the tables were just
	// created above and hold nothing.
	if stored != "" && stored != schemaVersion {
		// The layout changed: the rows are derived, so they are dropped instead
		// of migrated.
		for _, statement := range []string{
			`DROP TABLE IF EXISTS search`,
			`DROP TABLE IF EXISTS records`,
			`DROP TABLE IF EXISTS vectors`,
			`DROP TABLE IF EXISTS meta`,
		} {
			if _, err := ix.db.Exec(statement); err != nil {
				return fmt.Errorf("memory: dropping an old index: %w", err)
			}
		}
		// The same statements that built the file build it again: dropping only
		// part of the layout would leave an index no write could ever fill.
		if _, err := ix.db.Exec(layout); err != nil {
			return fmt.Errorf("memory: recreating the index layout: %w", err)
		}
	}
	if err := ix.writeMeta("schema", schemaVersion); err != nil {
		return err
	}

	analyzer, err := ix.readMeta("analyzer")
	if err != nil {
		return err
	}
	if analyzer != analyze.Version {
		ix.rebuild = true
	}

	return ix.writeMeta("analyzer", analyze.Version)
}

// NeedsRebuild implements Index.
func (ix *FTSIndex) NeedsRebuild() bool {
	return ix.rebuild
}

// metaEmbedding is the meta key naming the model the stored vectors were made
// with. Vectors of one model answer a query of another with noise.
const metaEmbedding = "embedding_model"

// SetEmbedder implements Index.
func (ix *FTSIndex) SetEmbedder(e Embedder) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	stored, err := ix.readMeta(metaEmbedding)
	if err != nil {
		return err
	}
	if stored == e.Model() {
		ix.embedder = e

		return nil
	}

	// The set was made by another model: it is derived data, so it is dropped
	// and the next reindex fills it again in the model that serves now.
	if _, err := ix.db.Exec(`DELETE FROM vectors`); err != nil {
		return fmt.Errorf("memory: dropping the vectors of another model: %w", err)
	}
	if err := ix.writeMeta(metaEmbedding, e.Model()); err != nil {
		return err
	}
	ix.embedder = e

	return nil
}

// SetVectors implements Index. One transaction for the whole set: a reindex
// replaces the vectors of every record or of none.
func (ix *FTSIndex) SetVectors(ctx context.Context, model string, vectors map[string][]float32) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	stored, err := ix.readMeta(metaEmbedding)
	if err != nil {
		return err
	}
	if stored != model {
		return fmt.Errorf("memory: vectors of model %q do not match the index model %q", model, stored)
	}

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: starting the vector write: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM vectors`); err != nil {
		return fmt.Errorf("memory: clearing the vectors: %w", err)
	}
	statement, err := tx.PrepareContext(ctx, `INSERT INTO vectors(id, blob) VALUES (?, ?)`)
	if err != nil {
		return fmt.Errorf("memory: preparing the vector write: %w", err)
	}
	defer func() { _ = statement.Close() }()

	for id, vector := range vectors {
		if _, err := statement.ExecContext(ctx, id, encodeVector(vector)); err != nil {
			return fmt.Errorf("memory: storing the vector of %s: %w", id, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: committing the vectors: %w", err)
	}

	return nil
}

// Rebuild implements Index. Every row is replaced by the given records in one
// transaction, so a reader never sees a half-built index.
func (ix *FTSIndex) Rebuild(ctx context.Context, rs []Record) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: starting the rebuild: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if _, err := tx.ExecContext(ctx, `DELETE FROM search`); err != nil {
		return fmt.Errorf("memory: clearing the search index: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM records`); err != nil {
		return fmt.Errorf("memory: clearing the record index: %w", err)
	}
	// The vectors name records by identifier: a rebuilt index starts without
	// them, and the reindex that called the rebuild fills them again.
	if _, err := tx.ExecContext(ctx, `DELETE FROM vectors`); err != nil {
		return fmt.Errorf("memory: clearing the vectors: %w", err)
	}
	for _, record := range rs {
		if err := insertRecord(ctx, tx, record); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: committing the rebuild: %w", err)
	}
	ix.rebuild = false

	return nil
}

// Upsert implements Index. When the embeddings are on, the vector of the
// record is made before the write and lands in the same transaction. An
// endpoint that fails costs the record its vector, not its place in the
// index: the next reindex fills the gap.
func (ix *FTSIndex) Upsert(ctx context.Context, r Record) error {
	ix.mu.Lock()
	embedder := ix.embedder
	ix.mu.Unlock()

	var blob []byte
	if embedder != nil {
		if vectors, err := embedder.Embed(ctx, []string{r.Text()}); err == nil && len(vectors) == 1 {
			blob = encodeVector(vectors[0])
		}
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: starting the upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteRecord(ctx, tx, r.ID); err != nil {
		return err
	}
	if err := insertRecord(ctx, tx, r); err != nil {
		return err
	}
	if blob != nil {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO vectors(id, blob) VALUES (?, ?)
ON CONFLICT(id) DO UPDATE SET blob = excluded.blob`, r.ID, blob); err != nil {
			return fmt.Errorf("memory: storing the vector of %s: %w", r.ID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: committing the upsert: %w", err)
	}

	return nil
}

// Remove implements Index. An absent record is not an error: a record that left
// the notes tier is gone from the recall either way.
func (ix *FTSIndex) Remove(ctx context.Context, id string) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: starting the removal: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := deleteRecord(ctx, tx, id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: committing the removal: %w", err)
	}

	return nil
}

// Search implements Index. The query goes through the same analyzer as the
// stored terms, and the bm25 channel ranks over the stemmed column. With the
// embeddings on, bm25 fuses with the vector channel by reciprocal rank, so a
// query that shares no word with a record still finds it. A vector channel
// that fails costs the query its semantic hits, not its answer.
func (ix *FTSIndex) Search(ctx context.Context, q string, f Filter, limit int) ([]Hit, error) {
	if limit <= 0 {
		return nil, nil
	}

	// The tier is a column of the record table, not of the search table: the
	// filter names the tier the caller means, and a tier the index holds
	// nothing of returns nothing instead of the wrong tier.
	tier := string(f.Tier)
	if tier == "" {
		tier = string(TierNotes)
	}
	status := string(f.Status)
	if status == "" {
		status = string(StatusActive)
	}

	// The endpoint call runs outside the lock: a slow embeddings server must
	// not park every write and every other read of the index behind it.
	ix.mu.Lock()
	match := analyze.Query(q)
	bm25, err := ix.searchBM25(ctx, match, tier, status, f.Type, candidatePool(limit))
	if err != nil {
		ix.mu.Unlock()

		return nil, err
	}

	embedder := ix.embedder
	var vectors map[string][]float32
	if embedder != nil {
		if vectors, err = ix.vectorsFor(ctx, tier, status, f.Type); err != nil {
			ix.mu.Unlock()

			return nil, err
		}
	}
	ix.mu.Unlock()

	if embedder == nil || len(vectors) == 0 {
		return ix.readHits(ctx, head(bm25, limit))
	}

	queryVectors, err := embedder.Embed(ctx, []string{q})
	if err != nil || len(queryVectors) != 1 {
		return ix.readHits(ctx, head(bm25, limit))
	}

	semantic := make([]rankedID, 0, len(vectors))
	for id, vector := range vectors {
		if score := cosine(queryVectors[0], vector); score > 0 {
			semantic = append(semantic, rankedID{id: id, score: score})
		}
	}
	sort.Slice(semantic, func(i, j int) bool {
		if semantic[i].score == semantic[j].score {
			return semantic[i].id < semantic[j].id
		}

		return semantic[i].score > semantic[j].score
	})

	if match == "" {
		// A query the analyzer reduced to nothing still carries meaning the
		// vectors can read.
		return ix.readHits(ctx, head(semantic, limit))
	}

	return ix.readHits(ctx, fuseRRF(bm25, semantic, limit))
}

// searchBM25 is the bm25 channel: the query terms against the stemmed column,
// best first, cut at the pool size.
func (ix *FTSIndex) searchBM25(ctx context.Context, match, tier, status string, recordType Type, pool int) ([]rankedID, error) {
	if match == "" {
		return nil, nil
	}

	rows, err := ix.db.QueryContext(ctx, `
SELECT s.id, -bm25(search) AS score
FROM search s
JOIN records r ON r.id = s.id
WHERE search MATCH ? AND s.status = ? AND r.tier = ? AND (? = '' OR r.type = ?)
ORDER BY score DESC
LIMIT ?`, match, status, tier, string(recordType), string(recordType), pool)
	if err != nil {
		return nil, fmt.Errorf("memory: searching the index: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var hits []rankedID
	for rows.Next() {
		var hit rankedID
		if err := rows.Scan(&hit.id, &hit.score); err != nil {
			return nil, fmt.Errorf("memory: reading a search hit: %w", err)
		}
		hits = append(hits, hit)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: reading a search hit: %w", err)
	}

	return hits, nil
}

// readHits loads the records behind a ranked list, in the order of the list.
// It takes the lock itself: a hybrid query releases it around the call to
// the embeddings endpoint.
// MostSimilar ranks the vectors of one tier by cosine against the query and
// returns the best record, or nil when the embeddings are off, no vector
// answers or nothing shares a direction with the query.
func (ix *FTSIndex) MostSimilar(ctx context.Context, q string, f Filter) (*Hit, error) {
	ix.mu.Lock()
	embedder := ix.embedder
	ix.mu.Unlock()
	if embedder == nil {
		return nil, nil
	}

	tier := string(f.Tier)
	if tier == "" {
		tier = string(TierNotes)
	}
	status := string(f.Status)
	if status == "" {
		status = string(StatusActive)
	}

	vectors, err := ix.vectorsFor(ctx, tier, status, f.Type)
	if err != nil {
		return nil, err
	}
	queryVectors, err := embedder.Embed(ctx, []string{q})
	if err != nil || len(queryVectors) != 1 {
		return nil, nil
	}

	best := ""
	bestScore := float64(0)
	for id, vector := range vectors {
		if score := cosine(queryVectors[0], vector); score > bestScore {
			best, bestScore = id, score
		}
	}
	if best == "" {
		return nil, nil
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()

	record, stale, err := ix.read(ctx, best)
	if err != nil {
		return nil, err
	}

	return &Hit{Record: record, Score: bestScore, Stale: stale}, nil
}

func (ix *FTSIndex) readHits(ctx context.Context, ids []rankedID) ([]Hit, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	out := make([]Hit, 0, len(ids))
	for _, hit := range ids {
		record, stale, err := ix.read(ctx, hit.id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				continue
			}

			return nil, err
		}
		out = append(out, Hit{Record: record, Score: hit.score, Stale: stale})
	}

	return out, nil
}

// vectorsFor reads every vector the filter keeps, for the scan a hybrid query
// ranks. ponytail: the whole set is read per query, which at 5000 records of
// 1024 dimensions is about 20 MB; move to a cached snapshot or a sqlite
// scan of the top-K when the corpus or the recall budget complains.
func (ix *FTSIndex) vectorsFor(ctx context.Context, tier, status string, recordType Type) (map[string][]float32, error) {
	rows, err := ix.db.QueryContext(ctx, `
SELECT v.id, v.blob
FROM vectors v
JOIN records r ON r.id = v.id
WHERE r.tier = ? AND r.status = ? AND (? = '' OR r.type = ?)`,
		tier, status, string(recordType), string(recordType))
	if err != nil {
		return nil, fmt.Errorf("memory: reading the vectors: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := make(map[string][]float32, 64)
	for rows.Next() {
		var id string
		var blob []byte
		if err := rows.Scan(&id, &blob); err != nil {
			return nil, fmt.Errorf("memory: reading a vector: %w", err)
		}
		out[id] = decodeVector(blob)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: reading a vector: %w", err)
	}

	return out, nil
}

// candidatePool is how deep the bm25 channel is read for a fusion: the head
// the caller sees is drawn from a deeper pool, so a record the vector channel
// loves outranks a bm25 hit the pool would never have surfaced.
// ponytail: four times the limit, capped at 200; raise when the notes
// outgrow it and the fusion starts repeating the same head.
func candidatePool(limit int) int {
	pool := limit * 4
	if pool < 32 {
		pool = 32
	}
	if pool > 200 {
		pool = 200
	}

	return pool
}

// head cuts a ranked list at the limit.
func head(ids []rankedID, limit int) []rankedID {
	if len(ids) > limit {
		return ids[:limit]
	}

	return ids
}

// SetMarks implements Index. One transaction for the whole check: a check that
// runs on every turn and every screen writes its diff atomically or not at all.
func (ix *FTSIndex) SetMarks(ctx context.Context, marks map[string]string) error {
	if len(marks) == 0 {
		return nil
	}

	ix.mu.Lock()
	defer ix.mu.Unlock()

	tx, err := ix.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("memory: starting the write of the stale marks: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	statement, err := tx.PrepareContext(ctx, `UPDATE records SET stale = ? WHERE id = ?`)
	if err != nil {
		return fmt.Errorf("memory: preparing the write of the stale marks: %w", err)
	}
	defer func() { _ = statement.Close() }()

	for id, reason := range marks {
		if _, err := statement.ExecContext(ctx, reason, id); err != nil {
			return fmt.Errorf("memory: marking %s stale: %w", id, err)
		}
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("memory: writing the stale marks: %w", err)
	}

	return nil
}

// Stale implements Index.
func (ix *FTSIndex) Stale(ctx context.Context, id string) (string, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	var reason string
	err := ix.db.QueryRowContext(ctx, `SELECT stale FROM records WHERE id = ?`, id).Scan(&reason)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: reading the stale reason of %s: %w", id, err)
	}

	return reason, nil
}

// Marks implements Index. One read for the whole index: the batch check runs on
// every recall and every screen, and five thousand queries are not a check but
// a scan of the disk through SQLite.
func (ix *FTSIndex) Marks(ctx context.Context) (map[string]string, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	rows, err := ix.db.QueryContext(ctx, `SELECT id, stale FROM records WHERE stale <> ''`)
	if err != nil {
		return nil, fmt.Errorf("memory: reading the stale marks: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string]string{}
	for rows.Next() {
		var id, reason string
		if err := rows.Scan(&id, &reason); err != nil {
			return nil, fmt.Errorf("memory: reading a stale mark: %w", err)
		}
		out[id] = reason
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: reading a stale mark: %w", err)
	}

	return out, nil
}

// StaleCounts implements Index.
func (ix *FTSIndex) StaleCounts(ctx context.Context) (map[string]int, error) {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	rows, err := ix.db.QueryContext(ctx,
		`SELECT stale, COUNT(*) FROM records WHERE stale <> '' GROUP BY stale`)
	if err != nil {
		return nil, fmt.Errorf("memory: counting the stale records: %w", err)
	}
	defer func() { _ = rows.Close() }()

	out := map[string]int{}
	for rows.Next() {
		var reason string

		var count int
		if err := rows.Scan(&reason, &count); err != nil {
			return nil, fmt.Errorf("memory: reading the stale counts: %w", err)
		}
		out[reason] = count
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("memory: reading the stale counts: %w", err)
	}

	return out, nil
}

// Close implements Index.
func (ix *FTSIndex) Close() error {
	ix.mu.Lock()
	defer ix.mu.Unlock()

	if err := ix.db.Close(); err != nil {
		return fmt.Errorf("memory: closing the index: %w", err)
	}

	return nil
}

// read returns one indexed record and the reason it is stale.
func (ix *FTSIndex) read(ctx context.Context, id string) (Record, string, error) {
	var (
		payload string
		stale   string
		stored  int64
	)
	err := ix.db.QueryRowContext(ctx,
		`SELECT payload, stale, updated_ms FROM records WHERE id = ?`, id).
		Scan(&payload, &stale, &stored)
	if errors.Is(err, sql.ErrNoRows) {
		return Record{}, "", fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Record{}, "", fmt.Errorf("memory: reading %s from the index: %w", id, err)
	}

	var record Record
	if err := json.Unmarshal([]byte(payload), &record); err != nil {
		return Record{}, "", fmt.Errorf("memory: reading %s from the index: %w", id, err)
	}
	// The clock of a record file is a day; the index keeps the moment it read
	// it, which is what a listing sorts by.
	record.Updated = time.UnixMilli(stored)

	return record, stale, nil
}

// readMeta returns one value of the meta table.
func (ix *FTSIndex) readMeta(key string) (string, error) {
	var value string
	err := ix.db.QueryRow(`SELECT value FROM meta WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: reading the index meta: %w", err)
	}

	return value, nil
}

// writeMeta stores one value of the meta table.
func (ix *FTSIndex) writeMeta(key, value string) error {
	_, err := ix.db.Exec(
		`INSERT INTO meta(key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
		key, value)
	if err != nil {
		return fmt.Errorf("memory: writing the index meta: %w", err)
	}

	return nil
}

// insertRecord writes one record into both tables of one transaction. The
// payload is the whole record: a search returns complete records without
// touching the disk, which is what keeps a recall inside its budget.
func insertRecord(ctx context.Context, tx *sql.Tx, r Record) error {
	payload, err := json.Marshal(r)
	if err != nil {
		return fmt.Errorf("memory: encoding %s for the index: %w", r.ID, err)
	}

	if _, err := tx.ExecContext(ctx, `
INSERT INTO records(id, tier, type, status, payload, stale, updated_ms)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		r.ID, string(TierNotes), string(r.Type), string(r.Status),
		string(payload), "", r.Updated.UnixMilli()); err != nil {
		return fmt.Errorf("memory: indexing %s: %w", r.ID, err)
	}

	stem := strings.Join(analyze.Tokens(r.Text()), " ")
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO search(id, status, stem) VALUES (?, ?, ?)`,
		r.ID, string(r.Status), stem); err != nil {
		return fmt.Errorf("memory: indexing the terms of %s: %w", r.ID, err)
	}

	return nil
}

// deleteRecord drops the rows of one record from both tables.
func deleteRecord(ctx context.Context, tx *sql.Tx, id string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM search WHERE id = ?`, id); err != nil {
		return fmt.Errorf("memory: dropping the terms of %s: %w", id, err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM records WHERE id = ?`, id); err != nil {
		return fmt.Errorf("memory: dropping %s from the index: %w", id, err)
	}
	// The vector names the text it was made of: a changed or removed record
	// must not be recalled by the vector of its old text.
	if _, err := tx.ExecContext(ctx, `DELETE FROM vectors WHERE id = ?`, id); err != nil {
		return fmt.Errorf("memory: dropping the vector of %s: %w", id, err)
	}
	return nil
}
