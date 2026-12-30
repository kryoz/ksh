package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// Transcript markers and preview sizes.
const (
	userMarker   = "you> "
	previewRunes = 80
)

// helpText lists the client-side slash commands and the chat keys. The command
// list comes from commandSpecs, the table Tab completes from, so help and
// completion cannot drift apart.
func helpText() string {
	var b strings.Builder
	b.WriteString("\nCommands:\n")
	for _, spec := range commandSpecs() {
		name := "/" + spec.name
		if spec.args != "" {
			name += " " + spec.args
		}
		fmt.Fprintf(&b, "  %-*s %s\n", completionColumn, clipped(name, completionColumn), spec.help)
	}
	b.WriteString(`
Keys:
  enter             submit (shift+enter, alt+enter or ctrl+j inserts a newline)
  tab               complete a slash command, @ a file, cycle the candidates
  shift+tab         cycle the candidates back
  up / down         prompt history (the menu selection while a menu is open)
  esc               close the menu, leave the ! shell and => queue modes
  ctrl+g            edit the draft in the editor (editor.command)
  ctrl+t            expand or collapse thinking blocks
  ctrl+x            show the whole output of the last tool card
  wheel             scroll the transcript (alt+wheel scrolls five times as fast)
  pgup / pgdown     scroll the transcript a page
  ctrl+up / down    scroll the transcript one line
  alt+pgup / down   jump to the previous or next prompt
  ctrl+home / end   scroll the transcript to its start, or to the end and follow it
  ctrl+o            show or hide the todo panel
  ctrl+d            quit
`)
	return b.String()
}

// View renders the transcript, the input form and the status bar.
func (m Model) View() string {
	if m.quitting {
		return ""
	}

	// The plan column rides beside the transcript, so the text keeps the rows it
	// has: the column is the height of the window it shares.
	body := m.transcriptView()
	if col := m.sidebarView(); col != "" {
		body = lipgloss.JoinHorizontal(lipgloss.Top, body, col)
	}

	parts := []string{body}
	if dock := m.todoDockView(); len(dock) > 0 {
		parts = append(parts, strings.Join(dock, "\n"))
	}
	parts = append(parts, m.composerView())
	if m.menu.open() {
		parts = append(parts, m.menuView())
	}
	parts = append(parts, m.statusBar())
	if m.notice != "" {
		parts = append(parts, noticeStyle().Render(glyphWarning+" "+m.notice))
	}

	return lipgloss.JoinVertical(lipgloss.Left, parts...)
}

// menuView renders the open completion menu under the input.
func (m Model) menuView() string {
	return renderMenu(m.menu, true)
}

// composerView renders the input form: the draft inside a frame, with the hint
// strip naming the keys that drive it. The frame is the composer's own: the
// transcript above it never moves, and the form grows with the draft.
func (m Model) composerView() string {
	s := skin{styled: true}
	// The text area pads its view to the last line, which would leave a blank
	// row between the draft and the hint strip.
	body := strings.TrimRight(m.input.View(), "\n")
	hint := fitLine(m.hintLine(), max(m.termWidth-composerChromeCols-2, 0))

	return lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(colorBorder)).
		Padding(0).
		Width(max(m.termWidth-composerChromeCols, 0)).
		Render(body + "\n" + s.dim(hint))
}

// fitLine cuts text to the cells a single row has, so the hint strip is always
// one line: a wrapped hint would make the composer taller than the layout
// budgeted for it and shift the transcript.
func fitLine(text string, width int) string {
	if width <= 0 || ansi.StringWidth(text) <= width {
		return text
	}
	if width <= 1 {
		return " "
	}

	// Truncate reads the cells of a styled line: counting runes would count the
	// bytes of an escape sequence and cut a styled row short.
	return ansi.Truncate(text, width, glyphEllipsis)
}

