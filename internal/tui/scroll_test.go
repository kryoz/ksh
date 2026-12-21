package tui

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/charmbracelet/x/ansi"
)

// TestWheelRampSpeedCurve drives the wheel curve with fixed timestamps: an
// isolated notch is one row, a fast spin climbs to the cap, a pause or a
// reversal starts the gesture again at one.
func TestWheelRampSpeedCurve(t *testing.T) {
	t.Parallel()

	const start = 1_000_000_000 // a fixed clock, so the curve is reproducible

	tests := []struct {
		name       string
		accelerate bool
		steps      []int64
		want       []int
	}{
		{
			name:       "notches a second apart stay one row",
			accelerate: true,
			steps:      []int64{0, 1_000_000, 2_000_000},
			want:       []int{1, 1, 1},
		},
		{
			name:       "a spin of 20 ms notches climbs to the cap",
			accelerate: true,
			steps: []int64{
				0, 20_000_000, 40_000_000, 60_000_000, 80_000_000,
				100_000_000, 120_000_000, 140_000_000, 160_000_000,
			},
			want: []int{1, 5, 5, 5, 5, 5, 5, 5, 5},
		},
		{
			name:       "a pause ends the gesture",
			accelerate: true,
			steps:      []int64{0, 20_000_000, 40_000_000, 500_000_000, 520_000_000},
			want:       []int{1, 5, 5, 1, 5},
		},
		{
			name:       "a reversal ends the gesture",
			accelerate: true,
			steps:      []int64{0, 20_000_000, 40_000_000},
			want:       []int{1, 5, 1},
		},
		{
			name:       "an accelerated terminal ramps one row at a time",
			accelerate: false,
			steps: []int64{
				0, 10_000_000, 20_000_000, 30_000_000, 40_000_000,
				50_000_000, 60_000_000, 70_000_000, 80_000_000,
			},
			want: []int{1, 1, 1, 1, 2, 2, 2, 3, 3},
		},
		{
			name:       "an accelerated terminal restarts after a pause",
			accelerate: false,
			steps:      []int64{0, 10_000_000, 20_000_000, 500_000_000},
			want:       []int{1, 1, 1, 1},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			ramp := wheelRamp{accelerate: test.accelerate}
			for index, step := range test.steps {
				direction := 1
				if test.name == "a reversal ends the gesture" && index == 2 {
					direction = -1
				}
				if got := ramp.lines(direction, time.Unix(0, start+step)); got != test.want[index] {
					t.Fatalf("step %d moved %d rows, want %d", index, got, test.want[index])
				}
			}
		})
	}
}

// TestModelWheelScrollsTranscript checks the wheel moves the window and that
// scrolling back stops the tail from following.
func TestModelWheelScrollsTranscript(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	fillTranscript(&m, 40)

	if !m.following || m.viewport.YOffset != m.tailOffset() {
		t.Fatalf("offset = %d, max = %d, want the window at the tail",
			m.viewport.YOffset, m.tailOffset())
	}

	wheel := func(button tea.MouseButton, alt bool) {
		t.Helper()

		m.wheel.reset()
		updated, _ := m.Update(tea.MouseMsg{Action: tea.MouseActionPress, Button: button, Alt: alt})
		m = updated.(Model)
	}

	wheel(tea.MouseButtonWheelUp, false)
	if m.following {
		t.Fatal("scrolling back must stop the tail following")
	}
	if got := m.tailOffset() - m.viewport.YOffset; got != 1 {
		t.Fatalf("rows above the tail = %d, want one row per notch", got)
	}

	wheel(tea.MouseButtonWheelUp, true)
	if got := m.tailOffset() - m.viewport.YOffset; got != wheelAltMultiplier+1 {
		t.Fatalf("rows above the tail = %d, want alt+wheel to move %d rows",
			got, wheelAltMultiplier+1)
	}

	// A scrolled-back window keeps its place while the model streams: new rows
	// arrive below it, and the text on screen stays the same.
	visible := m.viewport.View()
	m.appendAssistant(strings.Repeat("streamed answer words ", 40))
	if m.viewport.View() != visible {
		t.Fatal("streaming moved a window that was scrolled back")
	}
	if m.linesBelow() == 0 {
		t.Fatal("streaming must grow the rows below a scrolled window")
	}
	// Scrolling down to the end takes the tail back under the window.
	for step := 0; step < 20 && !m.following; step++ {
		wheel(tea.MouseButtonWheelDown, true)
	}
	if !m.following {
		t.Fatal("landing on the end must follow the tail again")
	}

	// Following, new output is on screen.
	m.appendAssistant("more answer text")
	if m.viewport.YOffset != m.tailOffset() {
		t.Fatalf("offset = %d, max = %d, want the window to follow the tail",
			m.viewport.YOffset, m.tailOffset())
	}
}

