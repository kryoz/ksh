package tools

import (
	"context"
	"encoding/json"
	"os"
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
// directory, for any path tool. For bash it is the parent directory of
// the paths the command names, offered only when they all share one
// parent: a command that touches two directories gets no directory
// decision, rather than a guess. Empty when the call names no resolvable
// path.
func PermissionDirKey(args json.RawMessage, root string) string {
	var fields struct {
		Path    string `json:"path"`
		Command string `json:"command"`
	}
	if err := json.Unmarshal(args, &fields); err != nil {
		return ""
	}
	if fields.Path != "" {
		resolved, err := ResolvePath(root, fields.Path)
		if err != nil {
			return ""
		}
		return "dir\x00" + filepath.Dir(resolved)
	}
	if fields.Command == "" {
		return ""
	}
	return bashDirKey(fields.Command, root)
}

// bashDirKey is the directory key of a bash command: the one parent
// directory every path-like token resolves under, or "" when the command
// names no path or names paths in more than one directory.
func bashDirKey(command, root string) string {
	dir := ""
	for _, token := range strings.Fields(command) {
		token = strings.Trim(token, `"'`)
		token = strings.TrimRight(token, ";&|<>")
		if token == "" || strings.HasPrefix(token, "-") || strings.Contains(token, "://") || strings.Contains(token, "=") || !strings.Contains(token, "/") || strings.ContainsAny(token, "*?") || strings.HasSuffix(token, "...") {
			continue
		}
		if token == "~" || strings.HasPrefix(token, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				continue
			}
			token = filepath.Join(home, strings.TrimPrefix(token, "~"))
		}
		resolved, err := ResolvePath(root, token)
		if err != nil {
			continue
		}
		parent := filepath.Dir(resolved)
		if dir == "" {
			dir = parent
		} else if dir != parent {
			return ""
		}
	}
	if dir == "" {
		return ""
	}
	return "dir\x00" + dir
}

// IsReadOnlyBash reports whether a bash command is safe to run without a
// question: a whitelisted git subcommand, a `make` of safe targets, or a
// `go test`/`go vet`/`go build`/`go list`/`go version`/`go env`. No shell
// chaining that could hide a write. A newline is a separator like ; and
// &&, so it closes the chain too.
func IsReadOnlyBash(command string) bool {
	if strings.ContainsAny(command, ";&|$`<>\n\r") {
		return false
	}
	fields := strings.Fields(command)
	if len(fields) < 2 {
		return false
	}
	switch fields[0] {
	case "make":
		return isSafeMake(fields[1:])
	case "go":
		return isSafeGo(fields[1:])
	}
	if fields[0] != "git" {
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

// isSafeMake reports whether a make call only runs safe targets: lint,
// test, vet, check, build. A -f/-C/-e/-W flag, or any other target, asks.
// The only flags allowed are -n/--dry-run and -j/--jobs.
func isSafeMake(args []string) bool {
	targets := 0
	for _, arg := range args {
		switch {
		case arg == "-n", arg == "--dry-run" || strings.HasPrefix(arg, "--dry-run="):
		case arg == "-j", strings.HasPrefix(arg, "-j"), arg == "--jobs" || strings.HasPrefix(arg, "--jobs="):
		case arg == "lint", arg == "test", arg == "vet", arg == "check", arg == "build":
			targets++
		default:
			return false
		}
	}
	return targets > 0
}

// isSafeGo reports whether a go call is read-only enough to skip the
// question: test, vet, list, version, env, and build of ./... only. A
// single-package build writes its binary into the project, and write or
// exec flags (-o, -c, -coverprofile, -trace, -cpuprofile, -memprofile,
// -outputdir, -vettool, -exec, go env -w/-u) write files or run external
// programs, so they ask like any other command.
func isSafeGo(args []string) bool {
	if len(args) == 0 {
		return false
	}
	switch args[0] {
	case "test", "vet":
		for _, arg := range args[1:] {
			if arg == "-c" || strings.HasPrefix(arg, "-coverprofile") || strings.HasPrefix(arg, "-trace") ||
				strings.HasPrefix(arg, "-cpuprofile") || strings.HasPrefix(arg, "-memprofile") ||
				strings.HasPrefix(arg, "-outputdir") || strings.HasPrefix(arg, "-exec") ||
				strings.HasPrefix(arg, "-vettool") || strings.HasPrefix(arg, "-mod=") || strings.HasPrefix(arg, "-fuzz") {
				return false
			}
		}
		return true
	case "list", "version":
		return true
	case "env":
		for _, arg := range args[1:] {
			if arg == "-w" || arg == "-u" || strings.HasPrefix(arg, "-w=") || strings.HasPrefix(arg, "-u=") {
				return false
			}
		}
		return true
	case "build":
		hasWildcard := false
		for _, arg := range args[1:] {
			if strings.HasPrefix(arg, "-o") {
				return false
			}
			if strings.Contains(arg, "...") {
				hasWildcard = true
			}
		}
		return hasWildcard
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