// hintLine is the one line under the draft: the keys that apply to what is
// typed now, so the form says what it can do with the text it holds.
func (m Model) hintLine() string {
	switch m.mode {
	case modeBash:
		return "! shell command · enter runs it · esc leaves the mode"
	case modeQueue:
		return "=> queued after this turn · enter sends it · esc leaves the mode"
	}

	if m.menu.forking {
		return "up and down pick a message · enter forks from it · esc closes"
	}
	if m.menu.sessions {
		if m.menu.deleting {
			return "up and down pick a session · enter deletes it · esc closes"
		}

		return "up and down pick a session · enter opens it · esc closes"
	}
	if m.menu.open() {
		return "tab cycles · enter keeps it · esc closes"
	}
	if m.history.browsing() {
		return "history · up and down walk it · enter edits it"
	}

	return "enter sends · shift+enter newline · tab completes · @ files · ! shell · => queue · up history · ctrl+g editor"
}

// composerHeight is how many terminal lines the composer takes, its frame and
// hint strip included. It counts the rows the text area really renders, so a
// placeholder or a draft that wraps cannot make the form taller than the layout
// paid for.
func (m Model) composerHeight() int {
	return m.inputLines() + composerFrameLines
}

// inputLines is the rows the text area renders for the current draft.
func (m Model) inputLines() int {
	return strings.Count(strings.TrimRight(m.input.View(), "\n"), "\n") + 1
}

// renderMenu is the menu body: a header naming the keys that drive it, then the
// candidates around the selected one, capped at maxMenuItems lines.
func renderMenu(list menu, styled bool) string {
	s := skin{styled: styled}

	start := 0
	if len(list.items) > maxMenuItems && list.index >= maxMenuItems {
		start = list.index - maxMenuItems + 1
	}
	end := min(start+maxMenuItems, len(list.items))

	column := completionColumn
	switch {
	case list.file:
		// A file candidate is a path, which needs more room than a command name.
		column = fileColumn
	case list.sessions:
		column = sessionColumn
	}

	var b strings.Builder
	fmt.Fprintf(&b, "  %s %s\n", s.accent(menuHeader(list)), s.dim(menuHint(list)))
	for index := start; index < end; index++ {
		item := list.items[index]
		name := fmt.Sprintf("%-*s", column, clipped(strings.TrimRight(item.value, " "), column))
		note := oneLine(item.note, 60)
		if index != list.index {
			fmt.Fprintf(&b, "   %s %s\n", name, s.muted(note))
			continue
		}
		fmt.Fprintf(&b, " %s %s\n", s.accent(glyphBranch+" "+name), s.bold(note))
	}
	if hidden := len(list.items) - end; hidden > 0 {
		fmt.Fprintf(&b, "     %s\n", s.dim(fmt.Sprintf("+%d more", hidden)))
	}

	return strings.TrimRight(b.String(), "\n")
}

// menuHeader names what the menu is offering, so the list is not a mystery
// block of words under the draft.
func menuHeader(list menu) string {
	switch {
	case list.file:
		return "files"
	case list.forking:
		return "fork from message"
	case list.sessions && list.deleting:
		return "sessions (delete)"
	case list.sessions:
		return "sessions"
	default:
		return "commands"
	}
}

// menuHint names the keys that drive the open menu: the picker opens a session
// on enter, the delete picker removes it, a completion only writes text, so the
// three say different things.
func menuHint(list menu) string {
	switch {
	case list.forking:
		return "up and down pick, enter forks, esc closes"
	case list.sessions && list.deleting:
		return "up and down pick, enter deletes, esc closes"
	case list.sessions:
		return "up and down pick, enter opens, esc closes"
	}

	return "tab cycles, enter keeps it, esc closes"
}