// TestModelScrollKeys pins the keys the transcript owns: a page, a line, the
// ends of the transcript, and the jumps between prompts.
func TestModelScrollKeys(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		key      tea.KeyMsg
		from     int
		below    int
		wantTail bool
	}{
		{name: "pgup", key: tea.KeyMsg{Type: tea.KeyPgUp}, below: 17},
		{name: "ctrl+up", key: tea.KeyMsg{Type: tea.KeyCtrlUp}, below: 1},
		{name: "ctrl+down", key: tea.KeyMsg{Type: tea.KeyCtrlDown}, from: 4, below: 19},
		{name: "pgdown", key: tea.KeyMsg{Type: tea.KeyPgDown}, from: 4, below: 3},
		{name: "ctrl+home", key: tea.KeyMsg{Type: tea.KeyCtrlHome}, below: 24},
		{name: "ctrl+end", key: tea.KeyMsg{Type: tea.KeyCtrlEnd}, wantTail: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			m, _ := newTestModel(t)
			m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
			fillTranscript(&m, 40)
			if !m.following || m.viewport.YOffset != m.tailOffset() {
				t.Fatalf("offset = %d, tail = %d, want the window at the tail",
					m.viewport.YOffset, m.tailOffset())
			}
			if test.from > 0 {
				m.scrollTo(test.from)
			}

			updated, _ := m.Update(test.key)
			m = updated.(Model)

			want := m.tailOffset() - test.below
			if test.wantTail {
				want = m.tailOffset()
			}
			if m.viewport.YOffset != want {
				t.Fatalf("offset = %d, want %d", m.viewport.YOffset, want)
			}
			if m.following != test.wantTail {
				t.Fatalf("following = %v, want %v", m.following, test.wantTail)
			}
		})
	}
}

// TestModelPromptJumps walks the prompts: the jump lands on the row a prompt is
// on, and past the last prompt it lands on the tail.
func TestModelPromptJumps(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	m.appendUser("first prompt")
	m.appendAssistant(strings.Repeat("answer one ", 200))
	m.appendUser("second prompt")
	m.appendAssistant(strings.Repeat("answer two ", 200))
	m.followTail()

	rows := promptRows(m.blocks, m.viewport.Width)
	if len(rows) != 2 {
		t.Fatalf("prompt rows = %v, want two anchors", rows)
	}

	m.scrollToPrompt(-1)
	if m.viewport.YOffset != rows[1] {
		t.Fatalf("offset = %d, want the second prompt at %d", m.viewport.YOffset, rows[1])
	}

	m.scrollToPrompt(-1)
	if m.viewport.YOffset != rows[0] {
		t.Fatalf("offset = %d, want the first prompt at %d", m.viewport.YOffset, rows[0])
	}

	m.scrollToPrompt(1)
	if m.viewport.YOffset != rows[1] {
		t.Fatalf("offset = %d, want the next prompt at %d", m.viewport.YOffset, rows[1])
	}

	m.scrollToPrompt(1)
	if !m.following || m.viewport.YOffset != m.tailOffset() {
		t.Fatalf("offset = %d, max = %d, want the tail past the last prompt",
			m.viewport.YOffset, m.tailOffset())
	}
}

