package rtk

import (
	"regexp"
	"strings"
)

// Test runners whose output is a summary, not a log.
var testCommandPatterns = mustPatternAll(
	`^(?:npm|pnpm|yarn|bun)\s+test\b`,
	`^cargo\s+test\b`,
	`^go\s+test\b`,
	`^pytest\b`,
	`^python\s+-m\s+pytest\b`,
	`^(?:pnpm\s+)?(?:npx\s+)?vitest\b`,
	`^(?:npx\s+)?jest\b`,
	`^mocha\b`,
	`^ava\b`,
	`^tap\b`,
)

var (
	testCargoStats    = regexp.MustCompile(`test result:\s*\w+\.\s*(\d+)\s*passed;\s*(\d+)\s*failed;`)
	testPassedWord    = regexp.MustCompile(`(?i)(\d+)\s*passed\b`)
	testPassWord      = regexp.MustCompile(`(?i)(\d+)\s*pass\b`)
	testNamedTests    = regexp.MustCompile(`(?i)tests?:\s*(\d+)\s*passed\b`)
	testSkippedWord   = regexp.MustCompile(`(?i)(\d+)\s*skipped\b`)
	testFailedWord    = regexp.MustCompile(`(?i)(\d+)\s*failed\b`)
	testOkLine        = regexp.MustCompile(`(?:\b(?:ok|PASS)\b|[✓✔])`)
	testFailLine      = regexp.MustCompile(`(?:\b(?:FAIL|fail)\b|[✗✕])`)
	testFailureStarts = []*regexp.Regexp{
		regexp.MustCompile(`^FAIL `),
		regexp.MustCompile(`^FAILED `),
		regexp.MustCompile(`^\s*\[FAIL\]\s`),
		regexp.MustCompile(`^\s*--- FAIL:`),
		regexp.MustCompile(`^\s*●\s+`),
		regexp.MustCompile(`^\s*✕\s+`),
		regexp.MustCompile(`(?m)test\s+\w+\s+\.\.\.\s*FAILED`),
		regexp.MustCompile(`thread\s+'[\w:]+'\s+panicked`),
	}
)

// A failure block is reported as its first line plus three detail lines.
const (
	testMaxFailures    = 5
	testFirstLineRunes = 70
	testDetailRunes    = 65
	testDetailLines    = 3
)

// aggregateTestOutput replaces a test log with pass/fail counts and the first
// failures. A green run collapses to three lines, which is the whole point.
func aggregateTestOutput(command, output string) (string, bool) {
	if !matchesAny(testCommandPatterns, normalizeCommand(command)) {
		return output, false
	}

	passed, failed, skipped, ok := testStats(output)
	if !ok {
		passed, failed, skipped = testCountLines(output)
	}
	failures := testFailures(output)
	if passed == 0 && failed == 0 && skipped == 0 && len(failures) == 0 {
		return output, false
	}

	var out strings.Builder
	out.WriteString("Test Results:\n")
	out.WriteString("   PASS: " + itoa(passed) + " passed\n")
	out.WriteString("   FAIL: " + itoa(failed) + " failed\n")
	if skipped > 0 {
		out.WriteString("   SKIP: " + itoa(skipped) + " skipped\n")
	}
	if len(failures) > 0 {
		out.WriteString("   Failures:\n")
		shown := failures
		if len(shown) > testMaxFailures {
			shown = shown[:testMaxFailures]
		}
		for _, block := range shown {
			out.WriteString(formatFailureBlock(block))
		}
		if len(failures) > testMaxFailures {
			out.WriteString("   ... and " + itoa(len(failures)-testMaxFailures) + " more failures\n")
		}
	}

	return strings.TrimRight(out.String(), "\n"), true
}

func testStats(output string) (passed, failed, skipped int, ok bool) {
	if match := testCargoStats.FindStringSubmatch(output); match != nil {
		parsed := parseNumbers(match[1], match[2])

		return parsed[0], parsed[1], 0, true
	}

	found := false
	if match := testNamedTests.FindStringSubmatch(output); match != nil {
		passed, found = parseNumbers(match[1])[0], true
	}
	if !found {
		for _, pattern := range []*regexp.Regexp{testPassedWord, testPassWord} {
			if match := pattern.FindStringSubmatch(output); match != nil {
				passed, found = parseNumbers(match[1])[0], true

				break
			}
		}
	}
	if match := testSkippedWord.FindStringSubmatch(output); match != nil {
		skipped, found = parseNumbers(match[1])[0], true
	}
	// A summary line of a runner that names its failures is the only place the
	// count lives once an outer tool has already compacted the log.
	if match := testFailedWord.FindStringSubmatch(output); match != nil {
		failed, found = parseNumbers(match[1])[0], true
	}

	return passed, failed, skipped, found
}

// testCountLines counts the markers a runner prints per test, which is all
// that is left when it prints no summary at all.
func testCountLines(output string) (passed, failed, skipped int) {
	for _, line := range linesOf(output) {
		switch {
		case testFailLine.MatchString(line):
			failed++
		case testOkLine.MatchString(line):
			passed++
		}
	}

	return passed, failed, skipped
}

// testFailures returns failure blocks: the start line plus the indented lines
// that follow it, which is where the assertion lives.
func testFailures(output string) []string {
	var (
		blocks  []string
		current []string
	)
	flush := func() {
		if len(current) > 0 {
			blocks = append(blocks, strings.Join(current, "\n"))
			current = nil
		}
	}

	for _, line := range linesOf(output) {
		if matchesAny(testFailureStarts, line) {
			flush()
			current = []string{line}

			continue
		}
		if len(current) > 0 {
			if strings.TrimSpace(line) == "" && len(current) > 1 {
				flush()

				continue
			}
			current = append(current, line)
		}
	}
	flush()

	return blocks
}

func formatFailureBlock(block string) string {
	lines := linesOf(block)
	out := "  " + clip(strings.TrimSpace(lines[0]), testFirstLineRunes) + "\n"
	for index, line := range lines {
		if index == 0 || index > testDetailLines {
			continue
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out += "     " + clip(trimmed, testDetailRunes) + "\n"
		}
	}
	if rest := len(lines) - 1 - testDetailLines; rest > 0 {
		out += "     ... (" + itoa(rest) + " more lines)\n"
	}

	return out
}

func parseNumbers(values ...string) []int {
	out := make([]int, 0, len(values))
	for _, value := range values {
		number := 0
		for _, digit := range value {
			if digit < '0' || digit > '9' {
				continue
			}
			number = number*10 + int(digit-'0')
		}
		out = append(out, number)
	}

	return out
}
