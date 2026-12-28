package tui

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/charmbracelet/x/ansi"
)

// Output budgets of pi's tool cards: the collapsed card shows a few lines of
const (
	previewLinesCollapsed = 4
	previewLinesError     = 16
	todoListRows          = 16
	// todoReportRows bounds the child report a run op returns, shown under the
	// checklist of the card.
	todoReportRows     = 12
	diffLinesCollapsed = 16
	diffLinesExpanded  = 40
	argsSummaryRunes   = 100
	groupNoteRunes     = 60
	// streamLinesCollapsed is how many rows of a payload a card follows while
	// the model writes it: the tail, the way pi keeps a streaming write in view.
	streamLinesCollapsed = 12
	// streamingLabel is the footer fact of a card whose arguments are arriving.
	streamingLabel = "streaming"
)

// Status tags the todo summary appends to a checklist row: the marker holds
// the checkbox, the tag tells pending from the two open states.
const (
	todoTagActive  = "in progress"
	todoTagDropped = "dropped"
)

// codeIndent shifts a fenced block out of the prose, the way pi pads a code
// body under its caption.
const codeIndent = "  "

// blockKind selects the renderer of a transcript block.
type blockKind uint8

const (
	blockUser blockKind = iota
	blockText
	blockThinking
	blockTool
	blockMeta
	blockRaw
	blockToolGroup
	// blockAdvisor is an advisor note restored from the session: it was
	// stored as a user message, but it is not the reader's prompt.
	blockAdvisor
)

// toolState is the lifecycle of one tool call.
type toolState uint8

const (
	toolRunning toolState = iota
	toolDone
	toolError
	// toolCancelled is a call the model wrote and never ran: the run ended
	// while its arguments were still arriving.
	toolCancelled
)

// toolCall is one invocation of a tool: the call, its streaming progress and
// its settled result. The result text is kept raw and interpreted at render
// time, the way pi's renderers read the tool output.
type toolCall struct {
	id   string
	name string
	args json.RawMessage
	// partial is the argument text of a call the model is still writing: a
	// prefix of a JSON object, kept exactly as it arrived.
	partial string
	// streaming marks the arguments as unfinished: the card is open while the
	// model writes it, the way pi draws a call from its first fragment.
	streaming bool
	state     toolState
	content   string
	progress  string
	// expanded is the card opened whole by ctrl+x: the capped preview gives way
	// to the result the call stored.
	expanded bool
	started  time.Time
	ended    time.Time
}

// block is one entry of the transcript. Text is stored raw: styles are applied
// when the transcript is rendered, so the same blocks serve the TUI, the line
// mode and the tests.
type block struct {
	kind    blockKind
	text    string
	open    bool // thinking: the body is shown
	live    bool // thinking: still streaming
	tool    toolCall
	tools   []toolCall // blockToolGroup: the run of calls the block folds
	started time.Time
	ended   time.Time
}

// renderBlocks lays the transcript out as viewport text. A width below one
// disables word wrapping, which is what the line mode and the tests use.
func renderBlocks(blocks []block, width int, styled bool, phase int) string {
	s := skin{styled: styled, phase: phase}
	parts := make([]string, 0, len(blocks))

	for _, entry := range blocks {
		rendered := renderBlock(entry, s, width)
		if strings.TrimSpace(rendered) == "" {
			continue
		}
		parts = append(parts, rendered)
	}

	return strings.Join(parts, "\n\n")
}

// renderBlock is one transcript block as viewport text, wrapped to width. A
// width below one disables word wrapping, which is what the line mode and the
// tests use.
func renderBlock(entry block, s skin, width int) string {
	var rendered string
	switch entry.kind {
	case blockUser:
		rendered = s.userBlock(entry.text)
	case blockText:
		rendered = s.markdown(entry.text)
	case blockThinking:
		rendered = s.thinkingBlock(entry)
	case blockTool:
		rendered = s.toolBlock(entry.tool)
	case blockToolGroup:
		rendered = s.toolGroupBlock(entry.tools)
	case blockMeta:
		rendered = s.metaBlock(entry.text)
	case blockRaw:
		rendered = entry.text
	case blockAdvisor:
		rendered = s.advisorBlock(entry.text)
	}
	if width > 0 {
		rendered = ansi.Wordwrap(rendered, width, "")
	}

	// A block ends at its last text row: a tool that streamed a trailing
	// newline would otherwise widen the gap renderBlocks leaves, so the row
	// before a thinking head is the blank line and not two of them.
	return strings.TrimRight(rendered, "\n")
}

// blockGapRows is the blank line renderBlocks leaves between two blocks.
const blockGapRows = 1

// promptRows is the transcript row each user prompt starts at, the anchors
// alt+pageUp and alt+pageDown jump between. It walks the blocks exactly as
// renderBlocks lays them out, so a row it names is the row the window shows.
func promptRows(blocks []block, width int) []int {
	s := skin{styled: true}
	rows := make([]int, 0, len(blocks))
	row := 0

	for _, entry := range blocks {
		rendered := renderBlock(entry, s, width)
		if strings.TrimSpace(rendered) == "" {
			continue
		}
		if entry.kind == blockUser {
			rows = append(rows, row)
		}
		row += strings.Count(rendered, "\n") + 1 + blockGapRows
	}

	return rows
}

// blockRows is how many terminal lines one block takes once laid out at width,
// counted the way renderBlocks lays it out.
func blockRows(entry block, width int) int {
	return strings.Count(renderBlock(entry, skin{}, width), "\n") + 1
}

// userBlock is the prompt line: the composer cursor, then the text as typed.
func (s skin) userBlock(text string) string {
	return s.accent(glyphUser) + " " + text
}

