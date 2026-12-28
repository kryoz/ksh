package tools

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
)

// NeedsAsk reports whether a gated call needs the user before it runs, the
// rule both permission gates share: a read-only bash command and a write
// inside the project or the temp dir run without a question, everything
// else asks. A call that names no command or path asks: malformed input
// fails closed, never open.
func NeedsAsk(name string, args json.RawMessage, root string) bool {
	if name == "bash" {
		var fields struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(args, &fields); err != nil || fields.Command == "" {
			return true
		}
		return !IsReadOnlyBash(fields.Command)
	}
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return true
	}
	_, err := SafePath(context.Background(), root, fields.Path)
	return err != nil
}

// PermissionKey is the memory key of a call for an always decision: the
// tool name, plus the resolved path for an outside write, plus the exact
// command for bash, so an always grant for one call does not lift the
// bound for every other call of the same tool.
func PermissionKey(name string, args json.RawMessage, root string) string {
	if name == "bash" {
		var fields struct {
			Command string `json:"command"`
		}
		if err := json.Unmarshal(args, &fields); err == nil && strings.TrimSpace(fields.Command) != "" {
			return name + "\x00" + strings.TrimSpace(fields.Command)
		}
		return name
	}
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return name
	}
	if _, err := SafePath(context.Background(), root, fields.Path); err == nil {
		return name
	}
	if resolved, err := ResolvePath(root, fields.Path); err == nil {
		return name + "\x00" + resolved
	}
	return name
}

// PermissionDirKey is the memory key of the parent directory of a call's
// path, so a directory decision covers every later write under that
// directory, for any path tool. Empty when the call carries no
// resolvable path.
func PermissionDirKey(args json.RawMessage, root string) string {
	var fields struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &fields); err != nil || fields.Path == "" {
		return ""
	}
	resolved, err := ResolvePath(root, fields.Path)
	if err != nil {
		return ""
	}
	return "dir\x00" + filepath.Dir(resolved)
}

// IsReadOnlyBash reports whether a bash command only reads the repo: a
// whitelisted git subcommand, no shell chaining that could hide a write.
// A newline is a separator like ; and &&, so it closes the chain too.
func IsReadOnlyBash(command string) bool {
	if strings.ContainsAny(command, ";&|$`<>\n\r") {
		return false
	}
	fields := strings.Fields(command)
	if len(fields) < 2 || fields[0] != "git" {
		return false
	}
	// --output writes a file, --ext-diff and --textconv run external diff
	// drivers: all can write, so they ask like any other command.
	for _, arg := range fields[2:] {
		if arg == "--output" || strings.HasPrefix(arg, "--output=") ||
			arg == "--ext-diff" || arg == "--textconv" {
			return false
		}
	}
	switch fields[1] {
	case "status", "rev-parse", "ls-files", "cat-file":
		return true
	case "log", "diff", "show":
		// Patches run textconv drivers from .gitattributes, so a patch form
		// is read-only only with --no-textconv; a plain log lists commits.
		hasNoTextconv := false
		for _, arg := range fields[2:] {
			if arg == "--no-textconv" {
				hasNoTextconv = true
			}
		}
		if fields[1] == "log" && !hasPatchForm(fields[2:]) {
			return true
		}
		return hasNoTextconv
	case "branch":
		// Only the listing form: a positional name creates a ref, -f
		// force-resets, so any arg but a display flag asks.
		for _, arg := range fields[2:] {
			switch arg {
			case "-a", "--all", "-r", "--remotes", "-v", "--verbose", "--list", "--color", "--no-color":
			default:
				return false
			}
		}
		return true
	}
	return false
}

// hasPatchForm reports whether a log call shows patches: -p and its synonyms
// (-u, -c, --patch-with-raw, --patch-with-stat, -m/--diff-merges, --cc,
// --dd, --remerge-diff), including bundled short flags.
func hasPatchForm(args []string) bool {
	for _, arg := range args {
		switch arg {
		case "-p", "-u", "-c", "--patch", "--patch-with-raw", "--patch-with-stat", "--diff-merges", "-m", "--diff-merges=first-parent", "--cc", "--dd", "--remerge-diff":
			return true
		}
		if strings.HasPrefix(arg, "--patch-with-") || strings.HasPrefix(arg, "--diff-merges=") {
			return true
		}
		if strings.HasPrefix(arg, "-") && !strings.HasPrefix(arg, "--") {
			for _, r := range arg[1:] {
				if r == 'p' || r == 'u' || r == 'm' || r == 'c' {
					return true
				}
			}
		}
	}
	return false
}
