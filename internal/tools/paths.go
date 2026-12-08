package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// SafePath resolves path inside root and refuses escapes, including the ones
// that arrive through a symlink pointing outside the project.
func SafePath(root, path string) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}
	resolvedRoot, err := resolveExisting(absRoot)
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}

	candidate := path
	if !filepath.IsAbs(candidate) {
		candidate = filepath.Join(absRoot, path)
	}
	candidate, err = resolveExisting(filepath.Clean(candidate))
	if err != nil {
		return "", fmt.Errorf("resolving %s: %w", path, err)
	}

	if candidate != resolvedRoot && !strings.HasPrefix(candidate, resolvedRoot+string(os.PathSeparator)) {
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
