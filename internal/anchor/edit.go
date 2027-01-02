package anchor

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Replace removes the inclusive anchor range and writes text in its place.
// Empty text deletes the range; a trailing newline terminates the last written
// line rather than adding a blank one.
func (r *Registry) Replace(path, from, to, text string) (*Result, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	start, end, warnings, err := r.bounds(current, path, from, to)
	if err != nil {
		return nil, err
	}

	payload, err := parsePayload(text)
	if err != nil {
		return nil, err
	}
	payload, warnings = stripPayloadPrefixes(payload, warnings)

	if err := r.checkServed(current, path, start, end, len(payload.Lines) == 0); err != nil {
		return nil, err
	}

	return r.commit(current, path, start, end, payload, warnings)
}

// ReplaceMatch rewrites every occurrence of match inside the anchored range,
// leaving the rest of each line untouched.
func (r *Registry) ReplaceMatch(path, from, to, match, replacement string, allowEmbedded bool) (*Result, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	start, end, warnings, err := r.bounds(current, path, from, to)
	if err != nil {
		return nil, err
	}

	if err := validateMatch(match); err != nil {
		return nil, err
	}
	match = strings.TrimSuffix(match, "\n")
	lines := current.alloc.Lines()

	hits := 0
	var offenders []string
	for line := start; line <= end; line++ {
		found := countOccurrences(lines[line-1], match)
		hits += found
		if found > 0 && !allowEmbedded && !isIsolated(lines[line-1], match) {
			offenders = append(offenders, fmt.Sprintf("%d: %s", line, ClipDefault(lines[line-1])))
		}
	}

	if len(offenders) > 0 {
		return nil, &KindError{
			Code: "E_MATCH_NOT_ISOLATED",
			Message: fmt.Sprintf("match %q splits an identifier on %s. Nothing was written. Pass allowEmbeddedMatch: true when replacing inside an identifier is intended, otherwise widen the match to whole lines with edit.",
				match, pluralize(len(offenders), "line", "lines")),
		}
	}
	if hits == 0 {
		return nil, &KindError{
			Code: "E_SUBSTRING_NOT_FOUND",
			Message: fmt.Sprintf("match %q does not occur in the range (lines %d-%d). Nothing was written. Current range:\n%s",
				match, start, end, joinNewlines(current.alloc.Rows(start, min(end, start+MaxRangeStaleLines-1)))),
		}
	}

	if err := r.checkServed(current, path, start, end, false); err != nil {
		return nil, err
	}

	replacement = strings.TrimSuffix(replacement, "\n")
	updated := make([]string, 0, end-start+1)
	for line := start; line <= end; line++ {
		updated = append(updated, strings.ReplaceAll(lines[line-1], match, replacement))
	}

	payload := TextLines{Lines: updated, Ending: current.doc.Seps[end-1] != ""}

	return r.commit(current, path, start, end, payload, warnings)
}

// Insert writes text next to an anchored line without removing it.
func (r *Registry) Insert(path, anchor, direction, text string) (*Result, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	line, err := r.Resolve(current, anchor)
	if err != nil {
		return nil, withPath(err, path)
	}

	if direction != "before" && direction != "after" {
		return nil, protocolError("E_BAD_SHAPE", "direction must be \"before\" or \"after\", got %q.", direction)
	}
	// The same right to edit as an anchored range edit: the anchor line must have been shown
	// with the content it has now, or an anchor that moved after an external
	// edit would insert next to the wrong line.
	if err := r.checkServed(current, path, line, line, false); err != nil {
		return nil, err
	}

	payload, err := parsePayload(text)
	if err != nil {
		return nil, err
	}
	if len(payload.Lines) == 0 {
		payload = TextLines{Lines: []string{""}, Ending: true}
	}
	payload, warnings := stripPayloadPrefixes(payload, nil)

	lines := current.alloc.Lines()
	kept := lines[line-1]

	// The anchor row survives an insert, so the edit is expressed as a
	// replacement of that one line with itself plus the new rows.
	if direction == "after" {
		payload.Lines = append([]string{kept}, payload.Lines...)
	} else {
		payload.Lines = append(payload.Lines, kept)
	}

	return r.commit(current, path, line, line, payload, warnings)
}

