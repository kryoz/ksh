package tui

import (
	"fmt"
	"strings"

	tea "github.com/charmbracelet/bubbletea"
)

// The completion menu is bounded: the transcript owns the screen, the menu
// takes only the lines it needs.
const (
	maxMenuItems = 5
	// completionColumn is the width a command name gets in the menu and in
	// /help, so both line up.
	completionColumn = 16
)

// commandSpec is one client-side slash command: the name Tab completes and the
// line /help prints. It is the single source of that list.
type commandSpec struct {
	name string
	args string
	help string
}

// completion is one Tab candidate: the text it writes into the input and the
// note the menu shows beside it.
type completion struct {
	value string
	note  string
}

// menu is the open completion: the candidates and the selected one.
type menu struct {
	items []completion
	index int
}

func (m *menu) open() bool {
	return len(m.items) > 0
}

func (m *menu) close() {
	m.items, m.index = nil, 0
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

// openCompletion completes the slash prefix in the input. One candidate is
// written straight away; several stay open so tab can cycle them.
func (m *Model) openCompletion() {
	text := m.input.Value()
	items := slashCompletions(text)
	if len(items) == 0 {
		m.notice = noMatchNotice(text)
		m.closeMenu()
		return
	}

	m.notice = ""
	if len(items) == 1 {
		m.closeMenu()
		m.applyCompletion(items[0])
		return
	}

	m.menu.items = items
	m.menu.index = 0
	m.applyCompletion(items[0])
	m.layout()
}

// cycleCompletion moves the menu to its next candidate and rewrites the input.
func (m *Model) cycleCompletion() {
	m.menu.cycle()
	m.applyCompletion(m.menu.selected())
}

// acceptCompletion keeps the selected candidate in the input and closes the
// menu: enter completes the text, a second enter submits it.
func (m *Model) acceptCompletion() tea.Cmd {
	m.closeMenu()
	return nil
}

// applyCompletion writes a candidate over the slash prefix, keeping the
// arguments the user has already typed.
func (m *Model) applyCompletion(item completion) {
	_, args, _ := strings.Cut(m.input.Value(), " ")
	value := item.value
	if args != "" && !strings.HasSuffix(value, " ") {
		value += " "
	}
	m.input.SetValue(value + args)
	m.input.CursorEnd()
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
// from it and /help prints it, so the two cannot drift apart. The order is the
// order the menu lists them in.
func commandSpecs() []commandSpec {
	return []commandSpec{
		{name: "inspector", help: "cached prompt, layers, analytics"},
		{name: "model", args: "<id>", help: "switch the model"},
		{name: "models", help: "list the model catalog"},
		{name: "bash", args: "<command>", help: "run a shell command"},
		{name: "new", help: "start a fresh session"},
		{name: "resume", args: "<n>", help: "resume a saved session"},
		{name: "abort", help: "stop the running turn"},
		{name: "help", help: "show this list"},
		{name: "quit", help: "quit ksh"},
	}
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
