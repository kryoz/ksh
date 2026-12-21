package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
)

// The classes a stale mark names. They are the words the recall block and the
// review screen group by: the sources a human acts on come after the class
// and a colon.
const (
	StaleSourceMissing = "source missing"
	StaleSourceChanged = "source changed"
	StaleWitnessGone   = "witness gone"
)

// sourceView is what one check knows about a source path. The committed blob
// is the hash the tree of HEAD carries, "" when the path is not committed or
// the baseline is the working copy.
type sourceView struct {
	committed string
	disk      string // content hash on the disk, "" when the file is gone
	dir       bool   // a directory has no content to hash
	content   []byte // the bytes of the file, nil when unread or not read
}

// Checker compares the sources of records with the baseline of the project and
// marks the records that no longer match. The mark lives in the index and
// nowhere else: a record file is not rewritten because its source moved, so
// the repository stays quiet and the human decides what the mark means.
type Checker struct {
	root  string
	index Index
	base  *baselineSet
}

// NewChecker returns the checker of one project root. A source path is named
// from the repository, so the root is what turns it into a path on the disk.
func NewChecker(root string, index Index) *Checker {
	return &Checker{root: root, index: index, base: newBaseline(root)}
}

// Baseline names what the check compares a source against: the tree of HEAD or
// the working copy. A rule that settles a mark by itself asks this first: where
// no commit carries the baseline, every edit is a change and no rule decides.
func (c *Checker) Baseline(ctx context.Context) (string, error) {
	kind, _, err := c.base.snapshot(ctx)
	if err != nil {
		return "", err
	}

	return kind, nil
}

// Check returns the reason each record is stale, keyed by record id. A record
// whose sources still match is absent from the map, and a mark the index
// carries for it is cleared: a record whose hash a human refreshed is not
// stale any more.
func (c *Checker) Check(ctx context.Context, records []Record) (map[string]string, error) {
	kind, blobs, err := c.base.snapshot(ctx)
	if err != nil {
		return nil, err
	}
	marks, err := c.index.Marks(ctx)
	if err != nil {
		return nil, err
	}

	view, err := c.viewer(ctx, kind, blobs, records)
	if err != nil {
		return nil, err
	}

	// One read for the whole index and one write for the diff: a check that
	// runs on every turn and every screen does not ask the index record by
	// record.
	out := map[string]string{}
	updates := map[string]string{}
	for _, record := range records {
		reason, err := staleReason(record, kind, view)
		if err != nil {
			return nil, err
		}

		// The mark is already there and unchanged: the record is still stale,
		// and a caller that reads the state has to be told so.
		if reason == marks[record.ID] {
			if reason != "" {
				out[record.ID] = reason
			}

			continue
		}

		updates[record.ID] = reason
		if reason != "" {
			out[record.ID] = reason
		}
	}
	if err := c.index.SetMarks(ctx, updates); err != nil {
		return nil, err
	}
	return out, nil
}

// CheckHits marks the sources of the records a search returned and fills the
// reason of every hit. It is the recall path: the check runs inside the recall
// timeout, so a slow disk costs the turn its marks and not its answer.
func (c *Checker) CheckHits(ctx context.Context, hits []Hit) error {
	if len(hits) == 0 {
		return nil
	}

	records := make([]Record, len(hits))
	for index, hit := range hits {
		records[index] = hit.Record
	}

	reasons, err := c.Check(ctx, records)
	if err != nil {
		return err
	}
	for index := range hits {
		hits[index].Stale = reasons[hits[index].Record.ID]
	}

	return nil
}

// Move answers where the content of one source lives in the committed tree
// now: a record that carries the blob of its content finds a pure move by
// that hash alone. Only a review list applies the answer, never a recall.
func (c *Checker) Move(ctx context.Context, source Source) (string, bool, error) {
	kind, blobs, err := c.base.snapshot(ctx)
	if err != nil {
		return "", false, err
	}
	if kind != BaselineCommit {
		return "", false, nil
	}
	if _, tracked := blobs[source.Path]; tracked {
		return "", false, nil
	}

	path, ok := moved(blobs, source.Blob)

	return path, ok, nil
}