// Undo restores the file to the state before its last anchored edit.
func (r *Registry) Undo(path string) (*Result, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if current.undo == nil {
		return nil, protocolError("E_UNDO_NONE", "No recorded change for %s in this session. Nothing was reverted.", path)
	}

	if current.doc.Render() != current.undo.after {
		return nil, protocolError("E_UNDO_STALE", "%s was modified after the edit, so undo would drop those changes. The undo record is kept. Do not edit the file to force the undo.", path)
	}

	before := current.undo.before
	restored := before.Render()
	if err := writeAtomic(path, restored, current); err != nil {
		return nil, err
	}

	added, removed := countDelta(current.doc.Lines, before.Lines)
	current.doc = before
	current.alloc = Allocate(before.Lines)
	current.served = map[string]string{}
	current.cached = ContentChecksum(restored)
	current.undo = nil

	return &Result{
		Path:    path,
		Added:   added,
		Removed: removed,
		Warnings: []string{
			fmt.Sprintf("Undone last change on %s. Call read for fresh anchors.", path),
		},
	}, nil
}

// Write row limits, the same shape the paging tools use: a default the model
// gets when it asks for no limit, and a ceiling no request can raise.
const (
	// DefaultWriteServeLines is the number of rows a write echoes back when the
	// caller asks for no limit. A file larger than this is served by read.
	DefaultWriteServeLines = 120

	// MaxWriteServeLines is the largest limit a write honours.
	MaxWriteServeLines = 400
)

// ServeLimit clamps a requested row limit for a write echo.
func ServeLimit(limit int) int {
	if limit <= 0 {
		return DefaultWriteServeLines
	}
	if limit > MaxWriteServeLines {
		return MaxWriteServeLines
	}

	return limit
}

// Write replaces whole file content. Anchors of the previous content die with
// it, which is why an edit of an existing file should use edit instead.
// limit caps how many written rows come back served; a non-positive value asks
// for the default.
func (r *Registry) Write(path, content string, limit int) (*Result, error) {
	if strings.IndexByte(content, 0) >= 0 {
		return nil, protocolError("E_BAD_SHAPE", "Content contains a NUL byte (U+0000); a text file cannot contain NUL, and writing it would break further reads and edits. Remove the NUL byte and retry.")
	}

	// A write that pastes back rows the model was shown buries anchors in the
	// file, where the next read then serves them as content. Refuse it and name
	// the line, which is the reference harness's write guard.
	if line, anchor, echoed := r.servedEcho(path, content); echoed {
		return nil, protocolError("E_WRITE_HASH_ECHO",
			"Refused write to %s: line %d carries the anchor %q served for this file. Write plain content, without the served row gutter, and retry.",
			path, line, anchor)
	}

	raw, info, statErr := ReadText(path)
	var previous *state
	if statErr == nil {
		previous = &state{modTime: info.ModTime(), size: info.Size()}
	}

	document := ParseDocument(content)

	if err := writeAtomic(path, document.Render(), previous); err != nil {
		return nil, err
	}

	added, removed := countDelta(ParseDocument(raw).Lines, document.Lines)
	if statErr != nil {
		added, removed = len(document.Lines), 0
	}

	// The anchors of the previous content die with it, undo included, so the
	// file starts over as a document nobody has read.
	r.mu.Lock()
	delete(r.files, path)
	r.mu.Unlock()

	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	served := ServeLimit(limit)
	rows := r.serveLocked(current, 1, min(len(document.Lines), served))
	r.mu.Unlock()
	if hidden := len(document.Lines) - served; hidden > 0 {
		rows = append(rows, fmt.Sprintf("[%d more lines were written; read the range you want to edit.]", hidden))
	}

	return &Result{Path: path, Added: added, Removed: removed, Rows: rows}, nil
}