// advisorBlock is a restored advisor note: muted, like a meta line, but
// named advisor[severity] so it does not read as the reader's prompt.
func (s skin) advisorBlock(text string) string {
	return s.muted(glyphArrow + " " + text)
}

// metaBlock is a harness note: the report summary, a model change, a warning.
func (s skin) metaBlock(text string) string {
	return s.muted(glyphArrow + " " + text)
}

// thinkingBlock is a reasoning block: a head line that always shows, the body
// only when the block is open.
func (s skin) thinkingBlock(entry block) string {
	head := s.muted(glyphThinking + " ")
	switch {
	case entry.live:
		elapsed := formatElapsed(time.Since(entry.started))
		head = s.thinkingStar(s.phase) + " " + s.shimmer("Thinking"+glyphEllipsis, s.phase)
		if elapsed != "" {
			head += s.dim(sepDot + elapsed)
		}
		head += s.dim(sepDot + thinkingKeyHelp + " to expand")
	default:
		head += s.muted("Thought")
		if elapsed := formatElapsed(entry.ended.Sub(entry.started)); elapsed != "" {
			head += s.dim(sepDot + elapsed)
		}
		if entry.open {
			head += s.dim(sepDot + thinkingKeyHelp + " to collapse")
		} else {
			head += s.dim(sepDot + thinkingKeyHelp + " to expand")
		}
	}

	if !entry.open {
		return head
	}
	body := indent(strings.TrimRight(entry.text, "\n"), "  ")
	return head + "\n" + s.thinking(body)
}

// toolBlock is one tool card: a status header, then the result summary and a
// capped preview of the output.
func (s skin) toolBlock(tool toolCall) string {
	head := s.toolHead(tool)
	body := s.toolBody(tool)
	if body == "" {
		return head
	}
	return head + "\n" + body
}

// toolHead is the one-line header of a card: the state chip, the tool name, its
// arguments and the trailing facts of the call.
func (s skin) toolHead(tool toolCall) string {
	head := s.toolGlyph(tool) + " " + s.bold(tool.name)
	if summary := toolSummary(tool); summary != "" {
		if tool.name == "bash" {
			// A shell run reads as a command line, the way oh-my-pi shows it.
			head += " " + s.dim("$") + " " + s.accent(summary)
		} else {
			head += " " + s.accent(summary)
		}
	}
	if meta := s.toolMeta(tool); meta != "" {
		head += s.dim(sepDot + meta)
	}
	return head
}

// toolGroupBlock folds a run of consecutive calls of one groupable tool into one
// block, the way pi shows a run of reads: a single call keeps the card header, a
// run gets a counted head over a tree of one row per call. The output of a
// grouped call stays out of the transcript; only a failure adds its note.
func (s skin) toolGroupBlock(tools []toolCall) string {
	if len(tools) == 0 {
		return ""
	}
	if len(tools) == 1 {
		return s.toolHead(tools[0])
	}

	name := tools[0].name
	head := s.muted(glyphBullet+" ") + s.bold(name) + s.dim(fmt.Sprintf(" (%d)", len(tools)))
	rows := make([]string, 0, len(tools))
	for index, tool := range tools {
		connector := glyphFork
		if index == len(tools)-1 {
			connector = glyphBranch
		}
		row := s.dim(connector + " ")
		if tool.state != toolDone {
			row += s.statusGlyph(tool.state) + " "
		}
		row += s.accent(clipped(toolSummary(tool), argsSummaryRunes))
		if note := s.groupRowNote(tool); note != "" {
			row += " " + note
		}
		rows = append(rows, row)
	}
	return head + "\n" + strings.Join(rows, "\n")
}

// groupRowNote is the trailing fact of a group row: the first line of a failed
// call's output, so a failure stays readable in the folded form.
func (s skin) groupRowNote(tool toolCall) string {
	if tool.state != toolError {
		return ""
	}
	line := strings.TrimSpace(firstLine(tool.content, groupNoteRunes))
	if line == "" {
		return ""
	}
	return s.failure("(" + line + ")")
}

// toolGlyph is the state chip of a card: the spinner while the model writes it
// or the tool runs, a status glyph once it settled.
func (s skin) toolGlyph(tool toolCall) string {
	if tool.streaming {
		return s.spinner(s.phase)
	}
	return s.statusGlyph(tool.state)
}

// toolMeta is the trailing facts of a header: elapsed time while the tool runs,
// the line delta once it settled.
func (s skin) toolMeta(tool toolCall) string {
	switch tool.state {
	case toolRunning:
		parts := make([]string, 0, 2)
		if elapsed := formatElapsed(time.Since(tool.started)); elapsed != "" {
			parts = append(parts, elapsed)
		}
		args, _ := toolArgs(tool)
		if size := payloadSize(tool.name, args); size != "" {
			parts = append(parts, size)
		}
		if tool.streaming {
			parts = append(parts, streamingLabel)
		}
		return strings.Join(parts, sepDot)
	default:
	}

	if added, removed, ok := editCounts(tool.content); ok {
		var parts []string
		if added > 0 {
			parts = append(parts, s.paint(colorStyle(colorDiffAdded), fmt.Sprintf("+%d", added)))
		}
		if removed > 0 {
			parts = append(parts, s.paint(colorStyle(colorDiffRemoved), fmt.Sprintf("-%d", removed)))
		}
		return strings.Join(parts, "/")
	}

	return ""
}

// resultSummary is the one-line outcome of a settled call.
func resultSummary(tool toolCall) string {
	if tool.state == toolError {
		if tool.name == "bash" {
			return "command failed"
		}
		return "failed"
	}

	lines := len(contentLines(tool.content))
	return fmt.Sprintf("%d %s returned", lines, pluralize(lines, "line"))
}

