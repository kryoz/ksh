package tui

import (
	"fmt"
	"sort"
	"strings"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/session"
)

// The completion menu is bounded: the transcript owns the screen, the menu
// takes only the lines it needs.
const (
	maxMenuItems = 5
	// completionColumn is the width a command name gets in the menu and in
	// /help, so both line up.
	completionColumn = 16
	// fileColumn is the width a file candidate gets: a path needs more room
	// than a command name.
	fileColumn = 40
	// sessionColumn is the width a picker row gets: it carries the date and the
	// message count, which is wider than a command name and narrower than a path.
	sessionColumn = 26
	// maxFileCompletions caps the ranked file candidates a menu can walk
	// through: the menu shows a window of them, and an unbounded list would
	// cost a copy per keystroke.
	maxFileCompletions = 200

	// mentionPrefix starts a file mention in the draft.
	mentionPrefix = "@"
)

// commandSpec is one client-side slash command: the name Tab completes and the
// line /help prints. It is the single source of that list.
type commandSpec struct {
	name string
	args string
	help string
}

// completion is one Tab candidate: the text it writes into the input, the note
// the menu shows beside it, and the rank that ordered it.
type completion struct {
	value string
	note  string
	score int
	// path is the session file a picker row opens. It is empty for a completion,
	// which writes text and never opens a file.
	path string
}

// menu is the open completion: the candidates and the selected one. A file
// menu replaces the @ token of the draft, a command menu the command word.
type menu struct {
	items []completion
	index int
	// file marks a file mention, whose candidates replace the trailing token.
	file bool
	// sessions marks the session picker: its rows open a session file and never
	// touch the draft, so enter switches the conversation instead of completing.
	sessions bool
	// deleting marks the picker /delete opened: its enter removes the selected
	// row, so the same key does the opposite of what the resume picker does.
	deleting bool
	// forking marks the picker /fork opened: its rows are messages of the open
	// session, and enter forks from the selected one.
	forking bool
}

func (m *menu) open() bool {
	return len(m.items) > 0
}

func (m *menu) close() {
	m.items, m.index = nil, 0
	m.file = false
	m.sessions = false
	m.deleting = false
	m.forking = false
}

func (m *menu) selected() completion {
	return m.items[m.index]
}

func (m *menu) cycle() {
	m.set(m.index + 1)
}

func (m *menu) up() {
	m.set(m.index - 1)
}

func (m *menu) down() {
	m.set(m.index + 1)
}

// set selects one index, wrapping around both ends.
func (m *menu) set(index int) {
	m.index = (index%len(m.items) + len(m.items)) % len(m.items)
}

// openCompletion completes the word the draft ends with: a slash command, an @
// file mention, or nothing at all, which is what makes the key say so. It
// returns the command that starts the file index when tab is the first key to
// ask for it.
func (m *Model) openCompletion() tea.Cmd {
	text := m.input.Value()

	if mention, ok := fileMentionAtText(text); ok {
		return m.openFileCompletion(mention)
	}

	items := slashCompletions(text)
	if len(items) == 0 {
		m.notice = noMatchNotice(text)
		m.closeMenu()

		return nil
	}

	m.notice = ""
	if len(items) == 1 {
		m.closeMenu()
		m.applyCompletion(items[0])

		return nil
	}

	m.menu.items = items
	m.menu.index = 0
	m.applyCompletion(items[0])
	m.layout()

	return nil
}

