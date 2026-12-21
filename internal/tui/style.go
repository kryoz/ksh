package tui

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
)

// Palette of the pi dark theme (theme/dark.json): the tool card, thinking and
// markdown colors are taken as they are, so the ksh transcript reads like the
// same client the user already knows.
const (
	colorAccent      = "#febc38"
	colorSuccess     = "#89d281"
	colorError       = "#fc3a4b"
	colorWarning     = "#e4c00f"
	colorMuted       = "#777d88"
	colorDim         = "#5f6673"
	colorBorder      = "#178fb9"
	colorHeading     = "#febc38"
	colorLink        = "#0088fa"
	colorCode        = "#e5c1ff"
	colorCodeBlock   = "#9cdcfe"
	colorThinking    = "#777d88"
	colorDiffAdded   = "#89d281"
	colorDiffRemoved = "#fc3a4b"
	colorModel       = "#d787af"
	colorPrefill     = "#89d281"
	colorDecode      = "#0088fa"
)

// Glyphs of the pi unicode symbol preset: the status chip of a tool card, the
// thinking starburst and the tree gutter.
const (
	glyphUser     = "❯"
	glyphSuccess  = "✔"
	glyphError    = "✘"
	glyphWarning  = "⚠"
	glyphRunning  = "⟳"
	glyphThinking = "✻"
	glyphBranch   = "└─"
	glyphFork     = "├─"
	glyphBullet   = "•"
	glyphArrow    = "↳"
	glyphEllipsis = "…"
	glyphTrack    = "│"
	glyphThumb    = "┃"
	glyphDown     = "↓"
	sepDot        = " · "
)

// spinnerFrames is the status spinner of pi's unicode symbol preset: the chip a
// card carries while the model writes its call or the tool runs. Every frame is
// one cell wide, so the head never shifts the text after it.
var spinnerFrames = []string{"⣾", "⣽", "⣻", "⢿", "⡿", "⣟", "⣯", "⣷"}

// thinkingFrames is the star cycle of a live reasoning block: the frames the
// animation walks through, one per repaint the tick clock drives. Every glyph
// is one cell wide, so the head never shifts the text after it.
var thinkingFrames = []string{"✢", "✣", "✶", "✻", "✽", "✳"}

// thinkingStarTiers is the color cycle of the live starburst: dim, muted, the
// accent, muted again, so the star breathes instead of blinking.
var thinkingStarTiers = []string{colorDim, colorMuted, colorAccent, colorMuted}

// Shimmer of the live thinking label: a band of light travelling along it.
const (
	// shimmerMargin is how many cells beyond each end of the label the band
	// travels, so it enters and leaves through a dark margin.
	shimmerMargin = 4
	// shimmerBand is the half-width of the band's cosine profile, in cells.
	shimmerBand = 5.0
	// shimmerHigh and shimmerMid are the intensities a cell needs for the accent
	// and the muted color; below the second one a cell stays dim.
	shimmerHigh = 0.65
	shimmerMid  = 0.22
)

// ruleWidth is the length of a horizontal rule: a markdown separator is a
// quiet span, not a full-width bar.
const ruleWidth = 24

// skin applies styles, or returns text untouched where colors are not wanted:
// the line mode and the tests render the same blocks without ANSI.
type skin struct {
	styled bool
	// phase is the animation frame of a live block: the thinking head shifts its
	// colors on every repaint the tick clock drives. Zero is the still frame the
	// line mode, the tests and a non-animating render use.
	phase int
}

func (s skin) paint(style lipgloss.Style, text string) string {
	if !s.styled {
		return text
	}
	return style.Render(text)
}

func (s skin) accent(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorAccent)), text)
}

func (s skin) bold(text string) string {
	return s.paint(lipgloss.NewStyle().Bold(true), text)
}

func (s skin) muted(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorMuted)), text)
}

func (s skin) dim(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorDim)), text)
}

func (s skin) success(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorSuccess)), text)
}

func (s skin) failure(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorError)), text)
}

func (s skin) warning(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorWarning)), text)
}

func (s skin) heading(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorHeading)).Bold(true), text)
}

func (s skin) code(text string) string {
	return s.paint(colorStyle(colorCode), text)
}

func (s skin) link(label, url string) string {
	style := lipgloss.NewStyle().Foreground(lipgloss.Color(colorLink))
	if label == "" {
		return s.paint(style, url)
	}
	if !s.styled {
		return label + " (" + url + ")"
	}

	return style.Render(label) + s.dim(" ("+url+")")
}

