package rtk

import (
	"regexp"
	"sort"
	"strings"
)

// Linters whose output is a list of findings, aggregated by rule and file.
var linterCommandPatterns = mustPatternAll(
	`^(?:pnpm\s+)?(?:npx\s+)?eslint\b`,
	`^(?:pnpm\s+)?(?:npx\s+)?prettier\b`,
	`^ruff\b`,
	`^pylint\b`,
	`^mypy\b`,
	`^flake8\b`,
	`^black\b`,
	`^cargo\s+clippy\b`,
	`^golangci-lint\b`,
)

var (
	// linterFinding is the `path:line:col: message` shape most linters print.
	linterFinding = regexp.MustCompile(`^(.+?):(\d+):(\d+):\s*(.+)$`)
	// linterRustFinding is the clippy shape: `error: msg at file:line:col`.
	linterRustFinding = regexp.MustCompile(`^(error|warning):\s*(.+?)\s+at\s+(.+):(\d+):(\d+)$`)
	linterRuleBracket = regexp.MustCompile(`\[(.+?)\]\s*$`)
	linterRuleParen   = regexp.MustCompile(`\(([\w-]+)\)\s*$`)
	// linterFailure marks a run that did not lint: an unparseable output of a
	// failed run must never read as "no issues found".
	linterFailure = regexp.MustCompile(`(?i)(level=error|error running|failed to|panic:|exit status \d+|cannot find|no such file)`)
)

// Aggregation budgets: the ten rules and ten files that cost the most.
const (
	linterTopRules  = 10
	linterTopFiles  = 10
	linterPathRunes = 40
)

type linterFindingRow struct {
	file    string
	message string
	rule    string
	isError bool
}

// aggregateLinterOutput replaces a lint log with counts and the top rules.
func aggregateLinterOutput(command, output string) (string, bool) {
	normalized := normalizeCommand(command)
	if !matchesAny(linterCommandPatterns, normalized) {
		return output, false
	}

	findings := parseLinterFindings(output)
	if len(findings) == 0 {
		if linterFailure.MatchString(output) || strings.TrimSpace(output) == "" {
			return output, false
		}

		return "[OK] " + linterName(normalized) + ": No issues found", true
	}

	var errors, warnings int
	files := map[string]int{}
	rules := map[string]int{}
	for _, finding := range findings {
		if finding.isError {
			errors++
		} else {
			warnings++
		}
		files[finding.file]++
		if finding.rule != "" {
			rules[finding.rule]++
		}
	}

	var out strings.Builder
	out.WriteString(linterName(normalized) + ": " + itoa(errors) + " errors, " +
		itoa(warnings) + " warnings in " + itoa(len(files)) + " files\n")
	out.WriteString(strings.Repeat("=", 34) + "\n")
	out.WriteString("Top rules:\n")
	for _, entry := range topCounted(rules, linterTopRules) {
		out.WriteString("  " + entry.name + " (" + itoa(entry.count) + "x)\n")
	}
	out.WriteString("Top files:\n")
	for _, entry := range topCounted(files, linterTopFiles) {
		out.WriteString("  " + compactPath(entry.name, linterPathRunes) + " (" + itoa(entry.count) + ")\n")
	}

	return strings.TrimRight(out.String(), "\n"), true
}

func parseLinterFindings(output string) []linterFindingRow {
	var out []linterFindingRow
	for _, line := range linesOf(output) {
		trimmed := strings.TrimSpace(line)
		if match := linterFinding.FindStringSubmatch(trimmed); match != nil {
			out = append(out, newFinding(match[1], match[4]))

			continue
		}
		if match := linterRustFinding.FindStringSubmatch(trimmed); match != nil {
			out = append(out, linterFindingRow{
				file:    match[3],
				message: match[2],
				rule:    ruleOf(match[2]),
				isError: match[1] == "error",
			})
		}
	}

	return out
}

func newFinding(file, message string) linterFindingRow {
	return linterFindingRow{
		file:    file,
		message: message,
		rule:    ruleOf(message),
		isError: strings.Contains(strings.ToLower(message), "error"),
	}
}

// ruleOf extracts the rule id a linter prints at the end of a message, in
// brackets (eslint, mypy) or parentheses (golangci-lint).
func ruleOf(message string) string {
	if match := linterRuleBracket.FindStringSubmatch(message); match != nil {
		return match[1]
	}
	if match := linterRuleParen.FindStringSubmatch(message); match != nil {
		return match[1]
	}

	return ""
}

type counted struct {
	name  string
	count int
}

// topCounted ranks names by count, name order breaking a tie, so the report
// is stable for the same input.
func topCounted(counts map[string]int, limit int) []counted {
	ranked := make([]counted, 0, len(counts))
	for name, count := range counts {
		ranked = append(ranked, counted{name: name, count: count})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].count != ranked[j].count {
			return ranked[i].count > ranked[j].count
		}

		return ranked[i].name < ranked[j].name
	})
	if len(ranked) > limit {
		ranked = ranked[:limit]
	}

	return ranked
}

func linterName(normalized string) string {
	for _, name := range []string{"golangci-lint", "eslint", "prettier", "ruff", "pylint", "mypy", "flake8", "black", "clippy"} {
		if strings.Contains(normalized, name) {
			return name
		}
	}

	return "linter"
}
