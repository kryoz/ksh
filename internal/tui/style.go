package tui

import (
	"fmt"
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
	sepDot        = " · "
)

// skin applies styles, or returns text untouched where colors are not wanted:
// the line mode and the tests render the same blocks without ANSI.
type skin struct {
	styled bool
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
		return s.warning(glyphRunning)
	case toolError:
		return s.failure(glyphError)
	default:
		return s.success(glyphSuccess)
	}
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
