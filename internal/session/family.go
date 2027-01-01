package session

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/provider"
)

// firstTextRunes caps the title a picker shows for one session.
const firstTextRunes = 70

// FamilyPrefix returns the name prefix every legacy session file of a project
// shared: the directory base name and a short hash of the canonical root.
func FamilyPrefix(root string) string {
	sum := sha256.Sum256([]byte(root))

	return fmt.Sprintf("%s-%s", filepath.Base(root), hex.EncodeToString(sum[:4]))
}

// ProjectDBPath returns the one database every session of a project lives in.
func ProjectDBPath(globalDir, root string) string {
	return filepath.Join(globalDir, "sessions", FamilyPrefix(root)+sessionExt)
}

// Latest returns the newest main session of a project database. Newest means
// last append, with the id as tie-break so equal clocks resolve the same way on
// every run. found is false when the database has no main session.
func Latest(dbPath string) (handle string, found bool, err error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("reading session database: %w", err)
	}
	db, err := openSQL(dbPath)
	if err != nil {
		return "", false, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT id, updated_at FROM sessions WHERE kind = ?`, KindMain)
	if err != nil {
		return "", false, fmt.Errorf("listing sessions: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var bestID string
	var bestAt time.Time
	for rows.Next() {
		var id, updated string
		if err := rows.Scan(&id, &updated); err != nil {
			return "", false, fmt.Errorf("reading session row: %w", err)
		}
		at, err := time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			return "", false, fmt.Errorf("parsing session activity time %q: %w", updated, err)
		}
		if bestID == "" || at.After(bestAt) || (at.Equal(bestAt) && id > bestID) {
			bestID, bestAt = id, at
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, err
	}
	if bestID == "" {
		return "", false, nil
	}

	return Handle(dbPath, bestID), true, nil
}

// List describes every main session of a project database, newest first, which
// is the order a picker wants. Describing a session is best effort: a session
// whose history cannot be parsed is reported with what is known about it,
// because a broken history is still a history the user may want to see and
// delete.
func List(dbPath, activeHandle string) ([]Summary, error) {
	summaries, _, err := ListPage(dbPath, activeHandle, 0, 0)
	return summaries, err
}

// ListPage describes one page of the main sessions of a project database,
// newest first. Offset skips that many of the newest sessions and limit caps
// the page; a limit of zero asks for every session from the offset, which is
// what callers that walk the whole family use. Total counts every main
// session, not just the page, so a picker can tell how much is left to load.
// Only the page's sessions have their histories read, so a long family does
// not pay to describe sessions the reader never opens.
func ListPage(dbPath, activeHandle string, offset, limit int) ([]Summary, int, error) {
	if offset < 0 || limit < 0 {
		return nil, 0, fmt.Errorf("listing sessions: offset and limit must not be negative")
	}
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}
		return nil, 0, fmt.Errorf("reading session database: %w", err)
	}
	db, err := openSQL(dbPath)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = db.Close() }()

	// The rows are sorted in Go by parsed time, not by the stored text: a
	// fraction-less stamp sorts above a fractional one of the same second
	// lexicographically, which is the wrong way round. The slice is cut
	// before histories are read, so only the page pays for loadDB.
	rows, err := db.Query(`SELECT id, updated_at, legacy_name FROM sessions WHERE kind = ?`, KindMain)
	if err != nil {
		return nil, 0, fmt.Errorf("listing sessions: %w", err)
	}
	type row struct {
		id         string
		legacyName string
		updatedAt  time.Time
	}
	var items []row
	for rows.Next() {
		var id, updated, legacyName string
		if err := rows.Scan(&id, &updated, &legacyName); err != nil {
			_ = rows.Close()
			return nil, 0, fmt.Errorf("reading session row: %w", err)
		}
		at, err := time.Parse(time.RFC3339Nano, updated)
		if err != nil {
			_ = rows.Close()
			return nil, 0, fmt.Errorf("parsing session activity time %q: %w", updated, err)
		}
		items = append(items, row{id: id, legacyName: legacyName, updatedAt: at})
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, 0, err
	}
	_ = rows.Close()

	sort.Slice(items, func(i, j int) bool {
		if !items[i].updatedAt.Equal(items[j].updatedAt) {
			return items[i].updatedAt.After(items[j].updatedAt)
		}
		return items[i].id > items[j].id
	})
	total := len(items)
	if offset > total {
		offset = total
	}
	end := total
	if limit > 0 && limit < end-offset {
		end = offset + limit
	}
	items = items[offset:end]

	summaries := make([]Summary, 0, len(items))
	for _, item := range items {
		handle := Handle(dbPath, item.id)
		summary := Summary{
			Path:       handle,
			Name:       item.id,
			ModifiedAt: item.updatedAt,
			Active:     sameHandle(handle, activeHandle),
		}
		if item.legacyName != "" {
			summary.LegacyPath = filepath.Join(filepath.Dir(dbPath), filepath.FromSlash(item.legacyName))
		}
		sess := &Session{dbPath: dbPath, id: item.id, byID: map[string]*Entry{}, db: db}
		if err := sess.loadDB(); err == nil {
			summary.Messages, summary.FirstText, summary.Model = describe(sess)
		}
		summaries = append(summaries, summary)
	}
	return summaries, total, nil
}

// Resolve turns a session reference a client named into the canonical handle of
// this project database. It accepts a new handle, a legacy session file path
// that was migrated into this project, and a plain session id. Anything outside
// the project database is refused: the agent must not be steered into an
// arbitrary session of another project.
func Resolve(dbPath, ref string) (string, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return "", errors.New("session reference is required")
	}
	absDB, err := filepath.Abs(filepath.Clean(dbPath))
	if err != nil {
		return "", fmt.Errorf("resolving session database: %w", err)
	}

	if path, id, ok := ParseHandle(ref); ok {
		absPath, err := filepath.Abs(filepath.Clean(path))
		if err != nil {
			return "", fmt.Errorf("resolving session path: %w", err)
		}
		if absPath != absDB {
			return "", fmt.Errorf("session %s does not belong to this project", filepath.Base(path))
		}
		found, err := sessionExists(absDB, id)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("session %q not found in %s", id, filepath.Base(absDB))
		}

		return Handle(absDB, id), nil
	}

	if !strings.ContainsAny(ref, `/\`) && !strings.HasSuffix(ref, sessionExt) && !strings.HasSuffix(ref, legacyExt) {
		if found, err := sessionExists(absDB, ref); err != nil {
			return "", err
		} else if found {
			return Handle(absDB, ref), nil
		}
	}

	oldPath, err := filepath.Abs(filepath.Clean(ref))
	if err != nil {
		return "", fmt.Errorf("resolving session path: %w", err)
	}
	base := filepath.Base(oldPath)
	stem := strings.TrimSuffix(strings.TrimSuffix(base, sessionExt), legacyExt)
	prefix, ok := legacyFamilyPrefix(stem)
	if !ok {
		return "", fmt.Errorf("session %s does not belong to this project", base)
	}
	oldDB := filepath.Join(filepath.Dir(oldPath), prefix+sessionExt)
	if oldDB != absDB {
		return "", fmt.Errorf("session %s does not belong to this project", base)
	}
	foundID, err := findLegacy(absDB, base, stem)
	if err != nil {
		return "", err
	}
	if foundID == "" {
		if _, statErr := os.Stat(oldPath); statErr == nil {
			return "", fmt.Errorf("legacy session %s has not been migrated: run ksh sessions migrate", base)
		}

		return "", fmt.Errorf("session %s not found in %s", base, filepath.Base(absDB))
	}

	return Handle(absDB, foundID), nil
}

// Delete removes one main session of a project database, named by handle or a
// legacy path. The open session is refused: it is the conversation the user is
// in, not a row to throw away.
func Delete(dbPath, ref, activeHandle string) (string, error) {
	canonical, err := Resolve(dbPath, ref)
	if err != nil {
		return "", err
	}
	if sameHandle(canonical, activeHandle) {
		return "", fmt.Errorf("session %s is the open session: open another one before deleting it",
			sessionDisplay(canonical))
	}
	_, id, _ := ParseHandle(canonical)
	absDB, _ := filepath.Abs(filepath.Clean(dbPath))
	db, err := openExistingSQL(absDB)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()

	tx, err := db.Begin()
	if err != nil {
		return "", fmt.Errorf("starting the session delete: %w", err)
	}
	if err := deleteSessionRows(tx, id); err != nil {
		_ = tx.Rollback()
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("committing the session delete: %w", err)
	}

	return canonical, nil
}

// DeleteAll removes every main session of a project database except the open
// one, and reports how many sessions went.
func DeleteAll(dbPath, activeHandle string) (int, error) {
	absDB, err := filepath.Abs(filepath.Clean(dbPath))
	if err != nil {
		return 0, fmt.Errorf("resolving session database: %w", err)
	}
	if _, err := os.Stat(absDB); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}

		return 0, fmt.Errorf("reading session database: %w", err)
	}
	activeID := ""
	if path, id, ok := ParseHandle(activeHandle); ok {
		if absPath, err := filepath.Abs(filepath.Clean(path)); err == nil && absPath == absDB {
			activeID = id
		}
	}
	db, err := openExistingSQL(absDB)
	if err != nil {
		return 0, err
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT id FROM sessions WHERE kind = ?`, KindMain)
	if err != nil {
		return 0, fmt.Errorf("listing sessions: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return 0, fmt.Errorf("reading session row: %w", err)
		}
		if id != activeID {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return 0, err
	}
	_ = rows.Close()
	if len(ids) == 0 {
		return 0, nil
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting the session delete: %w", err)
	}
	for _, id := range ids {
		if err := deleteSessionRows(tx, id); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing the session delete: %w", err)
	}

	return len(ids), nil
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

// sessionExists reports whether db holds a session row for id.
func sessionExists(dbPath, id string) (bool, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}

		return false, fmt.Errorf("reading session database: %w", err)
	}
	db, err := openExistingSQL(dbPath)
	if err != nil {
		return false, err
	}
	defer func() { _ = db.Close() }()

	var found string
	err = db.QueryRow(`SELECT id FROM sessions WHERE id = ?`, id).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading session row: %w", err)
	}

	return true, nil
}