// statusBar is the one line the client keeps at the bottom: the model, the run
// state, and the counts of the last turn. A tool call the model is writing is
// not a segment of it: the call has its card in the transcript from the first
// fragment of its arguments.
// Segments are dropped from the least informative end when the terminal is too
// narrow, because a wrapped status line would push the transcript out of view.
func (m Model) statusBar() string {
	s := skin{styled: true}
	state := s.muted("idle")
	if m.status.running {
		state = s.warning(glyphRunning + " running")
	}

	// The project leads the line: it is the answer to "which directory am I in",
	// and a switch moves it under the running client.
	kept := make([]string, 0, 3)
	if m.status.project != "" {
		kept = append(kept, s.heading(m.status.project))
	}
	// The branch rides next to the directory: the same question, one level
	// deeper - which checkout of it the edits land in.
	if m.status.branch != "" {
		kept = append(kept, s.dim(m.status.branch))
	}
	kept = append(kept,
		s.paint(colorStyle(colorModel), m.status.modelID),
		state,
	)
	if summary := usageSummary(m.status.usage); summary != "" {
		kept = append(kept, s.dim(summary))
	}
	if summary := speedSummary(s, m.status.speed); summary != "" {
		kept = append(kept, summary)
	}
	if summary := windowSummary(m.status.windowUsed, m.status.contextWindow); summary != "" {
		if m.status.windowUsed >= analysis.DefaultWarnWindowUsed {
			kept = append(kept, s.warning(summary))
		} else {
			kept = append(kept, s.dim(summary))
		}
	}

	// Scrolled back is a state the user must not miss: the tail is off screen.
	if below := m.linesBelow(); below > 0 {
		kept = append(kept, s.accent(fmt.Sprintf("%s %d %s below", glyphDown, below, pluralize(below, "line"))))
	}

	droppable := make([]string, 0, 1)
	droppable = append(droppable, s.dim(fmt.Sprintf("queue %d/%d", m.status.steer, m.status.followUp)))

	line := joinStatus(kept, droppable)
	for m.termWidth > 0 && ansi.StringWidth(line) > m.termWidth && len(droppable) > 0 {
		droppable = droppable[1:]
		line = joinStatus(kept, droppable)
	}
	return line
}

// joinStatus is the status line from the segments that stay and the segments a
// narrow terminal may lose.
func joinStatus(kept, droppable []string) string {
	parts := make([]string, 0, len(kept)+len(droppable))
	parts = append(parts, kept...)
	parts = append(parts, droppable...)

	return strings.Join(parts, sepDot)
}

// usageSummary is the last token and cache counts. The cache write count is not
// shown: OpenAI-compatible providers never report it, so it reads as a constant
// zero and says nothing.
func usageSummary(usage provider.Usage) string {
	if usage.PromptTokens == 0 && usage.CompletionTokens == 0 && usage.CacheReadTokens == 0 {
		return ""
	}

	if usage.CacheReadTokens == 0 {
		return fmt.Sprintf("in %d out %d", usage.PromptTokens, usage.CompletionTokens)
	}
	return fmt.Sprintf("in %d out %d cache r%d",
		usage.PromptTokens, usage.CompletionTokens, usage.CacheReadTokens)
}

// speedSummary is the endpoint's prefill and decode rates, each rate in its own
// color so the reading speed and the writing speed are told apart at a glance.
// A rate the endpoint did not report is left out, and a reading that carried no
// numbers at all shows nothing: an engine that has read no tokens is not a
// stalled one.
func speedSummary(s skin, speed provider.Speed) string {
	parts := make([]string, 0, 3)
	if speed.PrefillTokS > 0 {
		parts = append(parts, s.paint(colorStyle(colorPrefill), "p "+rateText(speed.PrefillTokS)))
	}
	if speed.DecodeTokS > 0 {
		parts = append(parts, s.paint(colorStyle(colorDecode), "d "+rateText(speed.DecodeTokS)))
	}
	if len(parts) == 0 {
		return ""
	}
	parts = append(parts, s.dim("tok/s"))

	return strings.Join(parts, " ")
}

// rateText is one tokens-per-second rate: the whole number it stands for, kept
// short so the status line fits a narrow terminal.
func rateText(rate float64) string {
	switch {
	case rate >= 1000:
		return fmt.Sprintf("%.1fk", rate/1000)
	case rate >= 100:
		return fmt.Sprintf("%.0f", rate)
	default:
		return fmt.Sprintf("%.1f", rate)
	}
}

// windowSummary is the share of the model context window that the last compiled
// request took. A window of zero means the model declares no limit, which has no
// percentage to show.
func windowSummary(used float64, window int) string {
	if window <= 0 || used <= 0 {
		return ""
	}
	return fmt.Sprintf("ctx %.0f%%", used*100)
}