// streamingBody is the body of a call the model is still writing: the tail of
// the payload it carries, numbered the way a served row is. A long write shows
// its text arriving in the transcript, the way pi follows a streaming file.
func (s skin) streamingBody(tool toolCall) string {
	args, _ := toolArgs(tool)
	lines := contentLines(streamingPayload(tool.name, args))
	if len(lines) == 0 {
		return ""
	}

	start := 0
	if len(lines) > streamLinesCollapsed {
		start = len(lines) - streamLinesCollapsed
	}
	shown := lines[start:]
	gutter := max(3, len(strconv.Itoa(len(lines))))

	rows := make([]string, 0, len(shown)+1)
	if start > 0 {
		rows = append(rows, s.dim(fmt.Sprintf("%s %d earlier %s", glyphEllipsis, start, pluralize(start, "line"))))
	}
	for index, line := range shown {
		number := fmt.Sprintf("%*d%s", gutter, start+index+1, rowSep)
		rows = append(rows, s.dim(number)+s.paint(colorStyle(colorCodeBlock), line))
	}

	return strings.Join(rows, "\n")
}

// toolBody is the settled result of a call: a one-line summary plus a capped
// preview, in the colors of the outcome.
func (s skin) toolBody(tool toolCall) string {
	if tool.streaming {
		return s.streamingBody(tool)
	}

	if tool.state == toolRunning {
		if tool.progress == "" {
			return ""
		}
		return s.muted(glyphArrow + " " + tool.progress)
	}

	lines := contentLines(tool.content)
	if len(lines) == 0 {
		if tool.state == toolError {
			return s.failure(glyphArrow + " " + "failed")
		}
		return s.dim(glyphArrow + " " + "(no output)")
	}

	if isEditTool(tool.name) {
		prose, diff := splitEditContent(lines)
		var out []string
		if tool.state == toolError {
			out = append(out, s.failure(glyphArrow+" "+prose))
		}
		out = append(out, s.diffLines(diff, tool.state == toolError, tool.expanded)...)
		return strings.Join(out, "\n")
	}

	if tool.name == "todo" {
		// A result nothing in the todo summary parses falls back to the
		// generic preview below.
		if body := s.todoBody(lines); body != "" {
			return body
		}
	}

	summary := s.muted(glyphArrow + " " + resultSummary(tool))
	previewLimit := previewLinesCollapsed
	if tool.state == toolError {
		previewLimit = previewLinesError
	}
	if tool.expanded {
		previewLimit = len(lines)
	}

	shown := lines
	hidden := 0
	if len(lines) > previewLimit {
		shown, hidden = lines[:previewLimit], len(lines)-previewLimit
	}

	out := []string{summary}
	width := numberWidth(shown)
	for _, line := range shown {
		if tool.state == toolError {
			out = append(out, s.paintRow(line, width, colorError))
			continue
		}
		out = append(out, s.paintRow(line, width, colorMuted))
	}
	if hidden > 0 {
		out = append(out, s.dim(fmt.Sprintf("%s %d more %s", glyphEllipsis, hidden, pluralize(hidden, "line"))))
	}
	return strings.Join(out, "\n")
}

// todoBody renders the settled result of a todo call as the checklist it is:
// phase titles, one row per task with its status marker, the progress line,
// and, under the plan, the report a run op brought back.
// The "Remaining items" head is dropped: the checklist carries the same list.
// Rows the summary format does not define (an empty state, a save note) stay
// as quiet text; a content nothing parses returns empty, and the card falls
// back to the generic preview.
func (s skin) todoBody(lines []string) string {
	plan, report := splitTodoPlan(lines)
	var out []string
	items, overall := 0, false
	inRemaining := false
	for _, line := range plan {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "Errors: "):
			inRemaining = false
			out = append(out, s.failure(trimmed))
		case strings.HasPrefix(trimmed, "Overall:"):
			overall = true
			inRemaining = false
			out = append(out, s.dim(trimmed))
		case strings.HasPrefix(trimmed, "Remaining items"):
			// The checklist below lists the same tasks.
			inRemaining = true
		case inRemaining:
		default:
			inRemaining = false
			if marker, content, tag, ok := parseTodoRow(line); ok {
				out = append(out, s.todoRow(marker, content, tag))
				items++

				continue
			}
			if strings.HasSuffix(trimmed, ":") {
				out = append(out, s.accent(strings.TrimSuffix(trimmed, ":")))

				continue
			}
			out = append(out, s.dim(trimmed))
		}
	}
	if items == 0 && !overall {
		return ""
	}
	if len(out) > todoListRows {
		hidden := len(out) - todoListRows
		out = append(out[:todoListRows], s.dim(fmt.Sprintf("%s %d more", glyphEllipsis, hidden)))
	}
	out = append(out, s.todoReport(report)...)

	return strings.Join(out, "\n")
}

// todoReport is the report a run op returns, shown under the plan: it gets its
// own row budget, so a long report cannot push the checklist out of the card.
func (s skin) todoReport(lines []string) []string {
	if len(lines) == 0 {
		return nil
	}

	shown, hidden := lines, 0
	if len(lines) > todoReportRows {
		shown, hidden = lines[:todoReportRows], len(lines)-todoReportRows
	}
	out := make([]string, 0, len(shown)+1)
	out = append(out, shown...)
	if hidden > 0 {
		out = append(out, s.dim(fmt.Sprintf("%s %d more %s", glyphEllipsis, hidden, pluralize(hidden, "line"))))
	}

	return out
}

