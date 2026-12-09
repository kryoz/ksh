package rtk

import "strings"

// hardTruncate enforces a character budget on the final output. It cuts on a
// character bound and marks the cut, so a reader sees the text stopped, not
// the text broken.
func hardTruncate(text string, maxChars int) string {
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	if maxChars < 3 {
		return "..."
	}

	return string(runes[:maxChars-3]) + "..."
}

// smartTruncate keeps the lines that carry structure - imports, signatures,
// braces - and fills the rest of the budget from the top. It is lossy, so it
// is off by default and only ever runs on read output.
func smartTruncate(text string, maxLines int) string {
	lines := linesOf(text)
	if len(lines) <= maxLines {
		return text
	}

	var (
		kept    []string
		omitted int
	)
	for _, line := range lines {
		if len(kept) >= maxLines-1 {
			omitted += len(lines) - len(kept)

			break
		}
		if structuralLine(line) || len(kept) < maxLines/2 {
			if omitted > 0 {
				kept = append(kept, "    // ... "+itoa(omitted)+" lines omitted")
				omitted = 0
			}
			kept = append(kept, line)

			continue
		}
		omitted++
	}
	if omitted == 0 {
		omitted = len(lines) - len(kept)
	}

	out := strings.Join(kept, "\n")
	if omitted > 0 {
		out += "\n// ... " + itoa(omitted) + " more lines (total: " + itoa(len(lines)) + ")"
	}

	return out
}

// structuralLine is a line worth keeping when the file has to be cut: it says
// what the file is made of without saying what it does.
func structuralLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	if trimmed == "{" || trimmed == "}" || trimmed == "};" ||
		strings.HasPrefix(trimmed, "pub ") || strings.HasPrefix(trimmed, "export ") {
		return true
	}

	return importPattern.MatchString(trimmed) || signaturePattern.MatchString(trimmed)
}
