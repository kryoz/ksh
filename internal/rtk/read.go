package rtk

import (
	"regexp"
	"strings"
)

// anchoredRow is one served row of the read tool: the line number, its
// separator, a five-letter anchor, the separator, the line. The number and the
// anchor are an edit address, so they are indivisible.
var anchoredRow = regexp.MustCompile(`^(\d+:)?([a-z]{5})(│)(.*)$`)

// readNote is the paging and status line the read tool appends. It is
// informational, never an anchor, and never counted as body.
var readNote = regexp.MustCompile(`^\[.+\]\s*$`)

const (
	// readExactLines is the size below which a read stays exact: a short file
	// is cheap to keep whole, and it is the one a model edits from memory.
	readExactLines = 80
	// readSampleLines bounds the detection to the head of the output.
	readSampleLines = 200
	// anchorTruncateMarker replaces the anchored rows a budget cannot hold.
	anchorTruncateMarker = "[rtk: anchored read lines omitted to keep every anchor complete]"
)

// anchoredRead is a read output split into its head, its anchored body and
// its tail. The body is the only part compaction may touch, and only as a
// set of whole rows.
type anchoredRead struct {
	prefix   []string
	anchors  []string
	contents []string
	suffix   []string
}

// detectAnchoredRead recognises the anchored shape. Detection is a ratio, not
// a yes on the first line, so a log that quotes one anchor-like line is not
// mistaken for a file read.
func detectAnchoredRead(text string) (anchoredRead, bool) {
	lines := linesOf(text)
	sample := lines
	if len(sample) > readSampleLines {
		sample = sample[:readSampleLines]
	}

	matched, relevant := 0, 0
	for _, line := range sample {
		if row := anchoredRow.FindStringSubmatch(line); row != nil {
			matched++

			continue
		}
		if strings.TrimSpace(line) == "" || readNote.MatchString(line) {
			continue
		}
		relevant++
	}
	denominator := relevant + matched
	if matched < 2 || denominator == 0 || float64(matched)/float64(denominator) < 0.5 {
		return anchoredRead{}, false
	}

	var (
		out     anchoredRead
		started bool
	)
	for _, line := range lines {
		row := anchoredRow.FindStringSubmatch(line)
		switch {
		case row != nil:
			started = true
			out.anchors = append(out.anchors, row[1]+row[2]+row[3])
			out.contents = append(out.contents, row[4])
		case started:
			out.suffix = append(out.suffix, line)
		default:
			out.prefix = append(out.prefix, line)
		}
	}

	return out, true
}

// render rejoins the parts of an anchored read into served rows.
func (a anchoredRead) render() string {
	rows := make([]string, 0, len(a.anchors))
	for index := range a.anchors {
		rows = append(rows, a.anchors[index]+a.contents[index])
	}
	parts := make([]string, 0, len(a.prefix)+len(rows)+len(a.suffix))
	parts = append(parts, a.prefix...)
	parts = append(parts, rows...)
	parts = append(parts, a.suffix...)

	return strings.Join(parts, "\n")
}

// filterAnchoredContents runs a content filter over the body and maps the
// result back onto the anchors it came from. A line the filter rewrote keeps
// the anchor of the line it stands for; a line it invented stays unanchored,
// which is the honest reading: it is not a line of the file.
func filterAnchoredContents(a anchoredRead, filtered string) anchoredRead {
	transformed := linesOf(trimTrailingNewline(filtered))
	out := anchoredRead{prefix: a.prefix, suffix: a.suffix}
	cursor := 0

	for _, line := range transformed {
		if cursor < len(a.contents) && line == a.contents[cursor] {
			out.anchors = append(out.anchors, a.anchors[cursor])
			out.contents = append(out.contents, line)
			cursor++

			continue
		}
		out.anchors = append(out.anchors, "")
		out.contents = append(out.contents, line)
	}

	return out
}

// truncateAnchored keeps whole rows only, and stops with a marker instead of
// cutting through an anchor. A half anchor is a broken edit address.
func truncateAnchored(a anchoredRead, maxChars int) anchoredRead {
	overhead := runeLen(strings.Join(a.prefix, "\n")) + runeLen(strings.Join(a.suffix, "\n"))
	budget := maxChars - overhead
	if budget < 1 {
		budget = 1
	}

	out := anchoredRead{prefix: a.prefix, suffix: a.suffix}
	used := 0
	for index := range a.anchors {
		row := a.anchors[index] + a.contents[index]
		size := runeLen(row) + 1
		if used+size > budget {
			out.anchors = append(out.anchors, "")
			out.contents = append(out.contents, anchorTruncateMarker)

			break
		}
		used += size
		out.anchors = append(out.anchors, a.anchors[index])
		out.contents = append(out.contents, a.contents[index])
	}

	return out
}

func runeLen(text string) int {
	return len([]rune(text))
}
