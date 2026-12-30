package tui

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

// The composer is the input form: a frame that grows with the draft, a hint
// strip naming the keys that drive it, prompt history on the arrows, and the
// two shorthands that send to the shell and to the queue.
const (
	minComposerLines = 1
	maxComposerLines = 6

	// composerFrameLines is what the frame adds to the text: the two border
	// rows and the hint strip inside it.
	composerFrameLines = 3
	// composerChromeCols is what the frame costs the draft: its two border
	// columns. The frame carries no horizontal padding, so the text area gets
	// exactly the width the frame's inner box has.
	composerChromeCols = 2

	// maxTerminalWidth lifts the text area's own width cap, whose default is far
	// below the widest terminal people use.
	maxTerminalWidth = 4000

	// maxHistoryEntries bounds the drafts Up and Down can recall in a session.
	maxHistoryEntries = 100

	// draftClearedNotice names the way back: a cleared draft is recoverable.
	draftClearedNotice = "draft cleared, up brings it back"
)

// queuePrefixes start a follow-up message: its body runs after the current turn
// settles, which is how a prompt reaches a busy agent without steering it. It is
// a function, not a package variable, so nothing can mutate the prefixes.
func queuePrefixes() []string {
	return []string{"=>", "->"}
}

// bashPrefix starts a shell command typed straight into the input.
const bashPrefix = "!"

// inputMode is what the draft's prefix says the submitted text is.
type inputMode uint8

const (
	modePrompt inputMode = iota
	modeBash
	modeQueue
)

// history is the Up/Down recall of submitted drafts.
type history struct {
	entries []string
	index   int
	stash   string
}

// editorFinishedMsg reports that the external editor has closed with the draft.
type editorFinishedMsg struct {
	err  error
	path string
}

// fileListMsg carries the project files from the loader into the update loop.
type fileListMsg struct {
	paths   []string
	failure string
}

// inputModeOf reads the draft's prefix: a leading "!" is a shell command, a
// leading "=>" or "->" is a queued follow-up, anything else is a prompt.
func inputModeOf(text string) inputMode {
	trimmed := strings.TrimLeft(text, " \t")
	for _, prefix := range queuePrefixes() {
		if strings.HasPrefix(trimmed, prefix) {
			return modeQueue
		}
	}
	if strings.HasPrefix(trimmed, bashPrefix) {
		return modeBash
	}

	return modePrompt
}

// queueBody is the message a queue shorthand carries, empty when the draft is
// no shorthand.
func queueBody(text string) string {
	trimmed := strings.TrimLeft(text, " \t")
	for _, prefix := range queuePrefixes() {
		if body, ok := strings.CutPrefix(trimmed, prefix); ok {
			return strings.TrimSpace(body)
		}
	}

	return ""
}

// bashCommand is the command a "!" draft carries, empty when it is no such draft.
func bashCommand(text string) string {
	trimmed := strings.TrimLeft(text, " \t")
	if !strings.HasPrefix(trimmed, bashPrefix) {
		return ""
	}

	return strings.TrimSpace(strings.TrimPrefix(trimmed, bashPrefix))
}

// stripModePrefix takes the shorthand prefix off the draft, leaving the body
// editable: escape leaves the mode without losing what was typed.
func stripModePrefix(text string) string {
	trimmed := strings.TrimLeft(text, " \t")
	for _, prefix := range append(queuePrefixes(), bashPrefix) {
		if body, ok := strings.CutPrefix(trimmed, prefix); ok {
			return strings.TrimLeft(body, " \t")
		}
	}

	return text
}

// draftLines is how many text lines the composer shows: the draft's own lines,
// clamped, so a long prompt stays readable and a short one leaves the screen
// to the transcript.
func draftLines(lineCount int) int {
	return min(max(lineCount, minComposerLines), maxComposerLines)
}