// openFileCompletion completes an @ token against the project files. The list
// is loaded once, in the background: a first tab on a big repo says it is
// indexing, and the menu opens when the walk is done.
func (m *Model) openFileCompletion(mention mention) tea.Cmd {
	if len(m.files) == 0 {
		if m.filesFailed != "" {
			m.notice = "file completion is off: " + m.filesFailed
			m.closeMenu()

			return nil
		}
		if m.loadFiles == nil {
			m.notice = "file completion needs a project root"
			m.closeMenu()

			return nil
		}
		if m.filesLoading {
			m.notice = "indexing the project files for @ completion"

			return nil
		}

		m.filesLoading = true
		m.notice = "indexing the project files for @ completion"

		return filesCmd(m.loadFiles)
	}

	items := fileCompletions(m.files, mention)
	if len(items) == 0 {
		m.notice = fmt.Sprintf("no file matches %s%s", mentionPrefix, mention.prefix)
		m.closeMenu()

		return nil
	}

	m.notice = ""
	m.menu.file = true
	m.menu.items = items
	m.menu.index = 0
	m.applyCompletion(items[0])
	m.layout()

	return nil
}

// openSessionPicker turns the session list of this project into the picker: one
// row per file, newest first, the active one marked in its note. An empty list
// is a notice, not a menu with no rows to walk.
func (m *Model) openSessionPicker(sessions []session.Summary) {
	m.closeMenu()
	if len(sessions) == 0 {
		m.notice = "no sessions for this project yet"

		return
	}

	items := make([]completion, 0, len(sessions))
	for _, sess := range sessions {
		note := strings.TrimSpace(oneLine(sess.Model, 22) + " " + sess.FirstText)
		if sess.Active {
			note += " (active)"
		}
		items = append(items, completion{
			value: fmt.Sprintf("%s  %5d msg",
				sess.ModifiedAt.Local().Format("2006-01-02 15:04"), sess.Messages),
			note: note,
			path: sess.Path,
		})
	}

	m.notice = ""
	m.menu.sessions = true
	m.menu.items = items
	m.menu.index = 0
	m.layout()
}

// openForkPicker turns the history into a picker of messages to fork from: one
// row per message that carries an entry id, newest last, the last message left
// out because there is nothing after it to delete. The entry ids are cached
// in forkTargets, so "/fork <number>" resolves against the list just shown.
func (m *Model) openForkPicker(messages []protocol.Message) {
	m.closeMenu()
	m.forkTargets = nil
	items := make([]completion, 0, len(messages))
	for _, msg := range messages[:max(0, len(messages)-1)] {
		if msg.EntryID == "" {
			continue
		}
		m.forkTargets = append(m.forkTargets, msg.EntryID)
		items = append(items, completion{
			value: fmt.Sprintf("#%d %s", len(m.forkTargets), msg.Role),
			note:  oneLine(msg.Content, 60),
			path:  msg.EntryID,
		})
	}
	if len(items) == 0 {
		m.notice = "nothing to fork from: the session has no message to rewind to"
		return
	}
	m.notice = ""
	m.menu.sessions = true
	m.menu.forking = true
	m.menu.items = items
	m.menu.index = 0
	m.layout()
}

// forkPickedMessage forks from the message the picker selects: the first enter
// only names it, the second sends the fork, like the delete picker.
func (m *Model) forkPickedMessage() tea.Cmd {
	entryID := m.menu.selected().path
	if entryID == "" {
		m.notice = "the selected row is not a message"
		return nil
	}
	if m.pendingFork != entryID {
		m.pendingFork = entryID
		m.notice = "press enter again to fork from this message: history after it will be deleted"
		return nil
	}
	m.pendingFork = ""
	m.closeMenu()
	m.send(protocol.CmdForkSession, pendingForkSession, protocol.ForkSessionParams{EntryID: entryID})
	m.notice = "forking the session"
	return nil
}

// cycleCompletion moves the menu to its next candidate and rewrites the input.
func (m *Model) cycleCompletion() {
	m.menu.cycle()
	m.applyCompletion(m.menu.selected())
}

// acceptCompletion keeps the selected candidate in the input and closes the
// menu: enter completes the text, a second enter submits it. On the session
// picker enter is the choice itself, so it opens the selected session, or removes
// it when the picker /delete opened.
func (m *Model) acceptCompletion() tea.Cmd {
	if m.menu.forking {
		return m.forkPickedMessage()
	}
	if m.menu.sessions {
		if m.menu.deleting {
			return m.deletePickedSession()
		}

		return m.openPickedSession()
	}
	m.closeMenu()

	return nil
}

