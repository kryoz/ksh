package tui

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

// TestInputModeOf pins the shorthand prefixes: "!" is a shell command, "=>" and
// "->" are a queued follow-up, and everything else is a prompt.
func TestInputModeOf(t *testing.T) {
	t.Parallel()

	tests := []struct {
		text string
		want inputMode
	}{
		{text: "explain this", want: modePrompt},
		{text: "/model gpt", want: modePrompt},
		{text: "!ls -la", want: modeBash},
		{text: "  ! git status", want: modeBash},
		{text: "=> run the tests", want: modeQueue},
		{text: "-> and the lint", want: modeQueue},
		{text: "a => b is an arrow", want: modePrompt},
	}

	for _, test := range tests {
		if got := inputModeOf(test.text); got != test.want {
			t.Fatalf("inputModeOf(%q) = %v, want %v", test.text, got, test.want)
		}
	}
}

// TestShorthandBodies checks what each shorthand carries and what escape leaves
// behind: the prefix goes, the text stays.
func TestShorthandBodies(t *testing.T) {
	t.Parallel()

	if got := bashCommand("!go test ./..."); got != "go test ./..." {
		t.Fatalf("bashCommand = %q", got)
	}
	if got := queueBody("=>\n1. run tests\n2. run lint"); got != "1. run tests\n2. run lint" {
		t.Fatalf("queueBody = %q", got)
	}
	if got := stripModePrefix("!  git status"); got != "git status" {
		t.Fatalf("stripModePrefix = %q", got)
	}
	if got := stripModePrefix("plain text"); got != "plain text" {
		t.Fatalf("stripModePrefix on a prompt = %q", got)
	}
}

// TestDraftLinesKeepsTheComposerSmall pins the growth: the form takes the
// draft's lines, never fewer than one and never more than the cap.
func TestDraftLinesKeepsTheComposerSmall(t *testing.T) {
	t.Parallel()

	tests := []struct {
		lines int
		want  int
	}{
		{lines: 1, want: 1},
		{lines: 3, want: 3},
		{lines: maxComposerLines, want: maxComposerLines},
		{lines: maxComposerLines + 4, want: maxComposerLines},
	}

	for _, test := range tests {
		if got := draftLines(test.lines); got != test.want {
			t.Fatalf("draftLines(%d) = %d, want %d", test.lines, got, test.want)
		}
	}
}

// TestComposerGrowsWithTheDraft pins the layout rule: the form takes the draft's
// lines and the transcript gives the same number back.
func TestComposerGrowsWithTheDraft(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	empty := m.viewport.Height

	m.input.SetValue("one\ntwo\nthree")
	m.layout()

	if m.composerHeight() != draftLines(3)+composerFrameLines {
		t.Fatalf("composer height = %d, want the draft's lines plus the frame", m.composerHeight())
	}
	if want := empty - 2; m.viewport.Height != want {
		t.Fatalf("viewport height = %d, want %d: the two new lines come from the transcript",
			m.viewport.Height, want)
	}

	view := m.composerView()
	if lines := strings.Count(view, "\n") + 1; lines != m.composerHeight() {
		t.Fatalf("composer view is %d lines, the layout budgeted %d:\n%s", lines, m.composerHeight(), view)
	}
}

// TestNewlineKeyGrowsTheDraft pins the key the composer inserts a newline on:
// shift+enter reaches the input as ctrl+j, the byte the binding listens for.
func TestNewlineKeyGrowsTheDraft(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("one")
	before := m.composerHeight()

	updated, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlJ})
	got := updated.(Model)
	if got.input.Value() != "one\n" {
		t.Fatalf("draft = %q, want a newline appended", got.input.Value())
	}
	if got.composerHeight() != before+1 {
		t.Fatalf("composer rows = %d, want %d", got.composerHeight(), before+1)
	}
}

// TestHintLineStaysOneLine keeps the hint strip from wrapping: a second row
// would make the form taller than the layout paid for.
func TestHintLineStaysOneLine(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 40, Height: 24})

	view := m.composerView()
	lines := strings.Split(view, "\n")
	if len(lines) != m.composerHeight() {
		t.Fatalf("composer view is %d lines, the layout budgeted %d:\n%s", len(lines), m.composerHeight(), view)
	}
	for _, line := range lines {
		if got := ansi.StringWidth(line); got != 40 {
			t.Fatalf("composer row is %d cells wide in a 40 column terminal, want the frame to fit:\n%s", got, view)
		}
	}
}