// renderReport is the inspector report for the TUI.
func renderReport(report analysis.Report) string {
	return formatReport(report, true)
}

// renderReportPlain is the same report without colors, for line mode.
func renderReportPlain(report analysis.Report) string {
	return formatReport(report, false)
}

// formatReport renders the pre-flight analytics: every section with its share
// of the prompt, the cache identity, the signals with their fixes, and the
// verdict. Nothing is recomputed here, the report is rendered as the core sent
// it.
func formatReport(report analysis.Report, styled bool) string {
	var b strings.Builder

	b.WriteString("\n" + paint(styled, headStyle(), fmt.Sprintf("inspector: model %s", report.ModelID)) + "\n")

	b.WriteString("  sections\n")
	for _, section := range report.Sections {
		label := section.Slot
		if section.Scope != "" {
			label += "/" + section.Scope
		}
		cache := "volatile"
		if section.Cacheable {
			cache = "cacheable"
		}
		fmt.Fprintf(&b, "    %-22s %8d tok %6.1f%%  %-9s %s\n",
			clipped(label, 22), section.Tokens, section.Share*100, cache, shortHash(section.Hash))
	}

	fmt.Fprintf(&b, "  tools      %8d tok %6.1f%%  %d schemas\n",
		report.Tools.Tokens, report.Tools.Share*100, report.Tools.Count)
	for _, tool := range report.Tools.Top {
		fmt.Fprintf(&b, "    %-22s %8d tok\n", clipped(tool.Name, 22), tool.Tokens)
	}

	fmt.Fprintf(&b, "  history    %8d tok %6.1f%%  %d messages\n",
		report.History.Tokens, report.History.Share*100, report.History.Messages)

	fmt.Fprintf(&b, "  cache      prefix %s prev %s hit=%v cacheable %d tok est saved %.4f USD\n",
		shortHash(report.Cache.PrefixHash), shortHash(report.Cache.PrevPrefixHash),
		report.Cache.Hit, report.Cache.CacheableTokens, report.Cache.EstSavedUSD)

	b.WriteString(paint(styled, headStyle(), "  signals") + "\n")
	if len(report.Signals) == 0 {
		b.WriteString("    none\n")
	}
	for _, signal := range report.Signals {
		line := fmt.Sprintf("    [%s] %s %s: %s", signal.Severity, signal.Code, signal.Section, signal.Message)
		b.WriteString(paint(styled, severityStyle(signal.Severity), line) + "\n")
		if signal.Fix != "" {
			fmt.Fprintf(&b, "           fix: %s\n", signal.Fix)
		}
	}

	fmt.Fprintf(&b, "  totals     prompt %d system %d tools %d history %d tail %d window %d used %.1f%% (x%.3f)\n",
		report.Totals.PromptTokens, report.Totals.SystemTokens, report.Totals.ToolsTokens,
		report.Totals.HistoryTokens, report.Totals.TailTokens, report.Totals.ContextWindow,
		report.Totals.WindowUsed*100, report.Totals.TokenFactor)

	verdict := "  verdict    " + report.Verdict + "\n"
	b.WriteString(paint(styled, severityStyle(report.Verdict), verdict))
	return b.String()
}

// renderModels lists the catalog models.
func renderModels(models []provider.Model) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  models (%d)\n", len(models))
	for _, model := range models {
		fmt.Fprintf(&b, "    %-24s provider %-10s context %d\n",
			clipped(model.Display(), 24), clipped(model.Provider, 10), model.ContextWindow)
	}
	return b.String()
}

// renderSettings is the settings report: what the open project runs on and what a
// client can pick, with the two commands that change them.
func renderSettings(data settingsResponse) string {
	var b strings.Builder
	language := data.Language
	if language == "" {
		language = "none"
	}
	fmt.Fprintf(&b, "\n  specialization: %s\n", language)
	fmt.Fprintf(&b, "    %s\n", strings.Join(data.Languages, " | "))
	effort := data.Effort
	if effort == "" {
		effort = "endpoint default"
	}
	fmt.Fprintf(&b, "  reasoning effort: %s\n", effort)
	fmt.Fprintf(&b, "    %s\n", strings.Join(data.Efforts, " | "))
	style := data.Style
	if style == "" {
		style = "restrained"
	}
	fmt.Fprintf(&b, "  change style: %s\n", style)
	fmt.Fprintf(&b, "    %s\n", strings.Join(data.Styles, " | "))
	b.WriteString("  /lang <language> picks a template, /style <style> picks a style, /effort <level> picks an effort")

	return b.String()
}