// splitTodoPlan cuts a todo result at the blank line that separates the plan
// from a child report: the rows after it are the report, not the plan.
func splitTodoPlan(lines []string) (plan, report []string) {
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			return lines[:i], trimBlankLines(lines[i+1:])
		}
	}

	return lines, nil
}

// trimBlankLines drops the empty rows around a block of text.
func trimBlankLines(lines []string) []string {
	for len(lines) > 0 && strings.TrimSpace(lines[0]) == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}

	return lines
}

// todoRow paints one checklist row: the status marker carries the state, the
// text carries only what the state does not already say.
func (s skin) todoRow(marker, content, tag string) string {
	switch {
	case marker == "X":
		return s.success("[x]") + " " + content
	case tag == todoTagActive:
		return s.accent("[/] " + content)
	case tag == todoTagDropped:
		return s.dim("[-] " + content)
	default:
		return s.dim("[ ]") + " " + content
	}
}

// Columns of a served row, as the harness emits them: the line number, the
// number separator, the anchor, the row separator, the content. The TUI paints
// them apart, so the gutter stays quiet and the content keeps the indentation
// the file has. The separators are read off the row, not assumed: a search
// context row carries a dash where a match carries a colon.
const (
	rowAnchorLen = 5
	rowSep       = "│"
)

// servedRow is one row the harness served, cut into its columns.
type servedRow struct {
	marker  string // diff prefix of an edit echo: "+", "-" or " "
	number  string // the line number, unpadded
	sep     string // number separator: ":" for a row, "-" for a search context
	anchor  string
	content string
}

// parseServedRow cuts a served row into its columns. A row the harness never
// served - plain command output, a markdown table - does not parse.
func parseServedRow(line string) (servedRow, bool) {
	var row servedRow
	body := line
	if len(body) > 0 && (body[0] == '+' || body[0] == '-' || body[0] == ' ') {
		row.marker, body = string(body[0]), body[1:]
	}

	digits := 0
	for digits < len(body) && body[digits] >= '0' && body[digits] <= '9' {
		digits++
	}
	if digits == 0 {
		return servedRow{}, false
	}
	row.number, body = body[:digits], body[digits:]

	if len(body) == 0 || (body[0] != ':' && body[0] != '-') {
		return servedRow{}, false
	}
	row.sep, body = string(body[0]), body[1:]
	if len(body) < rowAnchorLen {
		return servedRow{}, false
	}
	row.anchor = body[:rowAnchorLen]
	for _, letter := range []byte(row.anchor) {
		if letter < 'a' || letter > 'z' {
			return servedRow{}, false
		}
	}
	body = body[rowAnchorLen:]
	// The separator is what makes a row a served row: a log line that happens
	// to read "123:abcde" is not one, and must not gain a separator of its own.
	if !strings.HasPrefix(body, rowSep) {
		return servedRow{}, false
	}
	row.content = body[len(rowSep):]

	return row, true
}

// numberWidth is the cell width of the number column over a block of rows: the
// widest number sets it, so every row starts its content at the same cell.
func numberWidth(lines []string) int {
	width := 0
	for _, line := range lines {
		row, ok := parseServedRow(line)
		if ok && len(row.number) > width {
			width = len(row.number)
		}
	}

	return width
}

// paintRow is one row of tool output, painted by columns: the number and the
// anchor quiet, the content in the color of the outcome. Output that is not a
// served row is painted as one piece.
func (s skin) paintRow(line string, width int, color string) string {
	row, ok := parseServedRow(line)
	if !ok {
		return s.paint(colorStyle(color), line)
	}

	numberCell := row.marker + fmt.Sprintf("%*s", width, row.number) + row.sep
	var gutter string
	switch row.marker {
	case "+":
		gutter = s.paint(colorStyle(colorDiffAdded), numberCell)
	case "-":
		gutter = s.paint(colorStyle(colorDiffRemoved), numberCell)
	default:
		gutter = s.dim(numberCell)
	}
	gutter += s.muted(row.anchor) + s.dim(rowSep)

	return gutter + s.paint(colorStyle(color), row.content)
}

// diffLines colors the rows of an anchored diff: the harness serves the changed
// region with a leading +, the context lines stay quiet.
func (s skin) diffLines(lines []string, isError, expanded bool) []string {
	limit := diffLinesCollapsed
	if len(lines) > diffLinesExpanded {
		limit = diffLinesExpanded
	}
	if expanded {
		limit = len(lines)
	}

	width := numberWidth(lines)
	out := make([]string, 0, len(lines))
	for index, line := range lines {
		if index == limit {
			out = append(out, s.muted(fmt.Sprintf("%s %d more diff lines", glyphEllipsis, len(lines)-index)))
			break
		}
		out = append(out, s.paintRow(line, width, s.diffColor(line, isError)))
	}
	return out
}

// diffColor is the color of a diff row: the added and removed markers, the
// failure color of a failed edit, quiet for context.
func (s skin) diffColor(line string, isError bool) string {
	switch {
	case strings.HasPrefix(line, "+"):
		return colorDiffAdded
	case strings.HasPrefix(line, "-"):
		return colorDiffRemoved
	case isError:
		return colorError
	default:
		return colorDim
	}
}