// TestHistoryRecall drives the arrows: up walks the submitted drafts, down
// returns to the text the user was typing.
func TestHistoryRecall(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.history.push("first draft")
	m.history.push("second draft")

	m.input.SetValue("work in progress")
	m.recallHistory(true)
	if m.input.Value() != "second draft" {
		t.Fatalf("after up = %q, want the newest draft", m.input.Value())
	}

	m.recallHistory(true)
	if m.input.Value() != "first draft" {
		t.Fatalf("after the second up = %q, want the older draft", m.input.Value())
	}

	m.recallHistory(true)
	if m.input.Value() != "first draft" {
		t.Fatalf("up at the oldest entry = %q, want it to stay", m.input.Value())
	}

	m.recallHistory(false)
	m.recallHistory(false)
	if m.input.Value() != "work in progress" {
		t.Fatalf("after walking down = %q, want the text typed before the browse", m.input.Value())
	}
	if m.history.browsing() {
		t.Fatal("the browse must end at the stash")
	}
}

// TestHistoryIgnoresEmptyAndRepeat keeps the arrows from walking through blank
// and doubled entries.
func TestHistoryIgnoresEmptyAndRepeat(t *testing.T) {
	t.Parallel()

	var h history
	h.index = -1
	h.push("")
	h.push("same")
	h.push("same")
	h.push("next")

	if len(h.entries) != 2 {
		t.Fatalf("entries = %v, want the empty draft and the repeat dropped", h.entries)
	}
}

// TestSubmitModes sends each shorthand down its own path: the shell draft
// becomes a bash command, the queue draft a follow-up prompt, plain text a
// prompt with no mode.
func TestSubmitModes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		draft    string
		wantType string
		wantMode string
	}{
		{name: "prompt", draft: "explain this", wantType: "prompt", wantMode: ""},
		{name: "shell", draft: "!ls -la", wantType: "bash", wantMode: ""},
		{name: "queue", draft: "=> run the tests", wantType: "prompt", wantMode: "follow_up"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, h := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			m.input.SetValue(test.draft)
			m.syncMode()
			m.submit()

			command := h.nextCommandDecoded(t)
			if command.Type != test.wantType {
				t.Fatalf("command = %q, want %q", command.Type, test.wantType)
			}

			var params map[string]any
			if err := json.Unmarshal(command.Params, &params); err != nil {
				t.Fatalf("decoding params: %v", err)
			}
			if mode, _ := params["mode"].(string); mode != test.wantMode {
				t.Fatalf("mode = %q, want %q", mode, test.wantMode)
			}

			body, _ := params["message"].(string)
			if strings.HasPrefix(body, "!") || strings.HasPrefix(body, "=>") {
				t.Fatalf("message = %q, want the shorthand prefix stripped", body)
			}
			if m.input.Value() != "" {
				t.Fatalf("input = %q, want it cleared", m.input.Value())
			}
			if len(m.history.entries) == 0 {
				t.Fatal("a submitted draft must be recallable from the history")
			}
		})
	}
}

// TestCtrlCClearsTheDraftThenQuits pins the order: a typed draft is cleared
// first and stays reachable, only an empty input quits.
func TestCtrlCClearsTheDraftThenQuits(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("half written thought")

	updated, _ := m.Update(keyMsg("ctrl+c"))
	m = updated.(Model)

	if m.input.Value() != "" {
		t.Fatalf("input = %q, want the draft cleared", m.input.Value())
	}
	if m.quitting {
		t.Fatal("ctrl+c on a non-empty draft must not quit")
	}
	if len(m.history.entries) == 0 {
		t.Fatal("the cleared draft must be recallable")
	}
	m.recallHistory(true)
	if m.input.Value() != "half written thought" {
		t.Fatalf("recalled = %q, want the cleared draft back", m.input.Value())
	}

	// The recalled draft is text again, so the key clears it before it quits.
	updated, _ = m.Update(keyMsg("ctrl+c"))
	m = updated.(Model)
	if m.quitting {
		t.Fatal("ctrl+c on a recalled draft must clear it, not quit")
	}

	updated, _ = m.Update(keyMsg("ctrl+c"))
	m = updated.(Model)
	if !m.quitting {
		t.Fatal("ctrl+c on an empty input must quit")
	}
}

// TestEscapeLeavesTheMode keeps a mistyped prefix from costing the text: escape
// drops the prefix and the draft stays editable.
func TestEscapeLeavesTheMode(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.input.SetValue("!git status")
	m.syncMode()

	updated, _ := m.Update(keyMsg("esc"))
	m = updated.(Model)

	if m.input.Value() != "git status" {
		t.Fatalf("input = %q, want the prefix dropped and the text kept", m.input.Value())
	}
	if m.mode != modePrompt {
		t.Fatalf("mode = %v, want the prompt mode after leaving the shell mode", m.mode)
	}
}