// servedEcho reports the first line of content that carries an anchor this
// registry served for the file: a pasted row, not plain text.
func (r *Registry) servedEcho(path, content string) (int, string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	current, found := r.files[path]
	if !found || len(current.served) == 0 {
		return 0, "", false
	}

	for index, line := range strings.Split(content, "\n") {
		anchor, ok := AnchorOf(line)
		if !ok {
			continue
		}
		if _, shown := current.served[anchor]; shown {
			return index + 1, anchor, true
		}
	}

	return 0, "", false
}

// bounds resolves the two boundary anchors, in document order.
func (r *Registry) bounds(current *state, path, from, to string) (int, int, []string, error) {
	start, err := r.Resolve(current, from)
	if err != nil {
		return 0, 0, nil, withPath(err, path)
	}
	end, err := r.Resolve(current, to)
	if err != nil {
		return 0, 0, nil, withPath(err, path)
	}

	var warnings []string
	if start > end {
		start, end = end, start
		warnings = append(warnings, fmt.Sprintf("[H_RANGE_REVERSED] remove_from refers to a line after remove_to; lines %d-%d were replaced in document order.", start, end))
	}

	return start, end, warnings, nil
}

// checkServed enforces the right to edit: every line of the range must have
// been shown with the content it has now. A pure deletion is checked at its
// boundaries only, because its interior is what the model chose to drop.
func (r *Registry) checkServed(current *state, path string, start, end int, deletion bool) error {
	lines := current.alloc.Lines()
	anchors := current.alloc.Anchors()

	var mismatched []int
	for line := start; line <= end; line++ {
		anchor := anchors[line-1]
		want, shown := current.served[anchor]
		if !shown && deletion && line != start && line != end {
			continue
		}
		if !shown || want != LineChecksum(lines[line-1]) {
			mismatched = append(mismatched, line)
		}
	}

	if len(mismatched) == 0 {
		return nil
	}

	// The refusal shows the stale region and serves it, so a retry with those
	// anchors needs no read; stale lines beyond the window are named for a
	// read instead.
	first := mismatched[0]
	last := min(end, first+MaxRangeStaleLines-1)
	rows := r.serveLocked(current, first, last)

	trailing := 0
	for _, line := range mismatched {
		if line > last {
			trailing++
		}
	}
	advice := "Rows below are served now: retry with their anchors, no read needed."
	tail := ""
	if trailing > 0 {
		advice = "Rows below are served now; retry with their anchors for the shown lines."
		tail = fmt.Sprintf("\n\n%d stale line(s) beyond line %d are not shown; read that range for their fresh anchors.", trailing, last)
	}

	location := ""
	if path != "" {
		location = " in " + path
	}

	return &KindError{
		Code: "E_RANGE_STALE",
		Message: fmt.Sprintf("%s of the replaced range (lines %d-%d)%s was not served for this path or changed on disk. %s\n\n%s%s",
			staleCount(mismatched, end-start+1), start, end, location, advice, joinNewlines(rows), tail),
	}
}

// commit splices, writes, and re-serves the changed region.
func (r *Registry) commit(current *state, path string, start, end int, payload TextLines, warnings []string) (*Result, error) {
	before := &Document{
		BOM:   current.doc.BOM,
		Lines: append([]string(nil), current.doc.Lines...),
		Seps:  append([]Ending(nil), current.doc.Seps...),
	}

	if isNoop(current.doc, start, end, payload) {
		return &Result{
			Path:     path,
			Warnings: append(warnings, fmt.Sprintf("No changes made to %s. Classification: noop", path)),
		}, nil
	}

	apply(current.doc, start, end, payload)

	rendered := current.doc.Render()
	if err := writeAtomic(path, rendered, current); err != nil {
		current.doc.BOM = before.BOM
		current.doc.Lines = append([]string(nil), before.Lines...)
		current.doc.Seps = append([]Ending(nil), before.Seps...)
		return nil, err
	}

	added, removed := countDelta(before.Lines, current.doc.Lines)

	current.alloc = Allocate(current.doc.Lines)
	current.cached = ContentChecksum(rendered)
	current.undo = &undoEntry{before: before, after: rendered}

	first, _, last := changedRange(before.Lines, current.doc.Lines)
	diff := r.serveRegion(current, first, last)

	return &Result{
		Path:     path,
		Added:    added,
		Removed:  removed,
		Diff:     diff,
		Warnings: warnings,
	}, nil
}

