package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"

	"github.com/kryoz/ksh/internal/provider"
)

func TestSpeedSummaryColors(t *testing.T) {
	// A render shows colors only under a color profile: the default renderer of a
	// test run writes no escape sequences at all. The profile is global, so the
	// test takes it for its own body and gives the package the old one back.
	profile := lipgloss.DefaultRenderer().ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(profile)
	tests := []struct {
		name     string
		styled   bool
		speed    provider.Speed
		wantText string
		wantRuns []string
	}{
		{
			name:     "both rates, each in its own color",
			styled:   true,
			speed:    provider.Speed{PrefillTokS: 1800, DecodeTokS: 41.5},
			wantText: "p 1.8k d 41.5 tok/s",
			wantRuns: []string{
				colorStyle(colorPrefill).Render("p 1.8k"),
				colorStyle(colorDecode).Render("d 41.5"),
				colorStyle(colorDim).Render("tok/s"),
			},
		},
		{
			name:     "prefill alone",
			styled:   true,
			speed:    provider.Speed{PrefillTokS: 2000},
			wantText: "p 2.0k tok/s",
			wantRuns: []string{colorStyle(colorPrefill).Render("p 2.0k")},
		},
		{
			name:     "decode alone",
			styled:   true,
			speed:    provider.Speed{DecodeTokS: 12.5},
			wantText: "d 12.5 tok/s",
			wantRuns: []string{colorStyle(colorDecode).Render("d 12.5")},
		},
		{
			name:     "a render without colors keeps the rates plain",
			speed:    provider.Speed{PrefillTokS: 1800, DecodeTokS: 41.5},
			wantText: "p 1.8k d 41.5 tok/s",
		},
		{
			name:   "a reading with no numbers shows nothing",
			styled: true,
			speed:  provider.Speed{},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := speedSummary(skin{styled: test.styled}, test.speed)
			if stripped := ansi.Strip(got); stripped != test.wantText {
				t.Fatalf("summary = %q, want %q", stripped, test.wantText)
			}
			for _, want := range test.wantRuns {
				if !strings.Contains(got, want) {
					t.Fatalf("summary = %q, want the run %q", got, want)
				}
			}
			if !test.styled && strings.Contains(got, "\x1b[") {
				t.Fatalf("summary = %q, want no escape sequences", got)
			}
		})
	}
}

// TestFitLineFitsAStyledRow pins the fitting of a panel row: a styled row is
// cut to the cells of the terminal, not to the bytes of its escape sequences.
func TestFitLineFitsAStyledRow(t *testing.T) {
	// The profile is global, so the test takes it for its own body.
	profile := lipgloss.DefaultRenderer().ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	defer lipgloss.SetColorProfile(profile)

	if got := fitLine("plain text", 80); got != "plain text" {
		t.Fatalf("fitLine() = %q, want a short plain line untouched", got)
	}

	s := skin{styled: true}
	row := " " + s.dim("├─ ") + s.accent(strings.Repeat("t", 90)) + s.dim(" · 1/2")
	if width := ansi.StringWidth(row); width <= 80 {
		t.Fatalf("the fixture row is %d cells, want it wider than the terminal", width)
	}

	fitted := fitLine(row, 80)
	if width := ansi.StringWidth(fitted); width != 80 {
		t.Fatalf("fitted row is %d cells, want 80: %q", width, ansi.Strip(fitted))
	}
	if plain := ansi.Strip(fitted); !strings.HasSuffix(plain, glyphEllipsis) {
		t.Fatalf("fitted row = %q, want it to end with the ellipsis", plain)
	}
}