// markdown lays an answer out as a document: a block drops the markers that
// describe it and takes the form they ask for, inline spans get styled. A
// marker with no closing pair is left exactly as typed, so a streaming answer
// never loses a character mid-word.
func (s skin) markdown(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))

	for index := 0; index < len(lines); index++ {
		line := lines[index]
		trimmed := strings.TrimSpace(line)

		switch {
		case trimmed == "":
			out = append(out, "")
			continue

		case isFence(trimmed):
			body, consumed := s.codeBlock(lines[index:])
			out = append(out, body)
			index += consumed - 1
			continue

		case isTableStart(lines, index):
			body, consumed := s.table(lines[index:])
			out = append(out, body)
			index += consumed - 1
			continue

		case isHorizontalRule(trimmed):
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			out = append(out, s.rule())
			continue

		case isHeading(line):
			if len(out) > 0 && out[len(out)-1] != "" {
				out = append(out, "")
			}
			out = append(out, s.headingLine(line))
			continue

		case isQuote(trimmed):
			body, consumed := s.quoteBlock(lines[index:])
			out = append(out, body)
			index += consumed - 1
			continue
		}

		if indent, marker, rest, ok := listBullet(line); ok {
			out = append(out, s.listItem(indent, marker, rest))
			continue
		}
		out = append(out, s.inline(line))
	}

	return strings.Join(out, "\n")
}

// codeBlock renders a fenced block: the fence lines are markup and drop out,
// the language stays as a caption, and the body keeps its shape in code colors.
func (s skin) codeBlock(lines []string) (string, int) {
	fence := fenceMarker(lines[0])
	language := strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(lines[0]), fence))

	end := len(lines)
	for index := 1; index < len(lines); index++ {
		if isFenceClose(lines[index], fence) {
			end = index
			break
		}
	}

	rows := make([]string, 0, end+1)
	if language != "" {
		rows = append(rows, s.dim(language))
	}
	for _, line := range lines[1:end] {
		if strings.TrimSpace(line) == "" {
			rows = append(rows, "")
			continue
		}
		rows = append(rows, codeIndent+s.paint(colorStyle(colorCodeBlock), line))
	}

	return strings.Join(rows, "\n"), min(end+1, len(lines))
}

// quoteBlock renders a blockquote: the marker becomes a left rule and the text
// keeps its inline styling in the quiet color of a note.
func (s skin) quoteBlock(lines []string) (string, int) {
	rows := make([]string, 0, len(lines))
	for index, line := range lines {
		indent, body := leadingIndent(line)
		if index > 0 && !isQuote(strings.TrimSpace(body)) {
			break
		}

		gutter, text := splitQuote(body)
		if text == "" {
			rows = append(rows, indent+s.dim(gutter))
			continue
		}
		rows = append(rows, indent+s.dim(gutter+" ")+s.quoteText(s.inline(text)))
	}

	return strings.Join(rows, "\n"), len(rows)
}

// table lays a pipe table out: the columns are padded to their widest cell so
// the rows line up, the header is bold, and the separator row becomes a rule.
func (s skin) table(lines []string) (string, int) {
	rows := []string{lines[0], lines[1]}
	for index := 2; index < len(lines); index++ {
		if strings.TrimSpace(lines[index]) == "" || !strings.Contains(lines[index], "|") {
			break
		}
		rows = append(rows, lines[index])
	}

	header := s.tableCells(tableCells(rows[0]))
	align := tableAlignment(rows[1])
	body := make([][]string, 0, len(rows))
	for _, row := range rows[2:] {
		body = append(body, s.tableCells(tableCells(row)))
	}

	widths := tableWidths(header, body)
	parts := make([]string, 0, len(body)+2)
	parts = append(parts, s.tableRow(header, widths, align, true), s.tableRule(widths))
	for _, row := range body {
		parts = append(parts, s.tableRow(row, widths, align, false))
	}

	return strings.Join(parts, "\n"), len(rows)
}

// tableCells styles the cells of one row, so the widths of the table are
// measured on the text a reader sees, not on the markup it came from.
func (s skin) tableCells(cells []string) []string {
	styled := make([]string, len(cells))
	for index, cell := range cells {
		styled[index] = s.inline(cell)
	}

	return styled
}

// tableRow is one row of a table: cells padded to their column width, the
// header bold, the bars between them quiet.
func (s skin) tableRow(cells []string, widths []int, align []byte, isHeader bool) string {
	parts := make([]string, 0, len(widths))
	for column, width := range widths {
		cell := ""
		if column < len(cells) {
			cell = cells[column]
		}
		alignment := byte('l')
		if column < len(align) {
			alignment = align[column]
		}

		if isHeader {
			cell = s.bold(cell)
		}
		parts = append(parts, " "+padCell(cell, ansi.StringWidth(cell), width, alignment)+" ")
	}

	return strings.Join(parts, s.dim("│"))
}

// tableRule is the separator row of a table, drawn as a rule per column.
func (s skin) tableRule(widths []int) string {
	parts := make([]string, 0, len(widths))
	for _, width := range widths {
		parts = append(parts, strings.Repeat("─", width+2))
	}

	return s.dim(strings.Join(parts, "┼"))
}

// inline styles the spans of one line: `code`, **bold**, *italic*, ~~strike~~
// and [text](url) links.
func (s skin) inline(line string) string {
	var b strings.Builder
	for index := 0; index < len(line); {
		rest := line[index:]
		switch {
		case strings.HasPrefix(rest, "~~"):
			if closing := strings.Index(rest[2:], "~~"); closing >= 0 {
				b.WriteString(s.strike(rest[2 : 2+closing]))
				index += 2 + closing + 2
				continue
			}

		case strings.HasPrefix(rest, "**"), strings.HasPrefix(rest, "__"):
			closing := strings.Index(rest[2:], rest[:2])
			if closing >= 0 && spanBoundary(line, index, index+2+closing+2) {
				b.WriteString(s.bold(rest[2 : 2+closing]))
				index += 2 + closing + 2
				continue
			}

		case rest[0] == '`':
			if closing := strings.IndexByte(rest[1:], '`'); closing >= 0 {
				b.WriteString(s.code(rest[1 : 1+closing]))
				index += 1 + closing + 1
				continue
			}

		case rest[0] == '[':
			if label, url, consumed, ok := linkSpan(rest); ok {
				b.WriteString(s.link(label, url))
				index += consumed
				continue
			}

		case rest[0] == '*' || rest[0] == '_':
			closing := strings.IndexByte(rest[1:], rest[0])
			if closing >= 0 && spanBoundary(line, index, index+1+closing+1) {
				b.WriteString(s.italic(rest[1 : 1+closing]))
				index += 1 + closing + 1
				continue
			}
		}

		b.WriteByte(line[index])
		index++
	}

	return b.String()
}

