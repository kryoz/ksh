package tui

import (
	"math"
	"os"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

// Scroll geometry of the transcript window, in terminal cells.
const (
	// scrollbarLaneCols is the right-hand column the scrollbar lane takes: the
	// transcript wraps one cell narrower so the lane has a row of glyphs.
	scrollbarLaneCols = 1
)

// Wheel speed, the curve pi's TranscriptWheel applies to wheel reports.
const (
	// maxWheelLines is the most rows one wheel report moves under automatic speed.
	maxWheelLines = 6
	// gestureResetMS ends a gesture under the velocity curve.
	gestureResetMS = 200.0
	// velocityWindowMS is the spin speed one notch is worth at.
	velocityWindowMS = 100.0
	// rampGapMS is the OS-accelerated gesture window: reports this close ramp up.
	rampGapMS = 40.0
	// rampStep is the row-count growth per event inside one such gesture.
	rampStep = 0.3
	// wheelAltMultiplier is the speed multiplier alt+wheel asks for.
	wheelAltMultiplier = 5
)

// wheelRamp converts wheel reports into transcript rows: one row per isolated
// notch, up to maxWheelLines on a fast spin.
type wheelRamp struct {
	accelerate bool
	last       time.Time
	direction  int
	average    float64
	fraction   float64
	ramp       float64
}

// newWheelRamp returns a ramp with the speed curve the platform needs.
func newWheelRamp() wheelRamp {
	return wheelRamp{accelerate: wheelAccelerates()}
}

// wheelAccelerates says whether the terminal hands over raw notches (true) or
// already applies the OS acceleration to them: a local macOS terminal reports one
// event per accelerated row, so a second velocity curve on top of it is too fast.
func wheelAccelerates() bool {
	if runtime.GOOS != "darwin" {
		return true
	}

	return os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_CLIENT") != "" || os.Getenv("SSH_TTY") != ""
}

// lines is how many transcript rows one wheel report moves.
func (w *wheelRamp) lines(direction int, now time.Time) int {
	gap := float64(now.Sub(w.last).Milliseconds())
	sameGesture := direction == w.direction && gap >= 0
	w.direction = direction
	w.last = now

	if !w.accelerate {
		if sameGesture && gap <= rampGapMS {
			w.ramp = math.Min(maxWheelLines, w.ramp+rampStep)
		} else {
			w.ramp = 1
		}

		return int(math.Floor(w.ramp))
	}

	if !sameGesture || gap > gestureResetMS {
		w.average, w.fraction = 0, 0

		return 1
	}
	if gap < 5 {
		return 1
	}

	if w.average == 0 {
		w.average = gap
	} else {
		w.average = (w.average + gap) / 2
	}
	total := math.Max(1, math.Min(maxWheelLines, velocityWindowMS/w.average)) + w.fraction
	count := math.Floor(total)
	w.fraction = total - count

	return int(count)
}

// reset forgets the gesture in flight, so the next notch starts at one row.
func (w *wheelRamp) reset() {
	*w = wheelRamp{accelerate: w.accelerate}
}

// handleMouse scrolls the transcript on the wheel: the only mouse gesture the
// transcript owns, since the composer keeps the caret at the keyboard.
func (m Model) handleMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	if msg.Action != tea.MouseActionPress {
		return m, nil
	}

	var direction int
	switch msg.Button {
	case tea.MouseButtonWheelUp:
		direction = -1
	case tea.MouseButtonWheelDown:
		direction = 1
	default:
		return m, nil
	}

	rows := m.wheel.lines(direction, time.Now())
	if msg.Alt {
		rows *= wheelAltMultiplier
	}
	m.scrollBy(direction * rows)

	return m, nil
}

// scrollBy moves the transcript window by rows. Landing on the end follows the
// tail again, which is how new output becomes visible without a key press.
func (m *Model) scrollBy(rows int) {
	m.scrollTo(m.viewport.YOffset + rows)
}

// scrollTo places the window's first row, clamped to the transcript.
func (m *Model) scrollTo(row int) {
	m.viewport.SetYOffset(row)
	m.following = m.viewport.AtBottom()
}

// scrollPage moves the window by a page, keeping one row of context.
func (m *Model) scrollPage(step int) {
	m.scrollBy(step * max(m.viewport.Height-1, 1))
}

// followTail puts the window at the end of the transcript.
func (m *Model) followTail() {
	m.viewport.GotoBottom()
	m.following = true
}

// scrollToPrompt jumps to the nearest user prompt in the direction asked for:
// the way back through a long turn is the prompt that started it.
func (m *Model) scrollToPrompt(step int) {
	// The anchors are computed on the jump, not on every repaint: walking the
	// transcript is what a scroll-back costs, and nothing else asks for it.
	rows := promptRows(m.blocks, m.viewport.Width)
	current := m.viewport.YOffset
	if step > 0 {
		for _, row := range rows {
			if row > current {
				m.scrollTo(row)

				return
			}
		}
		m.followTail()

		return
	}

	for index := len(rows) - 1; index >= 0; index-- {
		if rows[index] < current {
			m.scrollTo(rows[index])

			return
		}
	}
	m.scrollTo(0)
}

// linesBelow is how many transcript rows sit under the window: zero when the
// tail is on screen.
func (m Model) linesBelow() int {
	return max(m.tailOffset()-m.viewport.YOffset, 0)
}

// tailOffset is the window offset that puts the end of the transcript on screen.
func (m Model) tailOffset() int {
	return max(m.viewport.TotalLineCount()-m.viewport.Height, 0)
}

// transcriptView is the transcript window with the scrollbar lane on overflow.
func (m Model) transcriptView() string {
	body := m.viewport.View()
	if m.viewport.Width <= scrollbarLaneCols || m.viewport.TotalLineCount() <= m.viewport.Height {
		return body
	}

	start, size := scrollThumb(m.viewport.YOffset, m.viewport.Height, m.viewport.TotalLineCount())
	s := skin{styled: true}
	lines := strings.Split(body, "\n")
	for index := range lines {
		glyph := s.dim(glyphTrack)
		if index >= start && index < start+size {
			glyph = s.muted(glyphThumb)
		}
		lines[index] += glyph
	}

	return strings.Join(lines, "\n")
}

// scrollThumb is the lane row the window's share of the transcript occupies.
func scrollThumb(top, rows, total int) (start, size int) {
	span := max(total-rows, 1)
	size = max(1, min(rows-1, int(math.Round(float64(rows*rows)/float64(max(total, 1))))))
	travel := max(rows-size, 0)
	start = int(math.Round(float64(top) / float64(span) * float64(travel)))

	return start, size
}