// serveRegion serves the changed region plus a margin, so the model can edit
// what it just saw, and renders it as a diff.
func (r *Registry) serveRegion(current *state, first, last int) []string {
	lines := current.alloc.Lines()
	from := max(first-3, 1)
	to := min(last+3, len(lines))

	rows := make([]string, 0, to-from+1)
	for line := from; line <= to; line++ {
		anchor := current.alloc.Anchors()[line-1]
		current.served[anchor] = LineChecksum(lines[line-1])
		prefix := " "
		if line >= first && line <= last {
			prefix = "+"
		}
		rows = append(rows, prefix+Row(line, anchor, lines[line-1]))
	}

	if len(rows) > 40 {
		trimmed := make([]string, 0, 31)
		trimmed = append(trimmed, rows[:20]...)
		trimmed = append(trimmed, "...")
		trimmed = append(trimmed, rows[len(rows)-10:]...)
		rows = trimmed
	}

	return rows
}

// apply splices payload lines into the document, assigning terminators.
func apply(doc *Document, start, end int, payload TextLines) {
	dominant := doc.DominantEnding()

	replaced := make([]string, 0, len(payload.Lines))
	separators := make([]Ending, 0, len(payload.Lines))
	for index, line := range payload.Lines {
		replaced = append(replaced, line)
		switch {
		case index < len(payload.Lines)-1:
			separators = append(separators, dominant)
		case payload.Ending:
			separators = append(separators, dominant)
		default:
			separators = append(separators, doc.Seps[end-1])
		}
	}

	doc.Lines = append(doc.Lines[:start-1], append(replaced, doc.Lines[end:]...)...)
	doc.Seps = append(doc.Seps[:start-1], append(separators, doc.Seps[end:]...)...)
}

// isNoop reports a replacement that writes back exactly what is there.
func isNoop(doc *Document, start, end int, payload TextLines) bool {
	if len(payload.Lines) != end-start+1 {
		return false
	}
	for index, line := range payload.Lines {
		if doc.Lines[start-1+index] != line {
			return false
		}
	}

	return true
}

// countDelta reports how many lines appeared and disappeared.
func countDelta(before, after []string) (added, removed int) {
	first, lastBefore, lastAfter := changedRange(before, after)
	if first == 0 {
		return 0, 0
	}

	return lastAfter - first + 1, lastBefore - first + 1
}

// changedRange finds the smallest line span that differs between two versions.
func changedRange(before, after []string) (first, lastBefore, lastAfter int) {
	if len(before) == len(after) && strings.Join(before, "\n") == strings.Join(after, "\n") {
		return 0, 0, 0
	}

	shortest := min(len(before), len(after))
	for first < shortest && before[first] == after[first] {
		first++
	}

	lastBefore, lastAfter = len(before)-1, len(after)-1
	for lastBefore >= first && lastAfter >= first && before[lastBefore] == after[lastAfter] {
		lastBefore--
		lastAfter--
	}

	return first + 1, lastBefore + 1, max(first, lastAfter) + 1
}

// parsePayload reads edit text, rejecting NUL.
func parsePayload(text string) (TextLines, error) {
	if strings.IndexByte(text, 0) >= 0 {
		return TextLines{}, protocolError("E_BAD_SHAPE", "Content contains a NUL byte (U+0000); a text file cannot contain NUL, and writing it would break further reads and edits. Remove the NUL byte and retry.")
	}

	return ParseTextLines(text), nil
}