// Refresh returns the sources of one record with the hash of the content on
// the disk and the blob the tree of HEAD carries: what a confirm writes back. A
// source whose file is gone is refused - a record about a path that no longer
// exists only a rewrite settles.
func (c *Checker) Refresh(ctx context.Context, record Record) ([]Source, error) {
	kind, blobs, err := c.base.snapshot(ctx)
	if err != nil {
		return nil, err
	}

	out := make([]Source, 0, len(record.Sources))
	for _, source := range record.Sources {
		refreshed := source
		resolved, err := resolveSource(c.root, source.Path)
		if err != nil {
			return nil, fmt.Errorf("memory: record %s: source %s is gone, rewrite the record", record.ID, source.Path)
		}
		info, err := os.Stat(resolved)
		switch {
		case err == nil && info.IsDir():
			// A directory has no content to hash: the source stays as it is.
		case err == nil:
			content, err := os.ReadFile(resolved)
			if err != nil {
				return nil, err
			}
			refreshed.Hash = hashOf(content)
			refreshed.Witness = witnesses(record.witnessText(), content)
			refreshed.Blob = ""
			if kind == BaselineCommit {
				// The baseline is the tree and not the scratch: a confirm over
				// a dirty working copy moves the record to what HEAD carries.
				refreshed.Blob = blobs[source.Path]
				if refreshed.Blob == "" {
					refreshed.Blob = HashObject(ctx, c.root, resolved)
				}
			}
		case errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("memory: record %s: source %s is gone, rewrite the record", record.ID, source.Path)
		default:
			return nil, err
		}
		out = append(out, refreshed)
	}

	return out, nil
}

// viewer resolves what one check knows about a source path, one read of the
// disk per path at most. The disk is read only when the comparison of the
// commit cannot decide or a witness needs the content: between commits a
// check of a baselined record reads no files at all.
func (c *Checker) viewer(ctx context.Context, kind string, blobs map[string]string, records []Record) (func(string) (sourceView, error), error) {
	skip := map[string]bool{}
	for _, record := range records {
		for _, source := range record.Sources {
			if source.Path == "" {
				continue
			}
			if _, seen := skip[source.Path]; !seen {
				skip[source.Path] = true
			}
			if !settled(kind, blobs, source) {
				skip[source.Path] = false
			}
		}
	}

	views := map[string]sourceView{}
	return func(path string) (sourceView, error) {
		if view, seen := views[path]; seen {
			return view, nil
		}

		view := sourceView{}
		if kind == BaselineCommit {
			view.committed = blobs[path]
		}
		if !skip[path] {
			resolved, err := resolveSource(c.root, path)
			switch {
			case err != nil:
				// The Gate refused such a path at the write; a hand-edited
				// file may still carry one, and it is a source that is gone.
			default:
				info, statErr := os.Stat(resolved)
				switch {
				case statErr == nil && info.IsDir():
					view.dir = true
				case statErr == nil:
					content, err := os.ReadFile(resolved)
					if err != nil {
						return sourceView{}, err
					}
					view.content = content
					view.disk = hashOf(content)
				case errors.Is(statErr, fs.ErrNotExist):
				default:
					return sourceView{}, statErr
				}
			}
		}
		views[path] = view

		return view, nil
	}, nil
}

// settled reports whether the comparison of the commit settles one source
// alone: the tree carries the content the record was written against, so its
// witnesses are alive by construction and the disk is not read at all.
func settled(kind string, blobs map[string]string, source Source) bool {
	return kind == BaselineCommit && blobs[source.Path] != "" &&
		source.Blob == blobs[source.Path] && len(source.Witness) == 0
}

