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
