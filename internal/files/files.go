// Package files lists the project files a client completes @ mentions from.
// The listing is shared by the terminal and the web client, so both offer the
// same candidates for the same project.
package files

import (
	"bufio"
	"context"
	"errors"
	"fmt"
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

	// dirEntries caps one directory listing: a folder of thousands of rows is
	// not a completion list either.
	dirEntries = 500
)

// skipDirs are the trees no prompt ever needs a path from.
var skipDirs = map[string]bool{".git": true, "node_modules": true, ".venv": true, "__pycache__": true}

// Loader lists the project files of one root.
type Loader struct {
	root   string
	binary string

	// env is the environment of the project, as KEY=value entries, given to the
	// listing binary on top of the harness environment.
	env []string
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

// WithEnv gives the listing binary the environment of the project the loader is
// rooted in and returns the loader.
func (l Loader) WithEnv(env []string) Loader {
	l.env = env

	return l
}

// Load returns the project files as project-relative slash paths.
func (l Loader) Load(ctx context.Context) ([]string, error) {
	if l.root == "" {
		return nil, errors.New("the project root is not set")
	}
	if _, err := exec.LookPath(l.binary); err == nil {
		paths, err := l.listWithRipgrep(ctx, true)
		if err == nil {
			return paths, nil
		}
		// A cancelled scan is the caller's answer: falling back to the walk
		// would do the very work they asked to stop.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A ripgrep older than the flag opting out of git's machine-level excludes
		// file refuses to run it, and the walk behind it knows no .gitignore at all:
		// such a binary gets one listing asked without the flag.
		if unknownFlag(err) {
			paths, err := l.listWithRipgrep(ctx, false)
			if err == nil {
				return paths, nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
		}
	}

	return l.walk(ctx)
}

// listWithRipgrep asks ripgrep for the tracked-and-unignored files. The scan of
// a large tree is the slow part of the listing, so the caller's context is what
// cancels it: a client that hangs up stops the child process.
//
// --no-ignore-global keeps git's machine-level excludes file out of the listing:
// it is one developer's personal choice and not a project rule, and it hides
// files a mention has to reach - AGENTS.md is a common victim of it.
//
// noIgnoreGlobal is the flag that opts out of it, and an old ripgrep has none.
func (l Loader) listWithRipgrep(ctx context.Context, noIgnoreGlobal bool) ([]string, error) {
	args := []string{"--files", "--hidden", "--no-config", "--sort=path", "--glob", "!.git"}
	if noIgnoreGlobal {
		args = append(args, "--no-ignore-global")
	}

	cmd := exec.CommandContext(ctx, l.binary, append(args, l.root)...)
	cmd.Dir = l.root
	if len(l.env) > 0 {
		cmd.Env = append(os.Environ(), l.env...)
	}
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

// Dir lists one directory of the file system for a mention that leaves the
// project. The path is resolved the way a mention reads: "~" is the home, an
// absolute path stands as it is, and anything else sits under the project root,
// so ".." walks above it. The entries come back the way a draft carries them -
// project-relative inside the root, "~/..." under the home, absolute outside it -
// with a folder carrying its trailing slash.
func Dir(ctx context.Context, root, path string) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	dir, err := resolveDir(root, path)
	if err != nil {
		return nil, err
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading directory %s: %w", dir, err)
	}

	prefix := spell(root, dir)
	out := make([]string, 0, min(len(entries), dirEntries))
	for _, entry := range entries {
		name := entry.Name()
		if skipDirs[name] || len(out) >= dirEntries {
			continue
		}
		if entry.IsDir() {
			name += "/"
		}
		out = append(out, prefix+name)
	}

	return out, nil
}

// resolveDir is the directory a mention path names: the home for "~", the path
// itself when it is absolute, and the project's child otherwise, which is where
// ".." and "../.." get their meaning from.
func resolveDir(root, path string) (string, error) {
	asked := strings.TrimSpace(path)
	if asked == "" {
		asked = "."
	}

	if asked == "~" || strings.HasPrefix(asked, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolving the home directory: %w", err)
		}

		return filepath.Join(home, strings.TrimPrefix(asked, "~")), nil
	}
	if filepath.IsAbs(asked) {
		return filepath.Clean(asked), nil
	}
	if root == "" {
		return "", errors.New("the project root is not set")
	}

	return filepath.Join(root, asked), nil
}

// spell is the prefix a listing of dir is written with: bare names inside the
// project root, "~/..." under the home, and the absolute path outside both. A
// directory that is itself a separator keeps its own spelling: the listing of "/"
// is "/Users" and not "//Users", which is the path a draft can type back.
func spell(root, dir string) string {
	for _, base := range []struct {
		mark string
		path string
	}{{"", root}, {"~/", home()}} {
		if base.path == "" {
			continue
		}
		if base.path == dir {
			return base.mark
		}

		relative, err := filepath.Rel(base.path, dir)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(os.PathSeparator)) {
			continue
		}

		return base.mark + filepath.ToSlash(relative) + "/"
	}

	slash := filepath.ToSlash(dir)
	if strings.HasSuffix(slash, "/") {
		return slash
	}

	return slash + "/"
}

// home is the home directory of the user, or the empty string when the platform
// does not name one: a listing that cannot spell "~" spells the absolute path.
func home() string {
	value, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return value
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

// unknownFlag reports ripgrep's refusal of a flag it does not know: exit code 2
// with that phrase on stderr, which is how a binary older than the flag says so.
func unknownFlag(err error) bool {
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 2 {
		return false
	}

	return strings.Contains(string(exit.Stderr), "unrecognized flag")
}
