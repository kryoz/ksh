package app

import (
	"context"
	"os/exec"
	"strings"
	"time"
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
