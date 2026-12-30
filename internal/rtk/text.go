package rtk

import (
	"regexp"
	"strings"
)

// envPrefixPattern strips leading NAME=value assignments from a command line,
// which is how command detection sees the program that actually runs.
var envPrefixPattern = regexp.MustCompile(`^(?:[A-Za-z_][A-Za-z0-9_]*=(?:"[^"]*"|'[^']*'|[^\s]+)\s+)*`)

// chainOperators split a compound command; detection looks at the first segment.
var chainOperators = []string{"&&", "||", ";", "|"}

// normalizeCommand is the lowercase first segment of a command: no env
// prefix, no chain tail. Technique gates match against it.
func normalizeCommand(command string) string {
	for _, line := range strings.Split(command, "\n") {
		if text := strings.TrimSpace(line); text != "" {
			command = text

			break
		}
	}
	command = envPrefixPattern.ReplaceAllString(command, "")

	earliest := len(command)
	for _, operator := range chainOperators {
		if at := strings.Index(command, operator); at >= 0 && at < earliest {
			earliest = at
		}
	}

	return strings.ToLower(strings.TrimSpace(command[:earliest]))
}

// clip shortens text to n runes, marking the cut.
func clip(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}
	if n <= 3 {
		return "..."
	}

	return string(runes[:n-3]) + "..."
}

// compactPath shortens a path from the left so it fits n runes, keeping the
// tail, which is the part that names the file.
func compactPath(path string, n int) string {
	if len(path) <= n {
		return path
	}
	parts := strings.Split(path, "/")

	for len(parts) > 1 {
		joined := "..." + "/" + strings.Join(parts[1:], "/")
		if len(joined) <= n {
			return joined
		}
		parts = parts[1:]
	}

	return clip(path, n)
}

// linesOf splits text into lines, keeping the trailing empty line a trailing
// newline implies.
func linesOf(text string) []string {
	return strings.Split(text, "\n")
}

// trimTrailingNewline drops one trailing newline, so a technique can rebuild
// the body and add it back exactly once.
func trimTrailingNewline(text string) string {
	return strings.TrimSuffix(text, "\n")
}
