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