// TestFileMentionCompletion completes an @ token against the project files,
// ranking a path that starts with the prefix above one that only contains it.
func TestFileMentionCompletion(t *testing.T) {
	t.Parallel()

	files := []string{
		"internal/tui/model.go",
		"internal/tui/composer.go",
		"docs/model.md",
		"README.md",
	}

	mention, ok := fileMentionAtText("look at @internal/tui/mo")
	if !ok {
		t.Fatal("the draft must be read as a file mention")
	}

	items := fileCompletions(files, mention)
	if len(items) == 0 {
		t.Fatal("no completions for the prefix")
	}
	if items[0].value != "@internal/tui/model.go" {
		t.Fatalf("first candidate = %q, want the path that starts with the prefix", items[0].value)
	}

	if _, ok := fileMentionAtText("read model.go first"); ok {
		t.Fatal("a plain word is not a file mention")
	}
	if _, ok := fileMentionAtText("prose with @a token\nthen more"); ok {
		t.Fatal("a draft carrying a newline is prose, not a path")
	}
}

// TestFolderPrefixCompletion keeps the typed directory in the completed value:
// the token is replaced whole, so a dropped prefix would erase it.
func TestFolderPrefixCompletion(t *testing.T) {
	t.Parallel()

	mention, _ := fileMentionAtText("@internal/tui/")
	items := fileCompletions([]string{"internal/tui/model.go", "internal/app/app.go"}, mention)
	if len(items) == 0 {
		t.Fatal("a folder prefix must complete the tree below it")
	}
	if items[0].value != "@internal/tui/model.go" {
		t.Fatalf("candidate = %q, want the folder kept", items[0].value)
	}
}

// TestTabOnFileMentionOpensTheMenu drives the key: tab on an @ token opens the
// file menu, and the chosen candidate replaces only the token.
func TestTabOnFileMentionOpensTheMenu(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.files = []string{"internal/tui/model.go", "internal/tui/view.go"}
	m.input.SetValue("read @internal/tui/")

	updated, _ := m.Update(keyMsg("tab"))
	m = updated.(Model)

	if !m.menu.open() {
		t.Fatalf("tab on an @ token must open the menu, notice = %q", m.notice)
	}
	if m.input.Value() != "read @internal/tui/model.go" {
		t.Fatalf("input = %q, want the token completed and the prose kept", m.input.Value())
	}

	updated, _ = m.Update(keyMsg("down"))
	m = updated.(Model)
	if m.input.Value() != "read @internal/tui/view.go" {
		t.Fatalf("input = %q, want the second candidate", m.input.Value())
	}

	updated, _ = m.Update(keyMsg("enter"))
	m = updated.(Model)
	if m.menu.open() {
		t.Fatal("enter closes the menu")
	}
	if m.input.Value() != "read @internal/tui/view.go" {
		t.Fatalf("input = %q, want the completion kept", m.input.Value())
	}
}

// TestFileIndexIsLoadedOnce sends the tab key twice on an empty index and checks
// the walk is asked for once, then the menu opens from the loaded list.
func TestFileIndexIsLoadedOnce(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	calls := 0
	m.loadFiles = func() ([]string, error) {
		calls++

		return []string{"internal/tui/model.go"}, nil
	}
	m.input.SetValue("@internal")

	updated, cmd := m.Update(keyMsg("tab"))
	m = updated.(Model)
	if cmd == nil {
		t.Fatal("the first tab must ask for the file index")
	}
	if msg := cmd(); msg.(fileListMsg).failure != "" {
		t.Fatalf("loading the files: %s", msg.(fileListMsg).failure)
	}
	m = updated.(Model)
	m.applyFileList(fileListMsg{paths: []string{"internal/tui/model.go"}})

	updated, _ = m.Update(keyMsg("tab"))
	m = updated.(Model)
	if !m.menu.open() {
		t.Fatalf("the menu must open once the index is loaded, notice = %q", m.notice)
	}
	if calls != 1 {
		t.Fatalf("index loads = %d, want one", calls)
	}
}

// TestOpenEditorNeedsAnEditor keeps ctrl+g from failing silently when nothing
// names an editor.
func TestOpenEditorNeedsAnEditor(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	updated, cmd := m.Update(keyMsg("ctrl+g"))
	m = updated.(Model)

	if cmd != nil {
		t.Fatal("ctrl+g with no editor must not spawn a process")
	}
	if !strings.Contains(m.notice, "editor.command") {
		t.Fatalf("notice = %q, want it to name the setting to fill in", m.notice)
	}
}

