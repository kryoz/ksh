package tools

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ResolvePath resolves path against root and bounds nothing: reading reaches any
// path on disk. The existing prefix is resolved through symlinks so a root
// reached by a link (the macOS temp dirs) still names its own children.
func ResolvePath(root, path string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}

	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, path)
	}

	return resolveExisting(filepath.Clean(candidate))
}

// SafePath resolves path inside root and refuses escapes, including the ones
// that arrive through a symlink pointing outside the project. It bounds the
// write tools only: they are the side that can damage files outside the project,
// and a shell command has never been bounded at all. The system temp dir is
// allowed too: scratch files (release notes, temp outputs) belong there, and
// it is a scratch area, not a place to damage.
// approvedPathKey marks a path the permission gate approved for one call: the
// write still leaves the project, but the user said yes to this exact path.
type approvedPathKey struct{}

// WithApprovedPath returns ctx carrying the resolved path a gated call was
// approved for.
func WithApprovedPath(ctx context.Context, resolved string) context.Context {
	return context.WithValue(ctx, approvedPathKey{}, resolved)
}

func SafePath(ctx context.Context, root, path string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}
	resolvedRoot, err := resolveExisting(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}

	candidate, err := ResolvePath(root, path)
	if err != nil {
		return "", fmt.Errorf("resolving %s: %w", path, err)
	}

	if candidate != resolvedRoot && !strings.HasPrefix(candidate, resolvedRoot+string(os.PathSeparator)) {
		if approved, ok := ctx.Value(approvedPathKey{}).(string); ok && approved == candidate {
			return candidate, nil
		}
		// os.TempDir() is $TMPDIR on macOS (/var/folders/.../T), not /tmp, so
		// both spellings of the scratch area are allowed, but only direct
		// children: a whole-subtree exemption would let one temp-rooted
		// project write into another.
		for _, scratch := range []string{os.TempDir(), "/tmp"} {
			if dir, err := resolveExisting(scratch); err == nil && filepath.Dir(candidate) == dir {
				return candidate, nil
			}
		}
		return "", fmt.Errorf("path %s is outside the project root", path)
	}

	return candidate, nil
}

// resolveExisting resolves symlinks in the longest existing prefix of a path
// and re-appends the tail that does not exist yet. Without it, a root reached
// through a symlink (the macOS temp dirs) never matches its own children.
func resolveExisting(path string) (string, error) {
	var tail []string
	current := path

	for {
		if resolved, err := filepath.EvalSymlinks(current); err == nil {
			return filepath.Join(append([]string{resolved}, tail...)...), nil
		}

		parent := filepath.Dir(current)
		if parent == current {
			return "", fmt.Errorf("no existing parent for %s", path)
		}
		tail = append([]string{filepath.Base(current)}, tail...)
		current = parent
	}
}

// errorResult is the tool-level failure channel: the model sees the message
// and the run continues.
func errorResult(message string) Result {
	return Result{Content: message, IsError: true}
}