// linkSpan reads a [text](url) span at the head of text.
func linkSpan(text string) (label, url string, consumed int, ok bool) {
	closing := strings.IndexByte(text, ']')
	if closing < 0 || closing+2 > len(text) || text[closing+1] != '(' {
		return "", "", 0, false
	}
	end := strings.IndexByte(text[closing+2:], ')')
	if end < 0 {
		return "", "", 0, false
	}

	return text[1:closing], text[closing+2 : closing+2+end], closing + 2 + end + 1, true
}

// spanBoundary keeps emphasis out of words: a delimiter glued to a word on
// either side is a literal, which is how snake_case survives inline styling.
func spanBoundary(line string, open, close int) bool {
	if open > 0 && isWordByte(line[open-1]) {
		return false
	}
	if close < len(line) && isWordByte(line[close]) {
		return false
	}

	return true
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

// listBullet splits a bullet marker from its text: "- item", "* item",
// "1. item", with the indentation of a nested list kept in front of it.
func listBullet(line string) (indent, marker, rest string, ok bool) {
	indent, body := leadingIndent(line)
	for _, bullet := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(body, bullet) {
			return indent, strings.TrimRight(bullet, " "), body[len(bullet):], true
		}
	}

	digits := 0
	for digits < len(body) && body[digits] >= '0' && body[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+2 <= len(body) && body[digits] == '.' && body[digits+1] == ' ' {
		return indent, body[:digits+1], body[digits+2:], true
	}

	return "", "", "", false
}

// listItem renders a list row: an unordered marker becomes a bullet dot, an
// ordered marker keeps its number.
func (s skin) listItem(indent, marker, rest string) string {
	switch marker {
	case "-", "*", "+":
		marker = glyphBullet
	}

	return indent + s.accent(marker+" ") + s.inline(rest)
}

// leadingIndent splits the leading whitespace of a line from its text.
func leadingIndent(line string) (indent, rest string) {
	index := 0
	for index < len(line) && (line[index] == ' ' || line[index] == '\t') {
		index++
	}

	return line[:index], line[index:]
}

func isFence(trimmed string) bool {
	return strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~")
}

func fenceMarker(line string) string {
	if strings.HasPrefix(strings.TrimSpace(line), "~~~") {
		return "~~~"
	}

	return "```"
}

func isFenceClose(line, fence string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]) == ""
}

// isHeading reports an ATX heading: one to six hashes, a space, the title.
func isHeading(line string) bool {
	hashes := 0
	for hashes < len(line) && line[hashes] == '#' {
		hashes++
	}

	return hashes >= 1 && hashes <= 6 && hashes < len(line) && line[hashes] == ' '
}

// headingLine drops the hashes and the optional closing run, and styles the title.
func (s skin) headingLine(line string) string {
	_, title, _ := strings.Cut(line, " ")
	title = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(title), "#"))

	return s.heading(s.inline(title))
}

// isHorizontalRule reports a line of three or more dashes, asterisks or
// underscores and nothing else.
func isHorizontalRule(trimmed string) bool {
	marker := trimmed[0]
	if marker != '-' && marker != '*' && marker != '_' {
		return false
	}

	count := 0
	for index := 0; index < len(trimmed); index++ {
		switch trimmed[index] {
		case marker:
			count++
		case ' ':
		default:
			return false
		}
	}

	return count >= 3
}

func isQuote(trimmed string) bool {
	return strings.HasPrefix(trimmed, ">")
}

// splitQuote separates the gutter of a quote line from its text: every ">" of
// a nested quote adds a bar.
func splitQuote(line string) (gutter, text string) {
	bars, index := 0, 0
	for index < len(line) {
		if line[index] != '>' {
			break
		}
		bars++
		index++
		for index < len(line) && line[index] == ' ' {
			index++
		}
	}

	return strings.TrimRight(strings.Repeat("│ ", bars), " "), line[index:]
}

// isTableStart reports whether the line opens a pipe table: only a table has a
// separator row of dashes under a row of cells.
func isTableStart(lines []string, index int) bool {
	return strings.Contains(lines[index], "|") &&
		index+1 < len(lines) && isTableSeparator(lines[index+1])
}

func isTableSeparator(line string) bool {
	trimmed := strings.TrimSpace(line)
	if !strings.Contains(trimmed, "-") {
		return false
	}

	for index := 0; index < len(trimmed); index++ {
		switch trimmed[index] {
		case '|', '-', ':', ' ', '\t':
		default:
			return false
		}
	}

	return true
}

// tableCells splits a table row into its cells, dropping the outer pipes.
func tableCells(line string) []string {
	trimmed := strings.TrimSpace(line)
	trimmed = strings.TrimPrefix(trimmed, "|")
	trimmed = strings.TrimSuffix(trimmed, "|")
	cells := strings.Split(trimmed, "|")
	for index, cell := range cells {
		cells[index] = strings.TrimSpace(cell)
	}

	return cells
}

