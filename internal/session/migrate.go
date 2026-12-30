package session

import (
	"bufio"
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// maxLineBytes bounds one line of a legacy JSONL session file. A message
// carries its images base64-encoded, so the bound sits above the protocol
// record limit that caps what a client can put into one message.
const maxLineBytes = 64 << 20

// MigrationReport is what a migration run changed on disk. A dry run fills the
// same counts with what it would change; Skipped counts orphan or ambiguous
// old files left in place, and Failed counts groups whose old files could not
// be read or imported, named in Problems and left untouched.
type MigrationReport struct {
	DryRun   bool
	Projects int
	Sessions int
	Entries  int
	Files    int
	Skipped  int
	Failed   int
	Problems []string
}

// Migrate folds every legacy per-session file under the user's sessions
// directory into the project database each family belongs to and removes the
// old files, index sidecars included. It is idempotent: a run interrupted
// between the commit and the cleanup imports nothing twice on a retry. A dry
// run reads and counts without writing or deleting anything. A group that
// cannot be read or imported is reported in Failed and left on disk so the
// other projects still migrate.
func Migrate(globalDir string, dryRun bool) (MigrationReport, error) {
	report := MigrationReport{DryRun: dryRun}
	sessionsDir := filepath.Join(globalDir, "sessions")
	groups, skipped, err := collectLegacyGroups(sessionsDir)
	if err != nil {
		return report, err
	}
	report.Skipped = skipped
	if len(groups) == 0 {
		return report, nil
	}

	if dryRun {
		migrated := map[string]bool{}
		for _, group := range groups {
			entries, err := readGroupEntries(group)
			if err != nil {
				report.Failed++
				report.Problems = append(report.Problems, fmt.Sprintf("%s: %v", group.id, err))
				continue
			}
			migrated[group.targetPrefix] = true
			report.Sessions++
			report.Entries += len(entries)
			report.Files += countExisting(cleanupPaths(group.files))
		}
		report.Projects = len(migrated)

		return report, nil
	}

	var db *sql.DB
	currentPrefix := ""
	migrated := map[string]bool{}
	defer func() {
		if db != nil {
			_ = db.Close()
		}
	}()
	for _, group := range groups {
		entries, err := readGroupEntries(group)
		if err != nil {
			report.Failed++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: %v", group.id, err))
			continue
		}
		if group.targetPrefix != currentPrefix {
			if db != nil {
				_ = db.Close()
				db = nil
			}
			opened, err := openStore(filepath.Join(sessionsDir, group.targetPrefix+sessionExt))
			if err != nil {
				report.Failed++
				report.Problems = append(report.Problems, fmt.Sprintf("%s: %v", group.targetPrefix, err))
				currentPrefix = ""
				continue
			}
			db = opened
			currentPrefix = group.targetPrefix
		}
		inserted, err := importGroup(db, group, entries)
		if err != nil {
			report.Failed++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: %v", group.id, err))
			continue
		}
		migrated[group.targetPrefix] = true
		report.Sessions++
		report.Entries += inserted
		removed, err := removeLegacyFiles(group.files)
		if err != nil {
			report.Failed++
			report.Problems = append(report.Problems, fmt.Sprintf("%s: %v", group.id, err))
			continue
		}
		report.Files += removed
		for _, path := range group.files {
			if dir := filepath.Dir(path); dir != sessionsDir {
				_ = os.Remove(dir)
			}
		}
	}
	if db != nil {
		_ = db.Close()
		db = nil
	}
	report.Projects = len(migrated)

	return report, nil
}

// legacyGroup is one old session assembled from its files: a session that
// crashed between the old JSONL and SQLite versions can have both extensions.
// targetPrefix names the project database the group is folded into.
type legacyGroup struct {
	targetPrefix string
	id           string
	kind         string
	legacyName   string
	createdAt    time.Time
	files        []string
}

// legacyChild is a child-role file waiting for its project prefix: the file
// name carries only the project hash, so the target is known once all project
// families have been collected.
type legacyChild struct {
	role       string
	hash       string
	stem       string
	legacyName string
	path       string
	createdAt  time.Time
}

func collectLegacyGroups(sessionsDir string) ([]legacyGroup, int, error) {
	items, err := os.ReadDir(sessionsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, 0, nil
		}

		return nil, 0, fmt.Errorf("listing sessions in %s: %w", sessionsDir, err)
	}
	groups := map[string]*legacyGroup{}
	prefixesByHash := map[string]map[string]bool{}
	addPrefix := func(prefix string) {
		hash := hashOfPrefix(prefix)
		if prefixesByHash[hash] == nil {
			prefixesByHash[hash] = map[string]bool{}
		}
		prefixesByHash[hash][prefix] = true
	}
	add := func(targetPrefix, kind, id, legacyName, path string, at time.Time) {
		key := targetPrefix + "\x00" + kind + "\x00" + id
		group, ok := groups[key]
		if !ok {
			group = &legacyGroup{targetPrefix: targetPrefix, id: id, kind: kind, legacyName: legacyName, createdAt: at}
			groups[key] = group
		}
		if legacyName < group.legacyName {
			group.legacyName = legacyName
		}
		group.files = append(group.files, path)
	}

	var children []legacyChild
	for _, item := range items {
		path := filepath.Join(sessionsDir, item.Name())
		if !item.IsDir() {
			name := item.Name()
			if strings.HasSuffix(name, legacyIndexExt) {
				continue
			}
			if isLegacyFile(name) {
				if family, ok := legacyFamilyPrefix(legacyStem(name)); ok {
					stem := legacyStem(name)
					at, _ := legacyStamp(stem)
					add(family, KindMain, stem, name, path, at)
					addPrefix(family)
					continue
				}
			}
			if prefix, ok := projectDBPrefix(name); ok {
				addPrefix(prefix)
			}
			continue
		}
		role := item.Name()
		dir := path
		sub, err := os.ReadDir(dir)
		if err != nil {
			return nil, 0, fmt.Errorf("listing sessions in %s: %w", dir, err)
		}
		for _, entry := range sub {
			if entry.IsDir() || !isLegacyFile(entry.Name()) {
				continue
			}
			filePath := filepath.Join(dir, entry.Name())
			stem := legacyStem(entry.Name())
			if role == KindAdvisor {
				if !strings.HasSuffix(stem, "-advisor") {
					continue
				}
				parentStem := strings.TrimSuffix(stem, "-advisor")
				family, ok := legacyFamilyPrefix(parentStem)
				if !ok {
					continue
				}
				at, _ := legacyStamp(parentStem)
				add(family, KindAdvisor, stem, role+"/"+entry.Name(), filePath, at)
				addPrefix(family)
				continue
			}
			family, ok := legacyFamilyPrefix(stem)
			if !ok || !strings.HasPrefix(family, role+"-") {
				continue
			}
			hash := hashOfPrefix(family)
			if family != role+"-"+hash {
				continue
			}
			at, _ := legacyStamp(stem)
			children = append(children, legacyChild{
				role:       role,
				hash:       hash,
				stem:       stem,
				legacyName: role + "/" + entry.Name(),
				path:       filePath,
				createdAt:  at,
			})
		}
	}

	skipped := 0
	for _, child := range children {
		targets := prefixesByHash[child.hash]
		if len(targets) != 1 {
			skipped++
			continue
		}
		for prefix := range targets {
			add(prefix, child.role, child.stem, child.legacyName, child.path, child.createdAt)
		}
	}

	out := make([]legacyGroup, 0, len(groups))
	for _, group := range groups {
		sort.Slice(group.files, func(i, j int) bool {
			if fileExtRank(group.files[i]) != fileExtRank(group.files[j]) {
				return fileExtRank(group.files[i]) < fileExtRank(group.files[j])
			}
			return group.files[i] < group.files[j]
		})
		out = append(out, *group)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].targetPrefix != out[j].targetPrefix {
			return out[i].targetPrefix < out[j].targetPrefix
		}
		if out[i].kind != out[j].kind {
			return out[i].kind < out[j].kind
		}
		return out[i].id < out[j].id
	})

	return out, skipped, nil
}

