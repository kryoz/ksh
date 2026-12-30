package memory

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// dirMode and fileMode are the permissions of the memory tree. The tree holds
// what the agent learned about a private project, so it is readable by its
// owner alone.
const (
	dirMode  os.FileMode = 0o700
	fileMode os.FileMode = 0o600
)

// coreFile is the file the human writes and the agent only reads.
const coreFile = "core.md"

// indexDir is the derived search index. It is disposable: deleting it and
// rebuilding is a supported operation, not a loss.
const indexDir = ".index"

// ErrNotFound reports a record the store holds no file for.
var ErrNotFound = errors.New("memory: record not found")

// ErrConflict reports a write whose base no longer matches the file: the record
// changed under the client that read it.
var ErrConflict = errors.New("memory: the record changed")

// Store is the file half of the memory: the records as they live on the disk.
type Store interface {
	// Root is the memory root the store writes to.
	Root() string
	Get(id string) (Record, error)
	// GetFrom reads one record of one tier: what a review of an update
	// proposal needs, since it shares the identifier with the notes record.
	GetFrom(tier Tier, id string) (Record, error)
	// Put writes a record into a tier, upsert by identifier, atomically.
	Put(tier Tier, r Record) error
	List(f Filter) ([]Record, error)
	Move(id string, to Tier) error
	// Remove deletes the file of a record from one tier. It is what a reject is:
	// a proposal a human refused leaves no trace but the log.
	Remove(tier Tier, id string) error
	// Tier returns the tier a record lives in.
	Tier(id string) (Tier, error)
	// Hash returns the hash of the file a record lives in, the hash a client
	// carries to prove it read the record as it is now.
	Hash(id string) (string, error)
	// Core reads the file the human writes. An absent file is empty, not an
	// error: a project without a memory core is the normal case.
	Core() (string, error)
}

// FileStore is the Store of a directory on the disk.
type FileStore struct {
	root string
}

// NewFileStore returns the store of one memory root. The directory is created
// on the first write, so a project that never used the memory stays clean.
func NewFileStore(root string) *FileStore {
	return &FileStore{root: root}
}

// Root returns the memory root of the store.
func (s *FileStore) Root() string {
	return s.root
}

// IndexPath returns the directory of the derived index.
func (s *FileStore) IndexPath() string {
	return filepath.Join(s.root, indexDir)
}

// Get returns one record, looking in the tiers a record can live in. The notes
// tier is checked first: it is the only one a search returns.
func (s *FileStore) Get(id string) (Record, error) {
	if err := checkID(id); err != nil {
		return Record{}, err
	}

	for _, tier := range []Tier{TierNotes, TierInbox, TierArchive} {
		record, err := s.GetFrom(tier, id)
		if errors.Is(err, ErrNotFound) {
			continue
		}

		return record, err
	}

	return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
}

// GetFrom returns one record of one tier. An update proposal shares the
// identifier with the record it would change, so a review that means the
// proposal has to name the tier: Get would answer with the notes copy.
func (s *FileStore) GetFrom(tier Tier, id string) (Record, error) {
	if err := checkID(id); err != nil {
		return Record{}, err
	}

	path, err := s.path(tier, id)
	if err != nil {
		return Record{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Record{}, fmt.Errorf("%w: %s", ErrNotFound, id)
	}
	if err != nil {
		return Record{}, fmt.Errorf("memory: reading %s: %w", path, err)
	}
	record, err := Parse(data)
	if err != nil {
		return Record{}, err
	}

	return record, nil
}

// Put writes a record into a tier. The write is a temporary file renamed over
// the target, so a reader never sees half a record and a crash leaves the
// previous one.
func (s *FileStore) Put(tier Tier, r Record) error {
	path, err := s.path(tier, r.ID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), dirMode); err != nil {
		return fmt.Errorf("memory: creating %s: %w", filepath.Dir(path), err)
	}

	data, err := Render(r)
	if err != nil {
		return err
	}

	return writeFileAtomic(path, data)
}