// stripPayloadPrefixes drops echoed anchor gutters from payload lines, which is
// how a model pastes back a row it was shown.
func stripPayloadPrefixes(payload TextLines, warnings []string) (TextLines, []string) {
	stripped := false
	lines := make([]string, len(payload.Lines))
	for index, line := range payload.Lines {
		if content, ok := RowContent(line); ok && content != "" {
			lines[index] = content
			stripped = true
			continue
		}
		lines[index] = line
	}

	if stripped {
		warnings = append(warnings, "[W_BARE_HASH_PREFIX] Stripped \"N:anchor|\" prefixes from the text.")
	}

	return TextLines{Lines: lines, Ending: payload.Ending}, warnings
}

// validateMatch enforces the shape of a match: one line, not empty.
func validateMatch(match string) error {
	if match == "" {
		return protocolError("E_BAD_SHAPE", "match must be a non-empty fragment to find inside the selected lines.")
	}
	if strings.Contains(strings.TrimSuffix(match, "\n"), "\n") {
		return protocolError("E_BAD_SHAPE", "match must stay within one line, but the value contains a line break. A trailing line break is accepted as the line's own terminator; a match that spans lines belongs to edit.")
	}
	if strings.Contains(match, "\r") {
		return protocolError("E_BAD_SHAPE", "match must stay within one line; carriage returns are not allowed.")
	}

	return nil
}

// countOccurrences counts non-overlapping hits of needle in line.
func countOccurrences(line, needle string) int {
	if needle == "" {
		return 0
	}

	return strings.Count(line, needle)
}

// isIsolated reports whether every occurrence of needle sits at a boundary
// where an identifier cannot continue. CJK letters count as prose, matching
// the reference rule, so a CJK neighbour does not make a match embedded.
func isIsolated(line, needle string) bool {
	for index := 0; index+len(needle) <= len(line); {
		at := strings.Index(line[index:], needle)
		if at < 0 {
			return true
		}
		start := index + at
		end := start + len(needle)

		if !atBoundary(line, start, end) {
			return false
		}
		index = end
	}

	return true
}

// atBoundary checks the characters on both edges of one occurrence: a match is
// embedded only when its own edge and the neighbour both continue an identifier.
func atBoundary(line string, start, end int) bool {
	if start > 0 && continuesIdentifier(runeAfter(line[start:])) && continuesIdentifier(runeBefore(line[:start])) {
		return false
	}
	if end < len(line) && continuesIdentifier(runeBefore(line[:end])) && continuesIdentifier(runeAfter(line[end:])) {
		return false
	}

	return true
}

// continuesIdentifier reports whether a rune can extend an identifier.
func continuesIdentifier(r rune) bool {
	if r == '$' || r == '_' {
		return true
	}
	if unicode.Is(unicode.Han, r) || unicode.Is(unicode.Hiragana, r) ||
		unicode.Is(unicode.Katakana, r) || unicode.Is(unicode.Hangul, r) {
		return false
	}

	return unicode.IsLetter(r) || unicode.IsDigit(r)
}

func runeBefore(s string) rune {
	r, _ := utf8.DecodeLastRuneInString(s)
	return r
}

func runeAfter(s string) rune {
	r, _ := utf8.DecodeRuneInString(s)
	return r
}

func withPath(err error, path string) error {
	if stale, ok := err.(*StaleError); ok {
		stale.Path = path
		return stale
	}

	return err
}

func staleCount(mismatched []int, length int) string {
	if len(mismatched) == 1 {
		return fmt.Sprintf("Line %d", mismatched[0])
	}

	return fmt.Sprintf("%d of %d line(s)", len(mismatched), length)
}

func pluralize(count int, one, many string) string {
	if count == 1 {
		return fmt.Sprintf("%d %s", count, one)
	}

	return fmt.Sprintf("%d %s", count, many)
}
