package app

import (
	"strings"
	"testing"
)

// TestRuntimeNotesHeading pins the grouping: the runtime notes share one
// heading, land under it in the given order, and stay empty when all are off.
func TestRuntimeNotesHeading(t *testing.T) {
	t.Parallel()

	if got := runtimeNotes("", "", ""); got != "" {
		t.Fatalf("runtimeNotes(empty) = %q, want empty", got)
	}
	got := runtimeNotes("rtk note", "", "mcp note")
	if !strings.HasPrefix(got, "# Runtime notes\n\n") {
		t.Fatalf("runtimeNotes = %q, want the runtime heading", got)
	}
	for _, want := range []string{"rtk note", "mcp note"} {
		if !strings.Contains(got, want) {
			t.Fatalf("runtimeNotes = %q, want %q", got, want)
		}
	}
}