// TestEditorCommandSplitsFlags keeps a command line with flags usable, and an
// empty setting from being taken for a program named "".
func TestEditorCommandSplitsFlags(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		given  string
		want   []string
		wantOK bool
	}{
		{name: "plain", given: "nano", want: []string{"nano"}, wantOK: true},
		{name: "with flags", given: "  vim -u NONE ", want: []string{"vim", "-u", "NONE"}, wantOK: true},
		{name: "empty", given: "   ", want: nil},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := editorCommand(tc.given)
			if ok != tc.wantOK {
				t.Fatalf("ok = %v, want %v", ok, tc.wantOK)
			}
			if strings.Join(got, " ") != strings.Join(tc.want, " ") {
				t.Fatalf("command = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestEditorProcessRunsOnTheTerminal pins what the editor gets on its stdin: the
// terminal file itself, handed over whole so the child sees a terminal, while a
// wrapped reader leaves stdin for the harness to fill.
func TestEditorProcessRunsOnTheTerminal(t *testing.T) {
	t.Parallel()

	terminal, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("opening the stand-in terminal: %v", err)
	}
	t.Cleanup(func() { _ = terminal.Close() })

	tests := []struct {
		name     string
		in       io.Reader
		wantFile *os.File
	}{
		{name: "terminal", in: terminal, wantFile: terminal},
		{name: "filtered reader", in: newKeyFilter(terminal)},
		{name: "no terminal"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cmd := editorProcess([]string{"nano", "-x"}, "draft.md", tc.in)

			got, isFile := cmd.Stdin.(*os.File)
			if isFile != (tc.wantFile != nil) {
				t.Fatalf("stdin is a file = %v, want %v", isFile, tc.wantFile != nil)
			}
			if isFile && got != tc.wantFile {
				t.Fatalf("stdin = %v, want the terminal file itself", got)
			}
			if strings.Join(cmd.Args, " ") != "nano -x draft.md" {
				t.Fatalf("args = %v, want the editor flags and the draft file", cmd.Args)
			}
		})
	}
}

// TestEditorRunReleasesTheKeyProtocol pins the terminal the editor runs on: the
// keyboard protocol the UI asked for is released before the child starts and asked
// for again after it closes, so a Ctrl+letter key reaches the editor as the control
// byte it binds instead of a CSI-u sequence it shows as text.
func TestEditorRunReleasesTheKeyProtocol(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		terminal bool
		wantKeys bool
	}{
		{name: "terminal", terminal: true, wantKeys: true},
		{name: "not a terminal", terminal: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var out strings.Builder
			run := &editorRun{cmd: exec.Command("true"), keys: keyReporting(&out, tc.terminal)}

			if err := run.Run(); err != nil {
				t.Fatalf("running the editor: %v", err)
			}

			written := out.String()
			if !tc.wantKeys {
				if written != "" {
					t.Fatalf("wrote %q to a non-terminal, want nothing", written)
				}

				return
			}
			release, request := strings.Index(written, kittyKeysPop), strings.Index(written, kittyKeysPush)
			if release < 0 || request < release {
				t.Fatalf("wrote %q, want the release before the request", written)
			}
		})
	}
}

// TestEditorRunKeepsTheTerminalStdin pins the setters bubbletea calls before Run:
// the terminal file the editor was given on its stdin survives, and a stream the
// caller left unset takes the program's own.
func TestEditorRunKeepsTheTerminalStdin(t *testing.T) {
	t.Parallel()

	terminal, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("opening the stand-in terminal: %v", err)
	}
	t.Cleanup(func() { _ = terminal.Close() })

	run := &editorRun{cmd: exec.Command("true")}
	run.SetStdin(terminal)
	run.SetStdin(strings.NewReader("keys"))
	if run.cmd.Stdin != io.Reader(terminal) {
		t.Fatal("the editor's own stdin must survive the setter")
	}

	out := &strings.Builder{}
	run.SetStdout(out)
	if run.cmd.Stdout != io.Writer(out) {
		t.Fatal("an unset stream must take the program's writer")
	}
}

// TestEditorRoundTrip reads a draft back from the file the editor wrote.
func TestEditorRoundTrip(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})

	path := filepath.Join(t.TempDir(), "draft.md")
	if err := os.WriteFile(path, []byte("edited in vim\n\n"), 0o600); err != nil {
		t.Fatalf("writing the draft: %v", err)
	}

	m.draftFile = path
	updated, _ := m.Update(editorFinishedMsg{path: path})
	m = updated.(Model)

	if m.input.Value() != "edited in vim" {
		t.Fatalf("input = %q, want the editor's text without its trailing newline", m.input.Value())
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("the temporary draft file must be removed")
	}
	if m.draftFile != "" {
		t.Fatal("the model must forget the file it handed to the editor")
	}
}

// TestFileCompletionNoticeNamesThePrefix keeps a tab that found nothing from
// saying nothing.
func TestFileCompletionNoticeNamesThePrefix(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.files = []string{"internal/tui/model.go"}
	m.input.SetValue("@zzz")

	updated, _ := m.Update(keyMsg("tab"))
	m = updated.(Model)

	if !strings.Contains(m.notice, "@zzz") {
		t.Fatalf("notice = %q, want it to name the prefix that matched nothing", m.notice)
	}
}