// tableAlignment reads the column alignment out of the separator row.
func tableAlignment(separator string) []byte {
	cells := tableCells(separator)
	align := make([]byte, 0, len(cells))
	for _, cell := range cells {
		left, right := strings.HasPrefix(cell, ":"), strings.HasSuffix(cell, ":")
		switch {
		case left && right:
			align = append(align, 'c')
		case right:
			align = append(align, 'r')
		default:
			align = append(align, 'l')
		}
	}

	return align
}

// tableWidths is the widest cell of every column.
func tableWidths(header []string, body [][]string) []int {
	widths := make([]int, len(header))
	for column, cell := range header {
		widths[column] = ansi.StringWidth(cell)
	}
	for _, row := range body {
		for column, cell := range row {
			if column < len(widths) {
				widths[column] = max(widths[column], ansi.StringWidth(cell))
			}
		}
	}

	return widths
}

// padCell brings a cell to its column width on the side the alignment asks for.
func padCell(text string, width, target int, alignment byte) string {
	gap := target - width
	if gap <= 0 {
		return text
	}

	switch alignment {
	case 'r':
		return strings.Repeat(" ", gap) + text
	case 'c':
		left := gap / 2
		return strings.Repeat(" ", left) + text + strings.Repeat(" ", gap-left)
	default:
		return text + strings.Repeat(" ", gap)
	}
}

// editTools report their result as prose plus a served diff.
func isEditTool(name string) bool {
	switch name {
	case "edit", "replace_match", "insert", "undo_last_change", "write":
		return true
	default:
		return false
	}
}

// groupableTool tells whether consecutive calls of a tool fold into one block.
// pi folds reads only: a search or a command keeps its card because its result
// is the answer, while a read is a step toward it.
func groupableTool(name string) bool {
	switch name {
	case "read":
		return true
	default:
		return false
	}
}