// projectDBPrefix reports the project database prefix of an existing project
// database file: <project>-<8 hex hash>.db.
func projectDBPrefix(name string) (string, bool) {
	if !strings.HasSuffix(name, sessionExt) {
		return "", false
	}
	stem := strings.TrimSuffix(name, sessionExt)
	hash := hashOfPrefix(stem)
	if len(hash) != 8 || strings.Trim(hash, "0123456789abcdef") != "" {
		return "", false
	}

	return stem, true
}

// hashOfPrefix returns the project hash suffix of a family prefix.
func hashOfPrefix(prefix string) string {
	if idx := strings.LastIndex(prefix, "-"); idx >= 0 && idx < len(prefix)-1 {
		return prefix[idx+1:]
	}

	return prefix
}

func isLegacyFile(name string) bool {
	if strings.HasSuffix(name, legacyIndexExt) {
		return false
	}

	return strings.HasSuffix(name, sessionExt) || strings.HasSuffix(name, legacyExt)
}

func legacyStem(name string) string {
	return strings.TrimSuffix(strings.TrimSuffix(name, sessionExt), legacyExt)
}

func fileExtRank(path string) int {
	if strings.HasSuffix(path, legacyExt) {
		return 1
	}

	return 0
}

func legacyStamp(stem string) (time.Time, bool) {
	if len(stem) < len(stampLayout) {
		return time.Time{}, false
	}
	at, err := time.Parse(stampLayout, stem[len(stem)-len(stampLayout):])
	if err != nil {
		return time.Time{}, false
	}

	return at.UTC(), true
}

func readGroupEntries(group legacyGroup) ([]Entry, error) {
	seen := map[string]bool{}
	var entries []Entry
	for _, path := range group.files {
		read, err := readLegacyEntries(path)
		if err != nil {
			return nil, err
		}
		for _, entry := range read {
			if seen[entry.ID] {
				continue
			}
			seen[entry.ID] = true
			entries = append(entries, entry)
		}
	}

	return entries, nil
}