// TestTranscriptViewScrollbar draws the lane only when the transcript overflows
// the window, and puts the thumb where the window sits.
func TestTranscriptViewScrollbar(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 40, Height: 24})
	m.appendUser("short")

	if strings.Contains(m.transcriptView(), glyphTrack) {
		t.Fatal("a transcript that fits the window must not draw a scrollbar")
	}

	fillTranscript(&m, 40)
	view := m.transcriptView()
	if !strings.Contains(view, glyphThumb) {
		t.Fatalf("view = %q, want the scrollbar thumb on overflow", view)
	}
	for _, line := range strings.Split(view, "\n") {
		if got := ansiWidth(line); got != m.viewport.Width+scrollbarLaneCols {
			t.Fatalf("row is %d cells wide, want the transcript plus the lane", got)
		}
	}
}

// TestScrollThumbTravel keeps the thumb inside the lane at both ends of the
// transcript, so a scroll never paints outside the window.
func TestScrollThumbTravel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		top       int
		rows      int
		total     int
		wantStart int
	}{
		{name: "at the top", top: 0, rows: 20, total: 200, wantStart: 0},
		{name: "at the tail", top: 180, rows: 20, total: 200},
		{name: "a transcript that fits", top: 0, rows: 20, total: 12},
		{name: "a one row window", top: 0, rows: 1, total: 20},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			start, size := scrollThumb(test.top, test.rows, test.total)
			if start < 0 || start+size > test.rows {
				t.Fatalf("thumb = %d..%d, want it inside the %d row lane", start, start+size, test.rows)
			}
			if test.wantStart != 0 && start != test.wantStart {
				t.Fatalf("thumb starts at %d, want %d", start, test.wantStart)
			}
			if test.name == "at the tail" {
				want := test.rows - size
				if start != want {
					t.Fatalf("thumb starts at %d, want the lane end at %d", start, want)
				}
			}
		})
	}
}

// TestTrimKeepsTheScrolledWindow pins what a scroll-back costs when the
// transcript is trimmed: rows lost at the top must not drag the window up.
func TestTrimKeepsTheScrolledWindow(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	for index := 0; index < 10; index++ {
		var body strings.Builder
		for line := 0; line < 10; line++ {
			fmt.Fprintf(&body, "block %d line %d %s\n", index, line, strings.Repeat("x", 3<<10))
		}
		m.blocks = append(m.blocks, block{kind: blockText, text: body.String()})
		m.size += len(body.String())
	}
	m.refresh()
	m.scrollTo(120)

	visible := m.viewport.View()
	m.trim()
	if len(m.blocks) == 10 {
		t.Fatal("the transcript must be over the budget for this test to mean anything")
	}
	m.refresh()

	if m.viewport.View() != visible {
		t.Fatal("trimming the oldest blocks moved a window that was scrolled back")
	}
}

// TestStatusBarNamesTheScrollBack shows the scrolled-back state on the status
// line, where a window that stopped following the tail cannot be missed.
func TestStatusBarNamesTheScrollBack(t *testing.T) {
	t.Parallel()

	m, _ := newTestModel(t)
	m.resize(tea.WindowSizeMsg{Width: 80, Height: 24})
	fillTranscript(&m, 40)

	if strings.Contains(m.statusBar(), "below") {
		t.Fatalf("status = %q, want no scroll-back marker at the tail", m.statusBar())
	}

	m.scrollTo(0)
	if !strings.Contains(m.statusBar(), "lines below") {
		t.Fatalf("status = %q, want the count of rows below the window", m.statusBar())
	}
}

// fillTranscript grows the transcript past one window, so scrolling has room.
func fillTranscript(m *Model, lines int) {
	m.appendUser("the prompt that starts the transcript")
	for index := 0; index < lines; index++ {
		m.appendAssistant("answer line\n")
	}
}

// ansiWidth is the cell width of a rendered row, colors stripped.
func ansiWidth(line string) int {
	return ansi.StringWidth(line)
}