// renderProjects is the list the project picker answered: the recents of this
// install first, then the directories of the browsed path, each under its own
// heading so the two sources read as two blocks. The path it prints is what
// "/project <path>" opens.
func renderProjects(list projectListResponse) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  projects in %s\n", list.At)
	if len(list.Recent) > 0 {
		b.WriteString("\n  recent\n")
		for _, ref := range list.Recent {
			note := ""
			switch {
			case ref.Active:
				note = "  (open)"
			case !ref.Exists:
				note = "  (missing)"
			}
			fmt.Fprintf(&b, "    %s%s\n", clipped(ref.Path, 62), note)
		}
	}
	if len(list.Dirs) > 0 || list.Parent != "" {
		b.WriteString("\n  directories\n")
	}
	for _, dir := range list.Dirs {
		mark := " "
		if dir.Project {
			mark = "*"
		}
		fmt.Fprintf(&b, "    %s      %s\n", mark, clipped(dir.Path, 66))
	}
	if list.Parent != "" {
		fmt.Fprintf(&b, "    ..      %s\n", list.Parent)
	}
	if len(list.Dirs) == 0 && len(list.Recent) == 0 {
		b.WriteString("    no directories to pick\n")
	}

	return b.String()
}

// renderSessions is the line-mode list of this project's sessions: the number it
// prints is what "/resume <number>" takes, newest session first. The interactive
// UI has no need of it: there the same list opens as a picker the arrows walk.
func renderSessions(sessions []session.Summary) string {
	var b strings.Builder
	fmt.Fprintf(&b, "\n  sessions (%d)\n", len(sessions))
	for i, sess := range sessions {
		active := ""
		if sess.Active {
			active = "  (active)"
		}
		fmt.Fprintf(&b, "    %2d  %s  %5d msg  %-22s %s%s\n",
			i+1, sess.ModifiedAt.Local().Format("2006-01-02 15:04"), sess.Messages,
			clipped(sess.Model, 22), clipped(sess.FirstText, 44), active)
	}
	if len(sessions) > 0 {
		b.WriteString("    /resume <number> opens one\n")
	}

	return b.String()
}

// trimmedLines renders output as at most n lines and marks what is cut, the way
// a tool card previews it.
func trimmedLines(content string, n int) string {
	lines := contentLines(content)
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}

	hidden := len(lines) - n
	return strings.Join(lines[:n], "\n") +
		fmt.Sprintf("\n%s %d more %s", glyphEllipsis, hidden, pluralize(hidden, "line"))
}

// firstLine returns the first line of text, cut to n runes.
func firstLine(text string, n int) string {
	line, _, _ := strings.Cut(text, "\n")
	return clipped(line, n)
}

// clipped shortens s to n runes, marking the cut.
func clipped(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	if n <= 2 {
		return string(runes[:n])
	}
	return string(runes[:n-2]) + ".."
}

// shortHash keeps the leading part of a digest readable.
func shortHash(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12]
}

// paint applies a style only where colors are wanted.
func paint(styled bool, style lipgloss.Style, text string) string {
	if !styled {
		return text
	}
	return style.Render(text)
}

// Styles are built per call: lipgloss styles are values, so this keeps the
// package free of package-level state.

func noticeStyle() lipgloss.Style {
	return colorStyle(colorWarning)
}

func headStyle() lipgloss.Style {
	return colorStyle(colorHeading).Bold(true)
}

func severityStyle(severity string) lipgloss.Style {
	switch severity {
	case analysis.SeverityBlock:
		return colorStyle(colorError).Bold(true)
	case analysis.SeverityWarn:
		return colorStyle(colorWarning)
	case analysis.SeverityInfo:
		return colorStyle(colorLink)
	default:
		return colorStyle(colorSuccess)
	}
}