// editorCommand is the external editor program, split into the command and its
// flags, so a value like "vim -u NONE" works. An empty command is no editor.
func editorCommand(configured string) ([]string, bool) {
	command := strings.TrimSpace(configured)
	if command == "" {
		return nil, false
	}

	return strings.Fields(command), true
}

// editorProcess is the editor command ctrl+g runs, with the draft file as its
// argument and the terminal as its stdin. The file goes to the child whole:
// exec hands an *os.File as the descriptor, so the editor sees a terminal there.
// Any other reader reaches the child as a pipe, and a full-screen editor that
// checks for a terminal refuses to run on one, leaving the UI to read the keys
// the editor never took.
func editorProcess(program []string, draft string, in io.Reader) *exec.Cmd {
	cmd := exec.Command(program[0], append(program[1:], draft)...)
	if file, ok := in.(*os.File); ok {
		cmd.Stdin = file
	}

	return cmd
}

// editorRun is the editor as a bubbletea exec command. bubbletea releases the
// terminal before running one, and that release knows nothing about the keyboard
// protocols the UI asked for, so the editor would run with them on: nano, vim and
// friends bind Ctrl+letter to the control byte, and under the protocol that key
// arrives as a CSI-u sequence, which the editor shows as text and never as its
// command. The claim is taken back for the length of the run and asked for again
// when the editor closes.
type editorRun struct {
	cmd  *exec.Cmd
	keys *keyReporter
}

// Run runs the editor with the terminal left as a plain one.
func (e *editorRun) Run() error {
	e.keys.pause()
	err := e.cmd.Run()
	e.keys.resume()

	return err
}

// SetStdin, SetStdout and SetStderr are the setters bubbletea calls before Run.
// A stream the caller set first, the terminal file of the editor's stdin, is left
// alone: bubbletea would hand it the UI's own reader.
func (e *editorRun) SetStdin(r io.Reader) {
	if e.cmd.Stdin == nil {
		e.cmd.Stdin = r
	}
}

func (e *editorRun) SetStdout(w io.Writer) {
	if e.cmd.Stdout == nil {
		e.cmd.Stdout = w
	}
}

func (e *editorRun) SetStderr(w io.Writer) {
	if e.cmd.Stderr == nil {
		e.cmd.Stderr = w
	}
}

// draftFromEditor reads the draft back after the editor has closed. Trailing
// newlines are the editor's own, not the user's.
func draftFromEditor(path string) (string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading the edited draft: %w", err)
	}

	return strings.TrimRight(string(raw), "\n"), nil
}

// push remembers one submitted draft. An empty draft and a repeat of the newest
// entry add nothing: the arrows should not walk through the same text twice.
func (h *history) push(text string) {
	if text == "" {
		return
	}
	if last := len(h.entries) - 1; last >= 0 && h.entries[last] == text {
		h.reset()
		return
	}

	h.entries = append(h.entries, text)
	if len(h.entries) > maxHistoryEntries {
		h.entries = h.entries[len(h.entries)-maxHistoryEntries:]
	}
	h.reset()
}

// older recalls the draft above the current one, keeping the live text as the
// stash Down returns to.
func (h *history) older(current string) (string, bool) {
	if len(h.entries) == 0 {
		return "", false
	}

	switch {
	case h.index < 0:
		h.stash = current
		h.index = len(h.entries) - 1
	case h.index == 0:
		return h.entries[0], true
	default:
		h.index--
	}

	return h.entries[h.index], true
}

// newer walks back down the history, ending at the stash the draft held before
// the browse started.
func (h *history) newer(current string) (string, bool) {
	if h.index < 0 {
		return "", false
	}

	h.index++
	if h.index >= len(h.entries) {
		h.index = -1
		stash := h.stash
		h.stash = ""

		return stash, true
	}

	return h.entries[h.index], true
}

// browsing reports whether the arrows are walking the history right now.
func (h *history) browsing() bool {
	return h.index >= 0
}

// reset leaves the browse without touching the entries.
func (h *history) reset() {
	h.index = -1
	h.stash = ""
}
