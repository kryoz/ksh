package rtk

import (
	"regexp"
	"strings"
)

// Build output is mostly progress noise: what matters is the error block and
// the warning count.
var buildCommandPatterns = mustPatternAll(
	`^cargo\s+(build|check)\b`,
	`^bun\s+build\b`,
	`^npm\s+run\s+build\b`,
	`^yarn\s+build\b`,
	`^pnpm\s+build\b`,
	`^(?:npx\s+)?tsc\b`,
	`^make\b`,
	`^cmake\b`,
	`^gradle\b`,
	`^mvn\b`,
	`^go\s+(build|install)\b`,
	`^python\s+setup\.py\s+build\b`,
	`^pip\s+install\b`,
)

var (
	buildNoisePattern = regexp.MustCompile(`^\s*(Compiling|Checking|Downloading|Downloaded|Fetching|Fetched|Updating|Updated|Building|Generated|Creating|Running)\b`)
	buildErrorPattern = regexp.MustCompile(`^(?:error\[|error:|\[ERROR\]|FAIL|#\s)`)
	// buildFileError is the `path:line:col: message` shape of go build, tsc
	// and mypy: a compiler that names a location has failed, and reading that
	// as a successful build is the one bug this technique may not have.
	buildFileError      = regexp.MustCompile(`^[\w./@+-]+:\d+(:\d+)?:\s`)
	buildWarningPattern = regexp.MustCompile(`^(?:warning:|\[WARNING\]|warn:)`)
)

// Limits of the build report: five errors of ten lines each is what a model
// needs to start fixing, the rest is a rebuild away.
const (
	buildMaxErrors    = 5
	buildMaxErrorLine = 10
)

// filterBuildOutput reduces a build log to its errors and a warning count.
func filterBuildOutput(command, output string) (string, bool) {
	if !matchesAny(buildCommandPatterns, normalizeCommand(command)) {
		return output, false
	}

	var (
		compiled int
		warnings int
		errors   [][]string
		current  []string
		blanks   int
	)
	flush := func() {
		if len(current) > 0 {
			errors = append(errors, current)
			current = nil
			blanks = 0
		}
	}

	for _, raw := range linesOf(output) {
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(line)

		switch {
		case buildNoisePattern.MatchString(line):
			flush()
			compiled++

			continue
		case trimmed == "":
			blanks++
			if len(current) > 3 && blanks >= 2 {
				flush()
			}

			continue
		case buildErrorPattern.MatchString(trimmed) || buildFileError.MatchString(trimmed):
			flush()
			current = []string{line}
			blanks = 0

			continue
		case buildWarningPattern.MatchString(trimmed):
			flush()
			warnings++

			continue
		}
		if len(current) > 0 {
			if len(current) < buildMaxErrorLine {
				current = append(current, "  "+trimmed)
			}

			continue
		}
		flush()
	}
	flush()

	if len(errors) == 0 && warnings == 0 {
		return "[OK] Build successful (" + itoa(compiled) + " units compiled)", true
	}

	var out strings.Builder
	if len(errors) > 0 {
		shown := errors
		if len(shown) > buildMaxErrors {
			shown = shown[:buildMaxErrors]
		}
		out.WriteString("[ERROR] " + itoa(len(errors)) + " error(s):\n")
		for _, block := range shown {
			body := block
			if len(body) > buildMaxErrorLine {
				body = append(append([]string{}, body[:buildMaxErrorLine]...), "  ...")
			}
			out.WriteString(strings.Join(body, "\n") + "\n")
		}
		if len(errors) > buildMaxErrors {
			out.WriteString("... and " + itoa(len(errors)-buildMaxErrors) + " more errors\n")
		}
	}
	if warnings > 0 {
		if len(errors) > 0 {
			out.WriteString("\n")
		}
		out.WriteString("[WARN] " + itoa(warnings) + " warning(s)\n")
	}

	return strings.TrimRight(out.String(), "\n"), true
}

func matchesAny(patterns []*regexp.Regexp, text string) bool {
	for _, pattern := range patterns {
		if pattern.MatchString(text) {
			return true
		}
	}

	return false
}

func mustPatternAll(patterns ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(patterns))
	for _, pattern := range patterns {
		out = append(out, regexp.MustCompile(pattern))
	}

	return out
}