// List returns the records of the tiers the filter names, sorted by identifier.
// An unreadable file is skipped: one record written by a hand that the parser
// does not know must not take the whole memory down.
func (s *FileStore) List(f Filter) ([]Record, error) {
	tiers := []Tier{TierNotes, TierInbox, TierArchive}
	if f.Tier != "" {
		if f.Tier == TierCore {
			// The core is one file of free text, not a tier of records.
			return nil, nil
		}
		tiers = []Tier{f.Tier}
	}

	var out []Record
	for _, tier := range tiers {
		records, err := s.listTier(tier, f)
		if err != nil {
			return nil, err
		}
		out = append(out, records...)
	}

	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })

	return out, nil
}

// Move carries a record from the tier it lives in to another one. The old file
// is located before the new one is written: after the write both tiers would
// hold the record, and a lookup could no longer tell the old copy from the new
// one. A failed move leaves the record where it was.
func (s *FileStore) Move(id string, to Tier) error {
	from, err := s.locate(id)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(from)
	if err != nil {
		return fmt.Errorf("memory: reading %s: %w", from, err)
	}
	record, err := Parse(data)
	if err != nil {
		return err
	}

	if err := s.Put(to, record); err != nil {
		return err
	}

	target, err := s.path(to, id)
	if err != nil {
		return err
	}
	if from == target {
		return nil
	}
	if err := os.Remove(from); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: removing %s: %w", from, err)
	}

	return nil
}

// Tier returns the tier a record lives in. The index holds the notes tier only,
// so a record anywhere else is known to the store alone.
func (s *FileStore) Tier(id string) (Tier, error) {
	for _, tier := range []Tier{TierNotes, TierInbox, TierArchive} {
		path, err := s.path(tier, id)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(path); err == nil {
			return tier, nil
		}
	}

	return "", fmt.Errorf("%w: %s", ErrNotFound, id)
}

// Hash returns the hash of the file a record lives in.
func (s *FileStore) Hash(id string) (string, error) {
	path, err := s.locate(id)
	if err != nil {
		return "", err
	}

	return HashFile(path)
}

// Remove deletes the file of a record from one tier. An absent file is not an
// error: a reject of a proposal that is already gone is a reject that landed.
func (s *FileStore) Remove(tier Tier, id string) error {
	path, err := s.path(tier, id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: removing %s: %w", path, err)
	}

	return nil
}

// Core reads the file the human writes.
func (s *FileStore) Core() (string, error) {
	data, err := os.ReadFile(filepath.Join(s.root, coreFile))
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: reading %s: %w", coreFile, err)
	}

	return string(data), nil
}

// listTier reads one tier of the store.
func (s *FileStore) listTier(tier Tier, f Filter) ([]Record, error) {
	dir, err := s.tierDir(tier)
	if err != nil {
		return nil, err
	}

	// The notes tier is a directory per type, the other two are flat, so the
	// walk is what both layouts have in common.
	var out []Record
	// A record that does not parse is skipped, but not silently: a typo in a
	// date must not make a record invisible without a word about it.
	var skipped []string
	err = filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("memory: reading %s: %w", entry.Name(), err)
		}
		record, err := Parse(data)
		if err != nil {
			skipped = append(skipped, fmt.Sprintf("%s: %v", entry.Name(), err))

			return nil
		}
		if matches(record, f) {
			out = append(out, record)
		}

		return nil
	})
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}

		return nil, err
	}
	if len(skipped) > 0 {
		fmt.Fprintf(os.Stderr, "memory: skipped %d unreadable record(s) in %s\n", len(skipped), dir)
		for _, line := range skipped {
			fmt.Fprintf(os.Stderr, "memory: %s\n", line)
		}
	}

	return out, nil
}