// deletePickedSession removes the session the picker selects. The row is named
// first and taken on the second enter: a session file is a history nobody can
// rebuild, and the menu stays open on the row so the second press has it.
func (m *Model) deletePickedSession() tea.Cmd {
	path := m.menu.selected().path
	if path == "" {
		m.notice = "the selected row is not a session file"

		return nil
	}

	m.deleteSessionPath(path, "press enter again to delete ")

	return nil
}

// openPickedSession opens the session the picker selects: the menu closes, the
// switch runs, and its response replaces the transcript with the conversation
// of the file that was opened.
func (m *Model) openPickedSession() tea.Cmd {
	path := m.menu.selected().path
	m.closeMenu()
	if path == "" {
		m.notice = "the selected row is not a session file"

		return nil
	}

	m.send(protocol.CmdResumeSession, pendingResumeSession, protocol.ResumeSessionParams{Path: path})
	m.notice = "resuming a session"

	return nil
}

// applyCompletion writes a candidate over the token being completed: the @ path
// for a file mention, the command word for a slash command, whose arguments stay.
func (m *Model) applyCompletion(item completion) {
	if m.menu.sessions {
		// A picker row names a session, it is not text to write: the draft the
		// user typed stays exactly as it was.
		return
	}
	if m.menu.file {
		// The token is the draft's last word, which is what the menu completes:
		// cycling a candidate re-reads it, because the first completion already
		// changed the text the menu was opened on.
		from, to := trailingToken(m.input.Value())
		m.setDraft(replaceRange(m.input.Value(), from, to, item.value))

		return
	}

	_, args, _ := strings.Cut(m.input.Value(), " ")
	value := item.value
	if args != "" && !strings.HasSuffix(value, " ") {
		value += " "
	}

	m.setDraft(value + args)
}

// setDraft writes a whole new draft and puts the cursor at its end, where a
// completed token leaves the user typing.
func (m *Model) setDraft(value string) {
	m.input.SetValue(value)
	m.input.CursorEnd()
	m.syncMode()
	m.layout()
}

// closeMenu hides the menu and gives its lines back to the transcript.
func (m *Model) closeMenu() {
	if !m.menu.open() {
		return
	}
	m.menu.close()
	m.layout()
}

// menuHeight is how many lines the open menu takes, its header included.
func (m Model) menuHeight() int {
	if !m.menu.open() {
		return 0
	}
	lines := min(len(m.menu.items), maxMenuItems)
	if len(m.menu.items) > maxMenuItems {
		lines++
	}
	return lines + 1
}

// commandSpecs is the single table of client-side slash commands: Tab completes
// from it and /help prints it, so the two cannot drift apart. The table is the
// protocol's, so a terminal and a web client list the same commands.
func commandSpecs() []commandSpec {
	specs := protocol.SlashCommands()
	out := make([]commandSpec, 0, len(specs))
	for _, spec := range specs {
		out = append(out, commandSpec{name: spec.Name, args: spec.Args, help: spec.Help})
	}

	return out
}

// slashCompletions returns the candidates for the slash prefix of text. Only a
// first line that starts with "/" is a command: typed arguments stay where they
// are and are re-appended by applyCompletion, and text carrying a newline is a
// message the user is writing, not a command they are completing.
func slashCompletions(text string) []completion {
	if !isSlashPrefix(text) {
		return nil
	}
	want := strings.ToLower(commandPrefix(text))

	var items []completion
	for _, spec := range commandSpecs() {
		if !strings.HasPrefix(strings.ToLower("/"+spec.name), want) {
			continue
		}
		value := "/" + spec.name
		if spec.args != "" {
			value += " "
		}
		items = append(items, completion{value: value, note: spec.help})
	}

	return items
}

