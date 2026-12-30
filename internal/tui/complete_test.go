package tui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/session"
)

// TestSlashCompletions pins the matching rules Tab uses: the slash prefix is
// what grows, arguments are left alone, and a prefix nothing matches yields
// nothing.
func TestSlashCompletions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		text   string
		want   []string
		notice string
	}{
		{name: "empty slash lists every command", text: "/", want: []string{"/inspector", "/model ", "/models", "/effort ", "/bash ", "/rtk ", "/doctor ", "/remember ", "/memory", "/research ", "/skills ", "/lang ", "/style ", "/project ", "/usage", "/advisor ", "/compact", "/new", "/resume ", "/fork ", "/delete ", "/delete-all", "/abort", "/help", "/quit"}},
		{name: "prefix narrows the list", text: "/mo", want: []string{"/model ", "/models"}},
		{name: "exact name keeps the longer one", text: "/model", want: []string{"/model ", "/models"}},
		{name: "typed arguments are not part of the prefix", text: "/model gpt-4o", want: []string{"/model ", "/models"}},
		{name: "matching ignores case", text: "/MO", want: []string{"/model ", "/models"}},
		{name: "unique prefix completes to one", text: "/insp", want: []string{"/inspector"}},
		{name: "style completes to one", text: "/sty", want: []string{"/style "}},
		{name: "no command matches", text: "/frobnicate", want: nil, notice: "no command matches /frobnicate"},
		{name: "plain text is not completed", text: "hello", want: nil, notice: "tab completes slash commands: type / first"},
		{name: "a second line is not completed", text: "hi\n/mo", want: nil, notice: "tab completes slash commands: type / first"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			items := slashCompletions(test.text)
			if len(items) == 0 {
				if test.want != nil {
					t.Fatalf("no completions for %q, want %v", test.text, test.want)
				}
				if got := noMatchNotice(test.text); !strings.Contains(got, test.notice) {
					t.Fatalf("notice for %q = %q, want it to say %q", test.text, got, test.notice)
				}
				return
			}
			if test.want == nil {
				t.Fatalf("completions for %q = %v, want none", test.text, items)
			}

			got := make([]string, 0, len(items))
			for _, item := range items {
				got = append(got, item.value)
			}
			if strings.Join(got, "|") != strings.Join(test.want, "|") {
				t.Fatalf("completions for %q = %v, want %v", test.text, got, test.want)
			}
		})
	}
}

// TestTabCompletesAndCycles drives the keys: tab completes a unique command,
// tab on an ambiguous prefix opens the menu and cycles it, enter keeps the
// completion without submitting it, escape closes the menu.
func TestTabCompletesAndCycles(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		keys     []tea.KeyMsg
		wantText string
		wantOpen bool
	}{
		{
			name:     "unique prefix completes",
			input:    "/insp",
			keys:     []tea.KeyMsg{keyMsg("tab")},
			wantText: "/inspector",
		},
		{
			name:     "ambiguous prefix opens the menu",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab")},
			wantText: "/model ",
			wantOpen: true,
		},
		{
			name:     "tab cycles the menu",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("tab")},
			wantText: "/models",
			wantOpen: true,
		},
		{
			name:     "shift+tab cycles back, wrapping around",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("shift+tab")},
			wantText: "/models",
			wantOpen: true,
		},
		{
			name:     "arrows move the selection",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("down")},
			wantText: "/models",
			wantOpen: true,
		},
		{
			name:     "enter keeps the completion",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("enter")},
			wantText: "/model ",
		},
		{
			name:     "escape closes the menu",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("esc")},
			wantText: "/model ",
		},
		{
			name:     "typing closes the menu and inserts",
			input:    "/mo",
			keys:     []tea.KeyMsg{keyMsg("tab"), keyMsg("d")},
			wantText: "/model d",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			m.input.SetValue(test.input)

			for _, msg := range test.keys {
				updated, command := m.Update(msg)
				m = updated.(Model)
				if command != nil {
					if msg.String() == "d" {
						continue // the input's own cursor command
					}
					t.Fatalf("%s: key %s must not send a command", test.name, msg)
				}
			}

			if m.input.Value() != test.wantText {
				t.Fatalf("input = %q, want %q", m.input.Value(), test.wantText)
			}
			if m.menu.open() != test.wantOpen {
				t.Fatalf("menu open = %v, want %v", m.menu.open(), test.wantOpen)
			}
			select {
			case line := <-h.commands:
				t.Fatalf("%s: keys must not reach the backend, sent %q", test.name, line)
			default:
			}
		})
	}
}

// TestTabOnNoMatchNotifies keeps the key from failing silently.
func TestTabOnNoMatchNotifies(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("/frobnicate")

	updated, _ := m.Update(keyMsg("tab"))
	m = updated.(Model)

	if !strings.Contains(m.notice, "frobnicate") {
		t.Fatalf("notice = %q, want it to name the prefix that matched nothing", m.notice)
	}
	select {
	case line := <-h.commands:
		t.Fatalf("tab must not reach the backend, sent %q", line)
	default:
	}
}

