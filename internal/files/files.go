// Package files lists the project files a client completes @ mentions from.
// The listing is shared by the terminal and the web client, so both offer the
// same candidates for the same project.
package files

import (
	"bufio"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// The file list @ completion matches against is bounded: a huge repo would cost
// more than it pays back, and a completion menu cannot show thousands of rows.
const (
	// maxPaths caps the listing a client is handed.
	maxPaths = 20000

	completionWalkDepth = 12
)

// skipDirs are the trees no prompt ever needs a path from.
var skipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "__pycache__": true}

// Loader lists the project files of one root.
type Loader struct {
	root   string
	binary string
}

// New returns a loader rooted at the project directory. It uses ripgrep when
// the binary is on PATH, because ripgrep reads .gitignore and a generated tree
// stays out of the candidates.
func New(root, binary string) Loader {
	if binary == "" {
		binary = "rg"
	}

	return Loader{root: root, binary: binary}
}

// Load returns the project files as project-relative slash paths.
func (l Loader) Load(ctx context.Context) ([]string, error) {
	if l.root == "" {
		return nil, errors.New("the project root is not set")
	}
	if _, err := exec.LookPath(l.binary); err == nil {
		paths, err := l.listWithRipgrep(ctx)
		if err == nil {
			return paths, nil
		}
		// A cancelled scan is the caller's answer: falling back to the walk
		// would do the very work they asked to stop.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return l.walk(ctx)
}

// listWithRipgrep asks ripgrep for the tracked-and-unignored files. The scan of
// a large tree is the slow part of the listing, so the caller's context is what
// cancels it: a client that hangs up stops the child process.
func (l Loader) listWithRipgrep(ctx context.Context) ([]string, error) {
	cmd := exec.CommandContext(ctx, l.binary,
		"--files", "--hidden", "--no-config", "--sort=path", "--glob", "!.git", l.root)
	cmd.Dir = l.root
	out, err := cmd.Output()
	if err != nil && !noFileMatches(err) {
		return nil, err
	}

	paths := make([]string, 0, 256)
	scanner := bufio.NewScanner(strings.NewReader(string(out)))
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		path := strings.TrimSpace(scanner.Text())
		if path == "" {
			continue
		}
		if relative, ok := l.relative(path); ok {
			paths = append(paths, relative)
		}
		if len(paths) >= maxPaths {
			break
		}
	}

	return paths, scanner.Err()
}

// walk is the fallback listing: no ripgrep, no .gitignore, only the depth and
// the cap keeping it finite. The context stops the walk between entries.
func (l Loader) walk(ctx context.Context) ([]string, error) {
	root := filepath.Clean(l.root)
	var paths []string

	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err != nil {
			if entry != nil && entry.IsDir() {
				return filepath.SkipDir
			}

			return nil
		}

		name := entry.Name()
		if entry.IsDir() {
			if skipDirs[name] {
				return filepath.SkipDir
			}
			if depth := strings.Count(strings.TrimPrefix(path, root), string(os.PathSeparator)); depth > completionWalkDepth {
				return filepath.SkipDir
			}

			return nil
		}

		relative, ok := l.relative(path)
		if !ok {
			return nil
		}

		paths = append(paths, relative)
		if len(paths) >= maxPaths {
			return filepath.SkipAll
		}

		return nil
	})
	if err != nil {
		return nil, err
	}

	return paths, nil
}

// relative turns an absolute path into a project-relative slash path, dropping
// anything that escapes the root.
func (l Loader) relative(path string) (string, bool) {
	relative, err := filepath.Rel(l.root, path)
	if err != nil || relative == "." || strings.HasPrefix(relative, "..") {
		return "", false
	}

	return filepath.ToSlash(relative), true
}

// noFileMatches reports ripgrep exit code 1, "no matches", which an empty
// project answers with.
func noFileMatches(err error) bool {
	var exit *exec.ExitError

	return errors.As(err, &exit) && exit.ExitCode() == 1
}