// noMatchNotice explains an empty completion, naming the prefix so the user sees
// what the key made of their text.
func noMatchNotice(text string) string {
	if isSlashPrefix(text) {
		return fmt.Sprintf("no command matches %s", commandPrefix(text))
	}

	return "tab completes slash commands: type / first"
}

// isSlashPrefix reports whether the input is a command line Tab can complete.
func isSlashPrefix(text string) bool {
	return strings.HasPrefix(text, "/") && !strings.ContainsRune(text, '\n')
}

// commandPrefix is the command word of an input line, without its arguments.
func commandPrefix(text string) string {
	prefix, _, _ := strings.Cut(text, " ")

	return prefix
}

// mention is an @ file token in the draft: the path typed inside it.
type mention struct {
	prefix string
}

// fileMentionAtText finds the @ token the draft ends with. Only a trailing
// token counts: a completed path must not rewrite text the user has moved on
// from, and a draft carrying a newline is prose, not a path.
func fileMentionAtText(text string) (mention, bool) {
	if strings.Contains(text, "\n") {
		return mention{}, false
	}

	token := string(trailingRunes(text))
	if !strings.HasPrefix(token, mentionPrefix) {
		return mention{}, false
	}

	return mention{prefix: strings.TrimPrefix(token, mentionPrefix)}, true
}

// trailingToken is the rune range of the draft's last word: the @ token the
// file menu replaces.
func trailingToken(text string) (int, int) {
	runes := []rune(text)

	return len(runes) - len(trailingRunes(text)), len(runes)
}

// trailingRunes are the runes of the draft's last word.
func trailingRunes(text string) []rune {
	runes := []rune(text)
	start := 0
	for index := len(runes) - 1; index >= 0; index-- {
		if runes[index] == ' ' || runes[index] == '\t' {
			start = index + 1

			break
		}
	}

	return runes[start:]
}

// fileCompletions ranks the project files against an @ prefix: a path that
// starts with it beats one that merely contains it, and a subsequence match
// ranks last. The menu lists at most maxMenuItems rows, so the ranking is what
// decides what a short prefix shows.
func fileCompletions(files []string, m mention) []completion {
	var ranked []completion

	for _, path := range files {
		score := pathScore(m.prefix, path)
		if score == 0 {
			continue
		}

		value := mentionPrefix + path
		if strings.HasSuffix(m.prefix, "/") {
			// A folder prefix completes what is below it, keeping the folder:
			// the token is replaced whole, so dropping the prefix would erase
			// the directory the user typed.
			value = mentionPrefix + m.prefix + strings.TrimPrefix(path, m.prefix)
		}

		ranked = append(ranked, completion{value: value, note: path, score: score})
	}

	sort.SliceStable(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}

		return ranked[i].note < ranked[j].note
	})
	if len(ranked) > maxFileCompletions {
		ranked = ranked[:maxFileCompletions]
	}

	return ranked
}

// pathScore is the match rank of a prefix against a path: 3 for a path that
// starts with it, 2 for one that contains it, 1 for a subsequence match, 0 for
// no match at all.
func pathScore(prefix, path string) int {
	if prefix == "" {
		return 1
	}

	target := strings.ToLower(path)
	needle := strings.ToLower(prefix)
	switch {
	case strings.HasPrefix(target, needle):
		return 3
	case strings.Contains(target, needle):
		return 2
	}

	at := 0
	for _, r := range target {
		if at < len(needle) && r == rune(needle[at]) {
			at++
		}
	}
	if at == len(needle) {
		return 1
	}

	return 0
}

// replaceRange swaps the runes of [from, to) for value.
func replaceRange(text string, from, to int, value string) string {
	runes := []rune(text)
	from = max(0, min(from, len(runes)))
	to = max(from, min(to, len(runes)))

	return string(runes[:from]) + value + string(runes[to:])
}
