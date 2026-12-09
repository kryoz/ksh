package rtk

import (
	"regexp"
	"strings"
)

// searchHeader opens a file block of the grep tool; searchRow is one served
// row: a line number, the match/context separator, the anchor, its content.
var (
	searchHeader = regexp.MustCompile(`^=== (.+) ===$`)
	searchRow    = regexp.MustCompile(`^(\d+)([:\-])([a-z]{5}│)(.*)$`)
)

// Search budgets: ten rows per file, fifty files. A row is an edit anchor, so
// the anchor is kept whole and only its content is clipped.
const (
	searchMaxRowsPerFile = 10
	searchMaxFiles       = 50
	searchContentRunes   = 70
)

// groupSearchOutput trims a search result to its first rows per file. The
// rows it keeps stay byte-exact up to the content, so they stay editable.
func groupSearchOutput(output string) (string, bool) {
	lines := linesOf(output)
	blocks, files, matches := 0, 0, 0
	kept := make([]string, 0, len(lines))

	for _, line := range lines {
		if match := searchHeader.FindStringSubmatch(line); match != nil {
			if files >= searchMaxFiles {
				continue
			}
			files++
			blocks = 0
			kept = append(kept, line)

			continue
		}
		row := searchRow.FindStringSubmatch(line)
		if row == nil {
			if strings.TrimSpace(line) != "" {
				kept = append(kept, line)
			}

			continue
		}
		if files >= searchMaxFiles {
			continue
		}
		matches++
		if blocks >= searchMaxRowsPerFile {
			if blocks == searchMaxRowsPerFile {
				kept = append(kept, "  +more rows in this file (not listed)")
			}
			blocks++

			continue
		}
		blocks++
		kept = append(kept, row[1]+row[2]+row[3]+clip(row[4], searchContentRunes))
	}

	if files == 0 || len(kept) == len(lines) {
		return output, false
	}
	summary := itoa(matches) + " matches in " + itoa(files) + " files:"
	if files >= searchMaxFiles {
		summary += " (first " + itoa(searchMaxFiles) + " files)"
	}

	return summary + "\n" + strings.Join(kept, "\n"), true
}