// TestMenuTakesLinesFromTheTranscript pins the layout rule: the input and the
// status bar never move, the menu eats transcript lines.
func TestMenuTakesLinesFromTheTranscript(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	before := m.viewport.Height

	m.input.SetValue("/mo")
	updated, _ := m.Update(keyMsg("tab"))
	m = updated.(Model)

	if !m.menu.open() {
		t.Fatal("tab on an ambiguous prefix must open the menu")
	}
	if want := before - m.menuHeight(); m.viewport.Height != want {
		t.Fatalf("viewport height = %d, want %d: the menu must take its lines from the transcript",
			m.viewport.Height, want)
	}

	updated, _ = m.Update(keyMsg("esc"))
	m = updated.(Model)
	if m.viewport.Height != before {
		t.Fatalf("viewport height = %d after closing the menu, want %d", m.viewport.Height, before)
	}
}

// TestMenuRenderIsBounded checks the menu caps its height and names every
// candidate with its note.
func TestMenuRenderIsBounded(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.input.SetValue("/")

	updated, _ := m.Update(keyMsg("tab"))
	m = updated.(Model)

	got := renderMenu(m.menu, false)
	lines := strings.Split(got, "\n")
	if len(lines) > maxMenuItems+2 {
		t.Fatalf("menu is %d lines, want at most %d:\n%s", len(lines), maxMenuItems+2, got)
	}
	if !strings.Contains(got, "/model ") || !strings.Contains(got, "switch the model") {
		t.Fatalf("menu = %q, want the command names with their notes", got)
	}
	// The marker counts what the bounded menu hides, so it follows the table.
	marker := fmt.Sprintf("+%d more", len(commandSpecs())-maxMenuItems)
	if !strings.Contains(got, marker) {
		t.Fatalf("menu = %q, want the hidden-count marker %q", got, marker)
	}
}

// TestHelpListsTheCompletedCommands keeps /help and Tab completion in one table.
func TestHelpListsTheCompletedCommands(t *testing.T) {
	t.Parallel()

	help := helpText()
	for _, spec := range commandSpecs() {
		if !strings.Contains(help, "/"+spec.name) {
			t.Fatalf("help is missing /%s:\n%s", spec.name, help)
		}
	}
	if !strings.Contains(help, "tab") {
		t.Fatalf("help is missing the tab key:\n%s", help)
	}
}

// keyMsg is one key press by the name the bindings use.
func keyMsg(name string) tea.KeyMsg {
	switch name {
	case "tab":
		return tea.KeyMsg{Type: tea.KeyTab}
	case "shift+tab":
		return tea.KeyMsg{Type: tea.KeyShiftTab}
	case "enter":
		return tea.KeyMsg{Type: tea.KeyEnter}
	case "esc":
		return tea.KeyMsg{Type: tea.KeyEscape}
	case "up":
		return tea.KeyMsg{Type: tea.KeyUp}
	case "down":
		return tea.KeyMsg{Type: tea.KeyDown}
	case "ctrl+c":
		return tea.KeyMsg{Type: tea.KeyCtrlC}
	case "ctrl+g":
		return tea.KeyMsg{Type: tea.KeyCtrlG}
	default:
		return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(name)}
	}
}

// TestSessionPickerDeletes pins the delete picker: enter names the row first and
// takes it on the second press, and the menu keeps the row between the two.
func TestSessionPickerDeletes(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.openSessionPicker([]session.Summary{{Path: "/tmp/one.jsonl", FirstText: "one"}})
	m.menu.deleting = true

	m.acceptCompletion()
	if !strings.Contains(m.notice, "one.jsonl") {
		t.Fatalf("notice = %q, want the row named for confirmation", m.notice)
	}
	if !m.menu.open() {
		t.Fatal("the picker closed, want it to keep the row for the second press")
	}

	m.acceptCompletion()
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdDeleteSession {
		t.Fatalf("command = %q, want delete_session", command.Type)
	}
	if !strings.Contains(string(command.Params), "/tmp/one.jsonl") {
		t.Fatalf("params = %s, want the row's path", command.Params)
	}
}

// TestSessionPickerOpens pins the resume picker: enter opens the row it selects.
func TestSessionPickerOpens(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.openSessionPicker([]session.Summary{{Path: "/tmp/one.jsonl", FirstText: "one"}})

	m.acceptCompletion()
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdResumeSession {
		t.Fatalf("command = %q, want resume_session", command.Type)
	}
}

// TestForkPickerForks pins the fork picker: the last message is left out (there
// is nothing after it to delete), the first enter names the message, and the
// second sends fork_session for it.
func TestForkPickerForks(t *testing.T) {
	t.Parallel()

	m, h := newTestModel(t)
	m.openForkPicker([]protocol.Message{
		{Role: "user", Content: "first", EntryID: "entry-1"},
		{Role: "assistant", Content: "second", EntryID: "entry-2"},
		{Role: "user", Content: "tip", EntryID: "entry-3"},
	})
	if len(m.menu.items) != 2 {
		t.Fatalf("fork picker items = %d, want 2 (tip excluded)", len(m.menu.items))
	}
	if len(m.forkTargets) != 2 || m.forkTargets[0] != "entry-1" {
		t.Fatalf("forkTargets = %v, want entry-1 first", m.forkTargets)
	}
	m.acceptCompletion()
	if !strings.Contains(m.notice, "press enter again") {
		t.Fatalf("notice = %q, want the confirmation ask", m.notice)
	}
	if !m.menu.open() {
		t.Fatal("the picker closed, want it to keep the row for the second press")
	}
	m.acceptCompletion()
	command := h.nextCommandDecoded(t)
	if command.Type != protocol.CmdForkSession {
		t.Fatalf("command = %q, want fork_session", command.Type)
	}
	if !strings.Contains(string(command.Params), `"entry_id":"entry-1"`) {
		t.Fatalf("params = %s, want entry-1", command.Params)
	}
}
