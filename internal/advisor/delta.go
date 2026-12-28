package advisor

import (
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// AdvisoryMarker opens every note the advisor delivers to the main agent.
// Delta rendering drops messages carrying it, so the advisor never reviews
// its own notes back.
const AdvisoryMarker = "<advisory"

// RenderDelta renders the transcript delta as text for the advisor: role,
// content, tool calls with names and arguments, and tool results. Advisor
// notes delivered as steers or follow-ups are filtered out, so the advisor
// does not review its own output. The render is bounded per message so one
// huge tool result cannot flood the review.
func RenderDelta(messages []provider.Message) string {
	var b strings.Builder
	for _, msg := range messages {
		if isAdvisoryMessage(msg) {
			continue
		}
		switch msg.Role {
		case provider.RoleUser:
			fmt.Fprintf(&b, "[user]\n%s\n", truncateDelta(msg.Content))
		case provider.RoleAssistant:
			if strings.TrimSpace(msg.Content) != "" {
				fmt.Fprintf(&b, "[assistant]\n%s\n", truncateDelta(msg.Content))
			}
			for _, call := range msg.ToolCalls {
				fmt.Fprintf(&b, "[assistant tool_call] %s %s\n", call.Name, truncateDelta(string(call.Args)))
			}
		case provider.RoleTool:
			fmt.Fprintf(&b, "[tool_result %s]\n%s\n", msg.Name, truncateDelta(msg.Content))
		default:
			fmt.Fprintf(&b, "[%s]\n%s\n", msg.Role, truncateDelta(msg.Content))
		}
	}
	return strings.TrimSpace(b.String())
}

// isAdvisoryMessage reports whether a message is one of the advisor's own
// delivered notes.
func isAdvisoryMessage(msg provider.Message) bool {
	return strings.Contains(msg.Content, AdvisoryMarker)
}

// truncateDelta caps one message in the delta render. The full history stays
// in the session; the advisor reads a bounded summary of what happened.
func truncateDelta(text string) string {
	const maxDeltaMessage = 8000
	if len(text) <= maxDeltaMessage {
		return text
	}
	return text[:maxDeltaMessage] + "\n[... truncated]"
}

// RenderNote renders one note as the user message the main agent reads: the
// marker names the severity and the guidance, so the agent knows a concern
// or blocker is not a user instruction to obey blindly.
func RenderNote(severity, note string) string {
	return fmt.Sprintf(`<advisory severity="%s" guidance="weigh, don't blindly obey">
%s
</advisory>`, severity, note)
}

// ParseNote splits a RenderNote envelope back into its severity and note.
// The second return is false for any message that is not one of the
// advisor's own notes, so a replay can tell an advisor note from a user
// prompt by the prefix alone, without a marker on the stored message.
func ParseNote(content string) (severity, note string, ok bool) {
	if !strings.HasPrefix(content, AdvisoryMarker) {
		return "", "", false
	}
	open := strings.Index(content, ">")
	if open < 0 {
		return "", "", false
	}
	severity = attrValue(content[:open], "severity")
	if severity == "" {
		severity = SeverityNit
	}
	rest := strings.TrimSpace(content[open+1:])
	rest = strings.TrimSuffix(rest, "</advisory>")
	note = strings.TrimSpace(rest)
	if note == "" {
		return "", "", false
	}
	return severity, note, true
}

// attrValue reads one quoted attribute of an opening tag, or "" when absent.
func attrValue(tag, name string) string {
	key := name + `="`
	i := strings.Index(tag, key)
	if i < 0 {
		return ""
	}
	rest := tag[i+len(key):]
	j := strings.IndexByte(rest, '"')
	if j < 0 {
		return ""
	}
	return rest[:j]
}