// findLegacy returns the session id a migrated old file is aliased under, or
// empty when the project database knows neither its name nor its stem.
func findLegacy(dbPath, legacyName, stem string) (string, error) {
	if _, err := os.Stat(dbPath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", nil
		}

		return "", fmt.Errorf("reading session database: %w", err)
	}
	db, err := openExistingSQL(dbPath)
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()

	var id string
	err = db.QueryRow(`SELECT id FROM sessions WHERE legacy_name = ? OR id = ? LIMIT 1`, legacyName, stem).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("reading session row: %w", err)
	}

	return id, nil
}

func openExistingSQL(dbPath string) (*sql.DB, error) {
	db, err := openSQL(dbPath)
	if err != nil {
		return nil, err
	}

	return db, nil
}

// deleteSessionRows removes one session and its derived recall index rows in
// the caller's transaction. The recall tables are created lazily, so a database
// that never searched its history has none.
func deleteSessionRows(tx *sql.Tx, id string) error {
	if _, err := tx.Exec(`DELETE FROM entries WHERE session_id = ?`, id); err != nil {
		return fmt.Errorf("deleting session entries: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM sessions WHERE id = ?`, id); err != nil {
		return fmt.Errorf("deleting session row: %w", err)
	}
	var tables int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'recall_docs'`).Scan(&tables); err != nil {
		return fmt.Errorf("checking the recall index: %w", err)
	}
	if tables == 0 {
		return nil
	}
	if _, err := tx.Exec(`DELETE FROM recall_docs WHERE session_id = ?`, id); err != nil {
		return fmt.Errorf("deleting recall index rows: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM recall_state WHERE session_id = ?`, id); err != nil {
		return fmt.Errorf("deleting recall index state: %w", err)
	}

	return nil
}

// legacyFamilyPrefix returns the family prefix of a stamped legacy session
// stem, reporting false when the stem carries no readable clock.
func legacyFamilyPrefix(stem string) (string, bool) {
	if len(stem) <= len(stampLayout)+1 {
		return "", false
	}
	if _, err := time.Parse(stampLayout, stem[len(stem)-len(stampLayout):]); err != nil {
		return "", false
	}
	prefix := strings.TrimSuffix(stem[:len(stem)-len(stampLayout)], "-")
	if prefix == "" {
		return "", false
	}

	return prefix, true
}

// sameHandle compares two session handles after normalizing their database
// paths. An empty side never matches.
func sameHandle(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	pathA, idA, okA := ParseHandle(a)
	pathB, idB, okB := ParseHandle(b)
	if !okA || !okB || idA != idB {
		return a == b
	}
	absA, errA := filepath.Abs(filepath.Clean(pathA))
	absB, errB := filepath.Abs(filepath.Clean(pathB))

	return errA == nil && errB == nil && absA == absB
}

func sessionDisplay(handle string) string {
	if _, id, ok := ParseHandle(handle); ok {
		return id
	}

	return handle
}