// contentLines splits tool output into display rows, dropping the trailing
// blank lines every tool emits.
func contentLines(content string) []string {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// splitEditContent separates the status prose of an edit from its diff rows.
func splitEditContent(lines []string) (prose string, diff []string) {
	for index, line := range lines {
		if strings.TrimSpace(line) == "" {
			return strings.Join(lines[:index], " "), lines[index+1:]
		}
	}
	return strings.Join(lines, " "), nil
}

// editCounts reads "Added 3 line(s), removed 1 line(s)." out of an edit result.
func editCounts(content string) (added, removed int, ok bool) {
	head, _, _ := strings.Cut(content, "\n")
	addedText, rest, found := strings.Cut(head, "Added ")
	if !found {
		return 0, 0, false
	}
	_ = addedText

	number, rest, _ := strings.Cut(rest, " ")
	if added, ok = atoi(number); !ok {
		return 0, 0, false
	}

	_, rest, found = strings.Cut(rest, "removed ")
	if !found {
		return 0, 0, false
	}
	number, _, _ = strings.Cut(rest, " ")
	if removed, ok = atoi(number); !ok {
		return 0, 0, false
	}
	return added, removed, true
}

func atoi(text string) (int, bool) {
	value, err := strconv.Atoi(strings.TrimRight(text, "."))
	return value, err == nil
}

func pluralize(count int, word string) string {
	if count == 1 {
		return word
	}
	return word + "s"
}

// streamingPayload is the text a call carries: the body a write or an insert
// brings with it, which is what a card follows while it streams in.
func streamingPayload(name string, args map[string]any) string {
	return stringField(args, payloadKey(name))
}

// payloadKey is the argument that holds the text a call writes.
func payloadKey(name string) string {
	switch name {
	case "write":
		return "content"
	case "insert":
		return "text"
	default:
		return ""
	}
}

// payloadSize is the text a call is about to write: a write of a thousand lines
// takes a minute of generation, and the card has to say what it is waiting for.
func payloadSize(name string, args map[string]any) string {
	key := payloadKey(name)
	if key == "" {
		return ""
	}

	text := stringField(args, key)
	if text == "" {
		return ""
	}
	lines := strings.Count(text, "\n") + 1

	return fmt.Sprintf("%d %s, %s", lines, pluralize(lines, "line"), humanBytes(len(text)))
}

// humanBytes is a byte count in the unit a reader scans for.
func humanBytes(n int) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

// toolArgs is what a card reads of a call: the argument fields, and the raw
// text to fall back on when they are not a readable object. A call whose
// arguments are still streaming is read from that prefix.
func toolArgs(tool toolCall) (map[string]any, string) {
	if tool.streaming {
		raw := tool.partial
		if raw == "" {
			raw = string(tool.args)
		}
		args := partialArgs(raw)
		if args == nil && tool.args != nil {
			// A prefix the tolerant reader cannot walk: the strict object wins.
			return decodeArgs(tool.args), raw
		}
		return args, raw
	}

	raw := string(tool.args)
	args := decodeArgs(tool.args)
	if args == nil && tool.partial != "" {
		args = partialArgs(tool.partial)
	}

	return args, raw
}

// toolSummary is the one-line form of a call's arguments, streaming ones
// included.
func toolSummary(tool toolCall) string {
	args, raw := toolArgs(tool)
	if args == nil {
		return clipped(oneLine(raw, argsSummaryRunes), argsSummaryRunes)
	}

	return toolArgsSummary(tool.name, args)
}

// toolArgsSummary is the one-line form of a call's arguments: the path for file
// tools, the pattern for search tools, the command for bash.
func toolArgsSummary(name string, args map[string]any) string {
	if args == nil {
		return ""
	}

	switch name {
	case "bash":
		// The command is what the user reads, so it is never cut.
		return oneLine(stringField(args, "command"), -1)
	case "grep", "find":
		summary := stringField(args, "pattern")
		if scope := stringField(args, "path"); scope != "" {
			summary += " in " + scope
		}
		if glob := stringField(args, "glob"); glob != "" {
			summary += " (" + glob + ")"
		}
		return clipped(summary, argsSummaryRunes)
	case "read":
		return clipped(readSummary(args), argsSummaryRunes)
	case "edit", "replace_match", "insert", "undo_last_change", "write":
		return clipped(stringField(args, "path"), argsSummaryRunes)
	case "web_search":
		return clipped(oneLine(stringField(args, "query"), argsSummaryRunes), argsSummaryRunes)
	case "web_fetch":
		return clipped(stringField(args, "url"), argsSummaryRunes)
	case "todo":
		return clipped(todoArgsSummary(args), argsSummaryRunes)
	default:
		return clipped(argsInline(args), argsSummaryRunes)
	}
}

// decodeArgs reads the argument object of a call; a call whose arguments are
// not an object renders without a summary.
func decodeArgs(raw json.RawMessage) map[string]any {
	if len(raw) == 0 {
		return nil
	}
	var args map[string]any
	if err := json.Unmarshal(raw, &args); err != nil {
		return nil
	}
	return args
}

func stringField(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

// readSummary is "path", "path:12" or "path:12-40". An anchor offset is shown
// as it was sent, because anchors are not numbers.
func readSummary(args map[string]any) string {
	path := stringField(args, "path")
	offset, _ := args["offset"].(string)
	if offset == "" {
		if number, ok := args["offset"].(float64); ok {
			offset = strconv.Itoa(int(number))
		}
	}
	if offset == "" {
		return path
	}

	from, to := readRange(args)
	switch {
	case to > 0:
		return fmt.Sprintf("%s:%d-%d", path, from, to)
	case from > 0:
		return fmt.Sprintf("%s:%d", path, from)
	default:
		return path + ":" + offset
	}
}

// readRange is the line range of a read call: pi shows "path:12" or "path:12-40".
func readRange(args map[string]any) (from, to int) {
	number := func(key string) int {
		switch value := args[key].(type) {
		case float64:
			return int(value)
		case string:
			parsed, err := strconv.Atoi(value)
			if err != nil {
				return 0
			}
			return parsed
		default:
			return 0
		}
	}

	from = number("offset")
	if limit := number("limit"); limit > 0 && from > 0 {
		to = from + limit - 1
	}
	return from, to
}

// argsInline is the fallback summary: the scalar arguments as key=value pairs.
func argsInline(args map[string]any) string {
	keys := make([]string, 0, len(args))
	for key := range args {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, key := range keys {
		switch value := args[key].(type) {
		case string:
			parts = append(parts, key+"="+oneLine(value, 40))
		case float64:
			parts = append(parts, fmt.Sprintf("%s=%v", key, int64(value)))
		case bool:
			parts = append(parts, fmt.Sprintf("%s=%v", key, value))
		}
		if len(parts) == 3 {
			break
		}
	}
	return strings.Join(parts, " ")
}

// todoArgsSummary names the op and its target: the task text it addresses, the
// count of a list payload, or the phase.
func todoArgsSummary(args map[string]any) string {
	op := stringField(args, "op")
	if tasks := todoStringList(args["task"]); len(tasks) > 0 {
		label := fmt.Sprintf("%q", tasks[0])
		if len(tasks) > 1 {
			label += fmt.Sprintf(" +%d", len(tasks)-1)
		}
		return op + " " + label
	}
	if items := todoStringList(args["items"]); len(items) > 0 {
		summary := fmt.Sprintf("%s %d %s", op, len(items), pluralize(len(items), "task"))
		if phase := stringField(args, "phase"); phase != "" {
			summary += " in " + phase
		}
		return summary
	}
	if phase := stringField(args, "phase"); phase != "" {
		return op + " " + phase
	}
	if list, ok := args["list"].([]any); ok && len(list) > 0 {
		return fmt.Sprintf("%s %d %s", op, len(list), pluralize(len(list), "phase"))
	}
	return op
}

// todoStringList reads a JSON string or an array of strings, the two shapes
// the todo tool accepts for task and items.
func todoStringList(value any) []string {
	switch typed := value.(type) {
	case string:
		if typed == "" {
			return nil
		}
		return []string{typed}
	case []any:
		out := make([]string, 0, len(typed))
		for _, item := range typed {
			if text, ok := item.(string); ok && text != "" {
				out = append(out, text)
			}
		}
		return out
	default:
		return nil
	}
}

// parseTodoRow cuts a checklist row of the todo summary into its marker, task
// text and status tag. A row that is not a checklist row does not parse, and
// a suffix that is not a status tag stays part of the text.
func parseTodoRow(line string) (marker, content, tag string, ok bool) {
	rest, found := strings.CutPrefix(line, "  - [")
	if !found || len(rest) < 2 || rest[1] != ']' {
		return "", "", "", false
	}
	marker = string(rest[0])
	content = strings.TrimSpace(rest[2:])
	if content == "" {
		return "", "", "", false
	}
	switch {
	case strings.HasSuffix(content, " ("+todoTagActive+")"):
		content = strings.TrimSuffix(content, " ("+todoTagActive+")")
		tag = todoTagActive
	case strings.HasSuffix(content, " ("+todoTagDropped+")"):
		content = strings.TrimSuffix(content, " ("+todoTagDropped+")")
		tag = todoTagDropped
	}
	return marker, content, tag, true
}