// staleReason is why one record no longer matches its sources, "" while it
// does. The commit baseline decides first: a record whose content HEAD still
// carries stands even when the working copy moved. The tree moving is not
// enough either - the record stands while the disk still holds the content it
// was written against. A source with no blob of its own predates the baseline
// and compares the working copy, the way it always did. A witness the content
// lost refutes the record; a decision is about a rule, not about a file, and
// only a newer decision retires it.
func staleReason(record Record, kind string, view func(string) (sourceView, error)) (string, error) {
	if record.Type == TypeDecision {
		return "", nil
	}

	missing, changed, refuted := []string{}, []string{}, []string{}

	for _, source := range record.Sources {
		if source.Path == "" {
			continue
		}
		state, err := view(source.Path)
		if err != nil {
			return "", err
		}
		if state.dir {
			// A directory has no hash to compare with, and it is there.
			continue
		}

		// A witness the content lost refutes the record wherever the content
		// is in hand; live witnesses let a moved file stand as quietly
		// changed, and an unchanged content says nothing.
		if len(source.Witness) > 0 && state.content != nil {
			if gone := lostWitnesses(source.Witness, state.content); len(gone) > 0 {
				refuted = append(refuted, witnessDetail(source.Path, gone))

				continue
			}
		}

		switch {
		case kind == BaselineCommit && state.committed != "" && source.Blob != "":
			// The tree moved. The record stands on the content it was written
			// against, and the disk still holding that content is what keeps a
			// record written over a dirty working copy out of the mark: the
			// commit that carries its content does not make it stale.
			if source.Blob != state.committed && (source.Hash == "" || source.Hash != state.disk) {
				changed = append(changed, source.Path)
			}
		case state.disk == "" && state.committed == "":
			missing = append(missing, source.Path)
		case state.disk == "":
			// Deleted in the working copy and still committed: the baseline
			// stands until the deletion is committed.
		case source.Hash != "":
			if source.Hash != state.disk {
				changed = append(changed, source.Path)
			}
		}
	}

	switch {
	case len(missing) > 0:
		return staleMark(StaleSourceMissing, missing), nil
	case len(refuted) > 0:
		return staleMark(StaleWitnessGone, refuted), nil
	case len(changed) > 0:
		return staleMark(StaleSourceChanged, changed), nil
	default:
		return "", nil
	}
}

// settleable reports whether a mark is one a rule settles without a human: the
// quiet class, and every source it names carries the commit baseline and a
// witness that still lives. A source without a witness has no evidence to act
// on, a source the tree does not carry is compared with the working copy where
// every edit is a change, and a gone source or a dead witness stays a human
// decision.
func settleable(record Record, reason string) bool {
	if StaleClass(reason) != StaleSourceChanged {
		return false
	}

	named := stalePaths(reason)
	if len(named) == 0 {
		return false
	}
	for _, path := range named {
		source, found := sourceOf(record, path)
		if !found || source.Blob == "" || len(source.Witness) == 0 {
			return false
		}
	}

	return true
}

// staleMark names the cause and the sources it names: the class a stat groups
// by comes before the colon, the paths a human acts on come after it, in a
// stable order, so a mark that says the same thing is the same string.
func staleMark(class string, paths []string) string {
	sorted := slices.Sorted(slices.Values(paths))
	if len(sorted) == 1 {
		return class + ": " + sorted[0]
	}

	return class + ": " + strings.Join(sorted, ", ")
}

// witnessDetail names the path and the witnesses it lost: the words a human
// and a model act on.
func witnessDetail(path string, gone []string) string {
	return path + " (" + strings.Join(slices.Sorted(slices.Values(gone)), ", ") + ")"
}

// lostWitnesses names the witnesses the content no longer carries.
func lostWitnesses(witness []string, content []byte) []string {
	var gone []string
	for _, name := range witness {
		if !bytes.Contains(content, []byte(name)) {
			gone = append(gone, name)
		}
	}

	return gone
}

// StaleClass names the cause of a mark without its sources: what the stats
// group by and what a client compares between turns.
func StaleClass(reason string) string {
	if class, _, found := strings.Cut(reason, ": "); found {
		return class
	}

	return reason
}

// stalePaths names the sources of a mark: the class comes before the colon and
// the paths after it, in the order staleMark wrote them.
func stalePaths(reason string) []string {
	_, paths, found := strings.Cut(reason, ": ")
	if !found || paths == "" {
		return nil
	}

	return strings.Split(paths, ", ")
}

// sourceOf finds the source of one record by the path a mark names.
func sourceOf(record Record, path string) (Source, bool) {
	for _, source := range record.Sources {
		if source.Path == path {
			return source, true
		}
	}

	return Source{}, false
}