func readLegacyEntries(path string) ([]Entry, error) {
	if strings.HasSuffix(path, legacyExt) {
		return readLegacyJSONL(path)
	}

	return readLegacyDB(path)
}

func readLegacyJSONL(path string) ([]Entry, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading session file: %w", err)
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	scanner.Split(splitLines)
	var entries []Entry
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
				return nil, fmt.Errorf("parsing session file %s line %d: %w", filepath.Base(path), line, err)
			}

			return nil, fmt.Errorf("parsing session file %s line %d: entry has no id", filepath.Base(path), line)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}

	return entries, nil
}

func readLegacyDB(path string) ([]Entry, error) {
	db, err := sql.Open("sqlite", path)
	if err != nil {
		return nil, fmt.Errorf("opening legacy session database: %w", err)
	}
	defer func() { _ = db.Close() }()

	rows, err := db.Query(`SELECT id, parent, ts, type, payload FROM entries ORDER BY seq`)
	if err != nil {
		return nil, fmt.Errorf("reading legacy session %s: %w", filepath.Base(path), err)
	}
	defer func() { _ = rows.Close() }()

	var entries []Entry
	for rows.Next() {
		var entry Entry
		var ts string
		if err := rows.Scan(&entry.ID, &entry.Parent, &ts, &entry.Type, &entry.Payload); err != nil {
			return nil, fmt.Errorf("reading legacy session entry: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return nil, fmt.Errorf("parsing legacy session entry time %q: %w", ts, err)
		}
		entry.TS = parsed
		entries = append(entries, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	return entries, nil
}

func importGroup(db *sql.DB, group legacyGroup, entries []Entry) (int, error) {
	created := group.createdAt
	if created.IsZero() && len(entries) > 0 {
		created = entries[0].TS
	}
	updated := created
	for _, entry := range entries {
		if entry.TS.After(updated) {
			updated = entry.TS
		}
	}
	if updated.IsZero() {
		updated = legacyFileTime(group.files)
	}

	tx, err := db.Begin()
	if err != nil {
		return 0, fmt.Errorf("starting the migration of %s: %w", group.id, err)
	}
	if _, err := tx.Exec(`INSERT INTO sessions(id, created_at, updated_at, kind, legacy_name) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			updated_at = excluded.updated_at,
			legacy_name = CASE WHEN sessions.legacy_name = '' THEN excluded.legacy_name ELSE sessions.legacy_name END`,
		group.id, created.Format(time.RFC3339Nano), updated.Format(time.RFC3339Nano), group.kind, group.legacyName); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("writing migrated session %s: %w", group.id, err)
	}
	stmt, err := tx.Prepare(`INSERT OR IGNORE INTO entries(session_id, id, parent, ts, type, payload) VALUES (?, ?, ?, ?, ?, ?)`)
	if err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("preparing migrated entries of %s: %w", group.id, err)
	}
	inserted := 0
	for _, entry := range entries {
		result, err := stmt.Exec(group.id, entry.ID, entry.Parent,
			entry.TS.Format(time.RFC3339Nano), entry.Type, entry.Payload)
		if err != nil {
			_ = stmt.Close()
			_ = tx.Rollback()
			return 0, fmt.Errorf("migrating entry %s: %w", entry.ID, err)
		}
		if n, err := result.RowsAffected(); err == nil {
			inserted += int(n)
		}
	}
	if err := stmt.Close(); err != nil {
		_ = tx.Rollback()
		return 0, fmt.Errorf("closing migrated entries of %s: %w", group.id, err)
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("committing migration of %s: %w", group.id, err)
	}

	return inserted, nil
}

func legacyFileTime(files []string) time.Time {
	var newest time.Time
	for _, path := range files {
		if info, err := os.Stat(path); err == nil && info.ModTime().After(newest) {
			newest = info.ModTime().UTC()
		}
	}

	return newest
}

// cleanupPaths lists every file the migration removes for one old session:
// the session file itself and its recall index and WAL sidecars.
func cleanupPaths(files []string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(path string) {
		if !seen[path] {
			seen[path] = true
			out = append(out, path)
		}
	}
	for _, path := range files {
		add(path)
		add(path + "-wal")
		add(path + "-shm")
		stem := strings.TrimSuffix(strings.TrimSuffix(path, sessionExt), legacyExt)
		index := stem + legacyIndexExt
		add(index)
		add(index + "-wal")
		add(index + "-shm")
	}

	return out
}

func countExisting(paths []string) int {
	count := 0
	for _, path := range paths {
		if _, err := os.Stat(path); err == nil {
			count++
		}
	}

	return count
}

func removeLegacyFiles(files []string) (int, error) {
	removed := 0
	for _, path := range cleanupPaths(files) {
		err := os.Remove(path)
		if err == nil {
			removed++
			continue
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		return removed, fmt.Errorf("removing legacy session file %s: %w", filepath.Base(path), err)
	}

	return removed, nil
}

// splitLines yields lines with their terminator, so the byte offset of every
// line is exact and a final line without one is recognizable.
func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}

	return 0, nil, nil
}
