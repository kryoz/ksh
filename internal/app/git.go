package app

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/protocol"
)

// gitBranchTTL bounds how often the state poll shells out to git: a client reads
// the branch on every refresh, and a checkout made by hand is seen within one TTL.
const gitBranchTTL = 5 * time.Second

// gitBranchTimeout bounds one git call: a wedged git leaves the branch out of the
// answer and never holds the state poll with it.
const gitBranchTimeout = 3 * time.Second

// Branch returns the branch the project working tree stands on: empty when the
// directory is no checkout, git is not on PATH, HEAD is detached, or the call did
// not answer. The answer is cached for gitBranchTTL, so the windows of one project
// cost one git call per window of time and not one per poll.
func (a *App) Branch(ctx context.Context) string {
	a.gitMu.Lock()
	defer a.gitMu.Unlock()

	root := a.Root()
	if !a.branchAt.IsZero() && a.branchRoot == root && time.Since(a.branchAt) < gitBranchTTL {
		return a.branch
	}

	ctx, cancel := context.WithTimeout(ctx, gitBranchTimeout)
	defer cancel()

	branch := ""
	out, err := exec.CommandContext(ctx, "git", "-C", root, "branch", "--show-current").Output()
	if err == nil {
		branch = strings.TrimSpace(string(out))
	}
	a.branch = branch
	a.branchRoot = root
	a.branchAt = time.Now()

	return a.branch
}

// ChangedFiles lists the paths the working tree differs from HEAD in: staged,
// unstaged and untracked. The porcelain output is NUL-terminated, so a path
// with spaces or quotes comes back whole. A rename carries its original path
// as the next field, which is skipped: the destination is the changed file.
func (a *App) ChangedFiles(ctx context.Context) ([]protocol.ChangedFile, error) {
	ctx, cancel := context.WithTimeout(ctx, gitBranchTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "git", "-C", a.Root(), "status", "--porcelain=v1", "-z", "--untracked-files=normal").Output()
	if err != nil {
		return nil, err
	}
	changed := make([]protocol.ChangedFile, 0)
	fields := strings.Split(string(out), "\x00")
	for i := 0; i < len(fields); i++ {
		field := fields[i]
		if len(field) < 4 {
			continue
		}
		status := field[:2]
		changed = append(changed, protocol.ChangedFile{Path: field[3:], Status: status})
		if status[0] == 'R' || status[0] == 'C' || status[1] == 'R' || status[1] == 'C' {
			i++ // the next field is the original path of the rename, not a change
		}
	}
	return changed, nil
}

// maxFileDiffBytes bounds one file diff: a generated file can differ by
// megabytes, and the panel shows the head of it with the cut announced.
const maxFileDiffBytes = 1 << 20

// FileDiff returns the unified diff of one changed file against HEAD. An
// untracked file has no HEAD to diff against, so it is diffed against the
// empty file. The path must stay inside the project: a client asks for a path
// of the changed_files list, and a ".." in it would read outside the root.
func (a *App) FileDiff(ctx context.Context, path string) (string, bool, error) {
	if path == "" || strings.HasPrefix(path, "/") {
		return "", false, fmt.Errorf("file diff needs a project-relative path")
	}
	for _, part := range strings.Split(path, "/") {
		if part == ".." {
			return "", false, fmt.Errorf("file diff path %q leaves the project", path)
		}
	}
	ctx, cancel := context.WithTimeout(ctx, gitBranchTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "git", "-C", a.Root(), "diff", "HEAD", "--no-color", "--", path).Output()
	if err != nil {
		return "", false, err
	}
	if len(out) == 0 {
		// No HEAD version: an untracked file. --no-index exits 1 when the
		// files differ, which is the answer, not a failure.
		out, err = exec.CommandContext(ctx, "git", "-C", a.Root(), "diff", "--no-index", "--no-color", "/dev/null", path).Output()
		if err != nil {
			var exitErr *exec.ExitError
			if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
				return "", false, err
			}
		}
	}
	if len(out) > maxFileDiffBytes {
		cut := strings.LastIndex(string(out[:maxFileDiffBytes]), "\n")
		if cut > 0 {
			return string(out[:cut]), true, nil
		}
		return string(out[:maxFileDiffBytes]), true, nil
	}
	return string(out), false, nil
}