// locate returns the file a record lives in now.
func (s *FileStore) locate(id string) (string, error) {
	for _, tier := range []Tier{TierNotes, TierInbox, TierArchive} {
		path, err := s.path(tier, id)
		if err != nil {
			return "", err
		}
		if _, err := os.Stat(path); err == nil {
			return path, nil
		}
	}

	return "", fmt.Errorf("%w: %s", ErrNotFound, id)
}

// tierDir returns the directory of one tier.
func (s *FileStore) tierDir(tier Tier) (string, error) {
	switch tier {
	case TierNotes:
		return filepath.Join(s.root, string(TierNotes)), nil
	case TierInbox:
		return filepath.Join(s.root, string(TierInbox)), nil
	case TierArchive:
		return filepath.Join(s.root, string(TierArchive)), nil
	}

	return "", fmt.Errorf("memory: tier %q holds no records of its own", tier)
}

// path returns the file one record lives in. The identifier is a validated slug
// and the type a known name, so the result cannot leave the root; the join is
// checked anyway, because a path built from data is the one thing worth
// checking twice.
func (s *FileStore) path(tier Tier, id string) (string, error) {
	if err := checkID(id); err != nil {
		return "", err
	}

	var relative string
	switch tier {
	case TierNotes:
		relative = filepath.Join(string(TierNotes), recordType(id), id+".md")
	case TierInbox:
		relative = filepath.Join(string(TierInbox), id+".md")
	case TierArchive:
		relative = filepath.Join(string(TierArchive), id+".md")
	default:
		return "", fmt.Errorf("memory: tier %q holds no records of its own", tier)
	}

	return s.inside(relative)
}

// inside resolves a root-relative path and refuses one that leaves the root.
func (s *FileStore) inside(relative string) (string, error) {
	clean := filepath.Clean(filepath.Join(s.root, filepath.FromSlash(relative)))
	if !strings.HasPrefix(clean, filepath.Clean(s.root)+string(os.PathSeparator)) {
		return "", fmt.Errorf("memory: %q leaves the memory root", relative)
	}

	return clean, nil
}

// matches reports a record passes a filter.
func matches(r Record, f Filter) bool {
	if f.Type != "" && r.Type != f.Type {
		return false
	}
	if f.Status != "" && r.Status != f.Status {
		return false
	}

	return true
}

// checkID refuses an identifier that is not a slug.
func checkID(id string) error {
	if !idPattern.MatchString(id) {
		return fmt.Errorf("memory: identifier %q is not an ASCII slug of at most 80 characters", id)
	}

	return nil
}

// recordType reads the type out of an identifier: the part before the first
// dash, which is what the identifier is built from.
func recordType(id string) string {
	name, _, _ := strings.Cut(id, "-")

	return name
}

// RecordPath returns the file a record lives in, relative to the memory root.
// It is what a client shows and what memory_get names, so it follows the tier
// the record is actually in and not the one a reader assumed.
func RecordPath(tier Tier, r Record) string {
	switch tier {
	case TierInbox, TierArchive:
		return path.Join(string(tier), r.ID+".md")
	default:
		return path.Join(string(TierNotes), string(r.Type), r.ID+".md")
	}
}

// writeFileAtomic writes a file through a temporary name in the same directory,
// so a reader sees either the old content or the new one.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	temp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".*")
	if err != nil {
		return fmt.Errorf("memory: creating a temporary file in %s: %w", dir, err)
	}
	name := temp.Name()

	// A failed write leaves the temporary file for a human to read; a successful
	// one must not.
	removed := false
	defer func() {
		if !removed {
			_ = os.Remove(name)
		}
	}()

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return fmt.Errorf("memory: writing %s: %w", name, err)
	}
	if err := temp.Chmod(fileMode); err != nil {
		_ = temp.Close()
		return fmt.Errorf("memory: setting the mode of %s: %w", name, err)
	}
	// The rename is only as durable as the data behind it: without a sync the
	// rename can survive a crash and point at a file that was never written.
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return fmt.Errorf("memory: syncing %s: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("memory: closing %s: %w", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("memory: renaming %s to %s: %w", name, path, err)
	}
	removed = true

	return nil
}
