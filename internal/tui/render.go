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
	diffLinesCollapsed    = 16
	diffLinesExpanded     = 40
	argsSummaryRunes      = 100
	groupNoteRunes        = 60
)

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
)

// toolState is the lifecycle of one tool call.
type toolState uint8

const (
	toolRunning toolState = iota
	toolDone
	toolError
)

// toolCall is one invocation of a tool: the call, its streaming progress and
// its settled result. The result text is kept raw and interpreted at render
// time, the way pi's renderers read the tool output.
type toolCall struct {
	id       string
	name     string
	args     json.RawMessage
	state    toolState
	content  string
	progress string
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
func renderBlocks(blocks []block, width int, styled bool) string {
	s := skin{styled: styled}
	parts := make([]string, 0, len(blocks))

	for _, entry := range blocks {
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
		}
		if strings.TrimSpace(rendered) == "" {
			continue
		}
		if width > 0 {
			rendered = ansi.Wordwrap(rendered, width, "")
		}
		parts = append(parts, rendered)
	}

	return strings.Join(parts, "\n\n")
}

// userBlock is the prompt line: the composer cursor, then the text as typed.
func (s skin) userBlock(text string) string {
	return s.accent(glyphUser) + " " + text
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
		head += s.muted("Thinking" + glyphEllipsis)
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
	head := s.statusGlyph(tool.state) + " " + s.bold(tool.name)
	if summary := toolArgsSummary(tool.name, tool.args); summary != "" {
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
		row += s.accent(clipped(toolArgsSummary(name, tool.args), argsSummaryRunes))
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

// toolMeta is the trailing facts of a header: elapsed time while the tool runs,
// the line delta once it settled.
func (s skin) toolMeta(tool toolCall) string {
	switch tool.state {
	case toolRunning:
		parts := make([]string, 0, 2)
		if elapsed := formatElapsed(time.Since(tool.started)); elapsed != "" {
			parts = append(parts, elapsed)
		}
		if size := payloadSize(tool.name, tool.args); size != "" {
			parts = append(parts, size)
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

// toolBody is the settled result of a call: a one-line summary plus a capped
// preview, in the colors of the outcome.
func (s skin) toolBody(tool toolCall) string {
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
		out = append(out, s.diffLines(diff, tool.state == toolError)...)
		return strings.Join(out, "\n")
	}

	summary := s.muted(glyphArrow + " " + resultSummary(tool))
	previewLimit := previewLinesCollapsed
	if tool.state == toolError {
		previewLimit = previewLinesError
	}

	shown := lines
	hidden := 0
	if len(lines) > previewLimit {
		shown, hidden = lines[:previewLimit], len(lines)-previewLimit
	}

	out := []string{summary}
	for _, line := range shown {
		if tool.state == toolError {
			out = append(out, s.failure(line))
			continue
		}
		out = append(out, s.muted(line))
	}
	if hidden > 0 {
		out = append(out, s.dim(fmt.Sprintf("%s %d more %s", glyphEllipsis, hidden, pluralize(hidden, "line"))))
	}
	return strings.Join(out, "\n")
}

// diffLines colors the rows of an anchored diff: the harness serves the changed
// region with a leading +, the context lines stay quiet.
func (s skin) diffLines(lines []string, isError bool) []string {
	limit := diffLinesCollapsed
	if len(lines) > diffLinesExpanded {
		limit = diffLinesExpanded
	}

	out := make([]string, 0, len(lines))
	for index, line := range lines {
		if index == limit {
			out = append(out, s.muted(fmt.Sprintf("%s %d more diff lines", glyphEllipsis, len(lines)-index)))
			break
		}
		switch {
		case strings.HasPrefix(line, "+"):
			out = append(out, s.paint(colorStyle(colorDiffAdded), line))
		case strings.HasPrefix(line, "-"):
			out = append(out, s.paint(colorStyle(colorDiffRemoved), line))
		case isError:
			out = append(out, s.failure(line))
		default:
			out = append(out, s.dim(line))
		}
	}
	return out
}

// markdown colors the shapes an answer actually uses: headings, bullets,
// fenced code, inline code and bold spans. Text is otherwise passed through,
// so streaming answers stay readable word by word.
func (s skin) markdown(text string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inFence := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			inFence = !inFence
			out = append(out, s.dim(line))
			continue
		}
		if inFence {
			out = append(out, s.paint(colorStyle(colorCodeBlock), line))
			continue
		}
		if bullet, rest, ok := listBullet(line); ok {
			out = append(out, s.accent(bullet)+s.inline(rest))
			continue
		}
		if strings.HasPrefix(line, "#") {
			out = append(out, s.paint(colorStyle(colorHeading), line))
			continue
		}
		out = append(out, s.inline(line))
	}
	return strings.Join(out, "\n")
}

// inline styles the spans of one line: `code` and **bold**.
func (s skin) inline(line string) string {
	var b strings.Builder
	for rest := line; rest != ""; {
		tick := strings.Index(rest, "`")
		star := strings.Index(rest, "**")
		if tick < 0 && star < 0 {
			b.WriteString(rest)
			break
		}
		if star >= 0 && (tick < 0 || star < tick) {
			closing := strings.Index(rest[star+2:], "**")
			if closing < 0 {
				b.WriteString(rest)
				break
			}
			b.WriteString(rest[:star])
			b.WriteString(s.bold(rest[star+2 : star+2+closing]))
			rest = rest[star+2+closing+2:]
			continue
		}

		closing := strings.Index(rest[tick+1:], "`")
		if closing < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:tick])
		b.WriteString(s.paint(colorStyle(colorCode), rest[tick:closing+tick+2]))
		rest = rest[closing+tick+2:]
	}
	return b.String()
}

// listBullet splits a bullet marker from its text: "- item", "* item", "1. item".
func listBullet(line string) (bullet, rest string, ok bool) {
	if strings.HasPrefix(line, " ") {
		return "", "", false
	}
	for _, marker := range []string{"- ", "* ", "+ "} {
		if strings.HasPrefix(line, marker) {
			return marker, line[len(marker):], true
		}
	}

	digits := 0
	for digits < len(line) && line[digits] >= '0' && line[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+2 <= len(line) && line[digits] == '.' && line[digits+1] == ' ' {
		return line[:digits+2], line[digits+2:], true
	}
	return "", "", false
}

// editTools report their result as prose plus a served diff.
func isEditTool(name string) bool {
	switch name {
	case "replace", "replace_match", "insert", "undo_last_change", "write":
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

// payloadSize is the text a call is about to write: a write of a thousand lines
// takes a minute of generation, and the card has to say what it is waiting for.
func payloadSize(name string, raw json.RawMessage) string {
	key := ""
	switch name {
	case "write":
		key = "content"
	case "insert":
		key = "text"
	default:
		return ""
	}

	args := decodeArgs(raw)
	if args == nil {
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

// toolArgsSummary is the one-line form of a call's arguments: the path for file
// tools, the pattern for search tools, the command for bash.
func toolArgsSummary(name string, raw json.RawMessage) string {
	args := decodeArgs(raw)
	if args == nil {
		return clipped(oneLine(string(raw), argsSummaryRunes), argsSummaryRunes)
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
	case "replace", "replace_match", "insert", "undo_last_change", "write":
		return clipped(stringField(args, "path"), argsSummaryRunes)
	case "web_search":
		return clipped(oneLine(stringField(args, "query"), argsSummaryRunes), argsSummaryRunes)
	case "web_fetch":
		return clipped(stringField(args, "url"), argsSummaryRunes)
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
