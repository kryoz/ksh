package advisor

import (
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

func TestRenderDelta(t *testing.T) {
	messages := []provider.Message{
		{Role: provider.RoleUser, Content: "fix the login bug"},
		{Role: provider.RoleAssistant, Content: "looking", ToolCalls: []provider.ToolCall{{ID: "1", Name: "read", Args: []byte(`{"path":"a.go"}`)}}},
		{Role: provider.RoleTool, Name: "read", Content: "package main"},
		{Role: provider.RoleUser, Content: "<advisory severity=\"nit\">already raised</advisory>"},
	}
	rendered := RenderDelta(messages)
	if !strings.Contains(rendered, "[user]") || !strings.Contains(rendered, "fix the login bug") {
		t.Fatalf("rendered = %q", rendered)
	}
	if !strings.Contains(rendered, "[assistant tool_call] read") {
		t.Fatalf("rendered = %q", rendered)
	}
	if !strings.Contains(rendered, "[tool_result read]") {
		t.Fatalf("rendered = %q", rendered)
	}
	if strings.Contains(rendered, "already raised") {
		t.Fatalf("rendered advisor note back: %q", rendered)
	}
}

func TestRenderDeltaEmpty(t *testing.T) {
	if got := RenderDelta(nil); got != "" {
		t.Fatalf("RenderDelta(nil) = %q", got)
	}
	if got := RenderDelta([]provider.Message{{Role: provider.RoleUser, Content: "<advisory severity=\"nit\">x</advisory>"}}); got != "" {
		t.Fatalf("RenderDelta(advisory only) = %q", got)
	}
}

func TestRenderNote(t *testing.T) {
	got := RenderNote("concern", "check the test")
	if !strings.Contains(got, `<advisory severity="concern"`) || !strings.Contains(got, "check the test") {
		t.Fatalf("RenderNote = %q", got)
	}
}

func TestParseNote(t *testing.T) {
	tests := []struct {
		name         string
		content      string
		wantSeverity string
		wantNote     string
		wantOK       bool
	}{
		{name: "rendered blocker", content: RenderNote("blocker", "claims done without a check"), wantSeverity: "blocker", wantNote: "claims done without a check", wantOK: true},
		{name: "plain user prompt", content: "fix the login bug", wantOK: false},
		{name: "marker only in the middle", content: "please see <advisory severity=\"nit\">x</advisory>", wantOK: false},
		{name: "missing severity defaults to nit", content: `<advisory>check it</advisory>`, wantSeverity: "nit", wantNote: "check it", wantOK: true},
		{name: "empty note", content: RenderNote("nit", "  "), wantOK: false},
		{name: "unterminated opening tag", content: `<advisory severity="nit"`, wantOK: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			severity, note, ok := ParseNote(tc.content)
			if ok != tc.wantOK || severity != tc.wantSeverity || note != tc.wantNote {
				t.Fatalf("ParseNote(%q) = %q, %q, %v, want %q, %q, %v", tc.content, severity, note, ok, tc.wantSeverity, tc.wantNote, tc.wantOK)
			}
		})
	}
}
