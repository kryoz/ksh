package memory

import (
	"context"
	"errors"
	"io/fs"
	"os"
)

// The reasons a record is marked stale. They are the words the recall block and
// the review screen show, so they name the cause and nothing else.
const (
	StaleSourceMissing = "source missing"
	StaleSourceChanged = "source changed"
)

// Checker compares the sources of records with the disk and marks the records
// that no longer match. The mark lives in the index and nowhere else: a record
// file is not rewritten because its source moved, so the repository stays quiet
// and the human decides what the mark means.
type Checker struct {
	root  string
	index Index
}

// NewChecker returns the checker of one project root. A source path is named
// from the repository, so the root is what turns it into a path on the disk.
func NewChecker(root string, index Index) *Checker {
	return &Checker{root: root, index: index}
}

// Check returns the reason each record is stale, keyed by record id. A record
// whose sources still match is absent from the map, and a mark the index carries
// for it is cleared: a record whose hash a human refreshed is not stale any more.
func (c *Checker) Check(ctx context.Context, records []Record) (map[string]string, error) {
	hashes, err := c.hashSources(records)
	if err != nil {
		return nil, err
	}
	// ponytail: the whole check costs one walk of the notes directory, which is
	// ~200 ms on 5000 records; upgrade when a screen refreshes faster than a
	// human reads, with a parsed-record cache keyed by file hash.
	// One read for the whole index and one write for the diff: a check that
	// runs on every turn and every screen does not ask the index record by
	// record.
	marks, err := c.index.Marks(ctx)
	if err != nil {
		return nil, err
	}

	out := map[string]string{}
	updates := map[string]string{}
	for _, record := range records {
		reason := staleReason(record, hashes)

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

// hashSources hashes every distinct source path once. A path that is gone maps
// to "": the record is stale because its source is missing, and that is an
// answer and not a failure of the check. A directory has no content to hash, so
// it maps to noBaseline: the record was written without a comparable hash, and
// it can only go stale by disappearing.
const noBaseline = "\x00"

func (c *Checker) hashSources(records []Record) (map[string]string, error) {
	out := map[string]string{}
	for _, record := range records {
		for _, source := range record.Sources {
			if source.Path == "" {
				continue
			}
			if _, seen := out[source.Path]; seen {
				continue
			}

			// The Gate refused such a path at the write; a hand-edited file
			// may still carry one, and it is a source that is gone.
			path, err := resolveSource(c.root, source.Path)
			if err != nil {
				out[source.Path] = StaleSourceMissing

				continue
			}
			info, err := os.Stat(path)
			switch {
			case err == nil && info.IsDir():
				out[source.Path] = noBaseline
			case err == nil:
				hash, err := HashFile(path)
				if err != nil {
					return nil, err
				}
				out[source.Path] = hash
			case errors.Is(err, fs.ErrNotExist):
				out[source.Path] = ""
			default:
				return nil, err
			}
		}
	}

	return out, nil
}

// staleReason is why one record no longer matches its sources, "" while it does.
// A source written without a hash has no baseline to compare with, so it can
// only go stale by disappearing.
func staleReason(record Record, hashes map[string]string) string {
	missing, changed := false, false

	for _, source := range record.Sources {
		hash, seen := hashes[source.Path]
		if !seen {
			continue
		}
		switch {
		case hash == "":
			missing = true
		case hash == noBaseline:
			// A directory has no hash to compare with, and it is there.
		case source.Hash == "":
		case hash != source.Hash:
			changed = true
		}
	}

	switch {
	case missing:
		return StaleSourceMissing
	case changed:
		return StaleSourceChanged
	default:
		return ""
	}
}