func (s skin) italic(text string) string {
	return s.paint(lipgloss.NewStyle().Italic(true), text)
}

func (s skin) strike(text string) string {
	return s.paint(lipgloss.NewStyle().Strikethrough(true), text)
}

func (s skin) quoteText(text string) string {
	return s.paint(lipgloss.NewStyle().Foreground(lipgloss.Color(colorMuted)).Italic(true), text)
}

func (s skin) rule() string {
	return s.paint(colorStyle(colorBorder), strings.Repeat("─", ruleWidth))
}

func (s skin) thinking(text string) string {
	if !s.styled {
		return text
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(colorThinking)).Italic(true).Render(text)
}

// statusGlyph is the state chip of a tool card.
func (s skin) statusGlyph(state toolState) string {
	switch state {
	case toolRunning:
		return s.spinner(s.phase)
	case toolError:
		return s.failure(glyphError)
	case toolCancelled:
		return s.muted(glyphRunning)
	default:
		return s.success(glyphSuccess)
	}
}

// spinner is the status spinner at animation frame phase. Phase zero is the
// still frame a non-animating render uses: the running glyph, the way pi draws a
// spinner whose clock is stopped.
func (s skin) spinner(phase int) string {
	if phase == 0 {
		return s.warning(glyphRunning)
	}

	index := phase % len(spinnerFrames)
	if index < 0 {
		index += len(spinnerFrames)
	}

	return s.warning(spinnerFrames[index])
}

// formatElapsed renders a duration the way pi renders thinking and command
// time: seconds under a minute, minutes below an hour.
func formatElapsed(d time.Duration) string {
	seconds := int(d.Seconds())
	switch {
	case d < time.Second:
		return ""
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 3600:
		return fmt.Sprintf("%dm %ds", seconds/60, seconds%60)
	default:
		return fmt.Sprintf("%dh %dm", seconds/3600, (seconds%3600)/60)
	}
}

// indent shifts every line of text to the right, the way a tool card pads its
// body under its header.
func indent(text string, prefix string) string {
	lines := strings.Split(text, "\n")
	for index, line := range lines {
		if line == "" {
			continue
		}
		lines[index] = prefix + line
	}
	return strings.Join(lines, "\n")
}

// colorStyle is a foreground color by hex, the form the pi theme uses.
func colorStyle(hex string) lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(hex))
}

// thinkingGlyph is the starburst of a live reasoning block at animation frame
// phase: the frames cycle, so the star turns.
func thinkingGlyph(phase int) string {
	frames := len(thinkingFrames)
	index := phase % frames
	if index < 0 {
		index += frames
	}

	return thinkingFrames[index]
}

// thinkingStar is the live starburst at animation frame phase: the shape cycles
// and the color breathes from dim through muted into the accent, so the star
// reads as alive next to the shimmering label.
func (s skin) thinkingStar(phase int) string {
	glyph := thinkingGlyph(phase)
	if !s.styled {
		return glyph
	}

	index := phase % len(thinkingStarTiers)
	if index < 0 {
		index += len(thinkingStarTiers)
	}

	return s.paint(colorStyle(thinkingStarTiers[index]), glyph)
}

// shimmer paints text with a band of light travelling along it, one cell per
// animation frame. A cell takes the accent under the band, the muted color at
// its edge and dim away from it, so the label reads as lit by a moving glow.
func (s skin) shimmer(text string, phase int) string {
	if !s.styled {
		return text
	}

	cells := []rune(text)
	position := math.Mod(float64(phase), float64(len(cells)+2*shimmerMargin))

	// Consecutive cells of one tier go out as one run, so a frame is a handful
	// of escape sequences and not one per cell.
	var out strings.Builder
	run, runTier := "", -1
	flush := func() {
		if run == "" {
			return
		}
		switch runTier {
		case 2:
			out.WriteString(s.accent(run))
		case 1:
			out.WriteString(s.muted(run))
		default:
			out.WriteString(s.dim(run))
		}
		run = ""
	}

	for index, cell := range cells {
		distance := math.Abs(float64(index) + shimmerMargin - position)
		intensity := 0.0
		if distance < shimmerBand {
			intensity = 0.5 * (1 + math.Cos(math.Pi*distance/shimmerBand))
		}

		tier := 0
		switch {
		case intensity >= shimmerHigh:
			tier = 2
		case intensity >= shimmerMid:
			tier = 1
		}
		if tier != runTier && runTier >= 0 {
			flush()
		}
		runTier = tier
		run += string(cell)
	}
	flush()

	return out.String()
}
