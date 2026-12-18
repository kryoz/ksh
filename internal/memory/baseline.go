package memory

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// The baselines a stale check compares a source against. The commit is the
// tree HEAD names: an edit nobody committed yet does not move the baseline of
// a record. A machine without git, a directory that is no repository and a
// repository without commits all fall back to the working copy.
const (
	BaselineCommit = "commit"
	BaselineDisk   = "working copy"
)

// gitTimeout bounds one git call. A check runs inside the recall timeout: a
// wedged git costs the turn its marks, not its answer.
const gitTimeout = 5 * time.Second

// gitOut runs one git command of the project and returns its stdout.
func gitOut(ctx context.Context, root string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, gitTimeout)
	defer cancel()

	argv := make([]string, 0, len(args)+2)
	if root != "" {
		argv = append(argv, "-C", root)
	}
	argv = append(argv, args...)

	out, err := exec.CommandContext(ctx, "git", argv...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}

	return string(out), nil
}

// notABaseline reports a git failure that says the commit baseline does not
// exist here: no git binary, no repository, no commit yet. Any other failure
// is transient, and the check answers it as an error instead of silently
// comparing against the wrong tree.
func notABaseline(err error) bool {
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		stderr := string(exit.Stderr)
		return strings.Contains(stderr, "not a git repository") ||
			strings.Contains(stderr, "ambiguous argument") ||
			strings.Contains(stderr, "unknown revision")
	}
	// No git binary on the machine is a machine without a commit baseline,
	// not a broken check.
	return errors.Is(err, exec.ErrNotFound)
}

// HashObject returns the blob hash git gives the content of one file: the
// hash a comparison against the tree of HEAD uses. A machine without git
// returns "", and the record keeps the comparison of the working copy.
func HashObject(ctx context.Context, root, path string) string {
	out, err := gitOut(ctx, root, "hash-object", "--", path)
	if err != nil {
		return ""
	}

	return strings.TrimSpace(out)
}

// baselineSet answers what the committed tree carries for a source path. The
// tree of one HEAD is cached: between commits a check reads no files at all.
type baselineSet struct {
	root string

	mu    sync.Mutex
	mode  string            // "" until the first probe, then a baseline constant
	head  string            // the commit the blobs were read at
	blobs map[string]string // path -> blob sha at HEAD, nil on the working copy
}

func newBaseline(root string) *baselineSet {
	return &baselineSet{root: root}
}

// snapshot returns the kind of the baseline and the blobs of HEAD. The blobs
// are nil on the working copy. A moved HEAD reloads the tree in one call.
func (b *baselineSet) snapshot(ctx context.Context) (string, map[string]string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	head, err := gitOut(ctx, b.root, "rev-parse", "HEAD")
	if err != nil {
		if !notABaseline(err) {
			return "", nil, err
		}
		b.mode = BaselineDisk
		b.blobs = nil

		return BaselineDisk, nil, nil
	}
	head = strings.TrimSpace(head)

	if b.mode == BaselineDisk {
		return BaselineDisk, nil, nil
	}
	if b.mode == BaselineCommit && head == b.head {
		return BaselineCommit, b.blobs, nil
	}

	blobs, err := loadTree(ctx, b.root)
	if err != nil {
		if b.mode == BaselineCommit && b.blobs != nil {
			// The tree of the old HEAD still stands: a failed reload must
			// not mark every record stale at once.
			return BaselineCommit, b.blobs, nil
		}

		return "", nil, err
	}
	b.mode = BaselineCommit
	b.head = head
	b.blobs = blobs

	return BaselineCommit, blobs, nil
}

// loadTree reads the tree of HEAD once: every path of the commit in one call,
// whatever the number of records a check compares.
func loadTree(ctx context.Context, root string) (map[string]string, error) {
	out, err := gitOut(ctx, root, "ls-tree", "-r", "-z", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("reading the tree of HEAD: %w", err)
	}

	blobs := map[string]string{}
	for _, entry := range strings.Split(out, "\x00") {
		meta, path, found := strings.Cut(entry, "\t")
		if !found {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			continue
		}
		blobs[path] = fields[2]
	}

	return blobs, nil
}

// moved answers where the content of one source lives in the tree now: a
// record that carries the blob of its content finds a pure move by that hash
// alone. A move that also edited the content stays missing - a human names it.
func moved(blobs map[string]string, blob string) (string, bool) {
	if blob == "" {
		return "", false
	}

	found := ""
	for path, sha := range blobs {
		if sha != blob {
			continue
		}
		if found != "" {
			return "", false
		}
		found = path
	}

	return found, found != ""
}
