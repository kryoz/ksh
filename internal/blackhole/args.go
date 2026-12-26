package blackhole

import (
	"encoding/json"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// argKeys are the argument fields that carry what a call was about, in the
// order a summary prefers: the file a tool edited, the command it ran, the
// pattern it searched for.
var argKeys = []string{"path", "command", "pattern", "query", "goal", "text", "content", "match", "replacement"}

// fileKinds maps a tool name to the section its path belongs to. The write tool
// creates, the anchored tools edit, the read tools only look.
var fileKinds = map[string]string{
	"write":            "Created",
	"edit":             "Modified",
	"replace_match":    "Modified",
	"insert":           "Modified",
	"undo_last_change": "Modified",
	"read":             "Read",
	"grep":             "Read",
	"find":             "Read",
}

// argString reads one string field of a tool call's arguments. A call whose
// arguments are not a JSON object yields nothing: a summary reports what it can
// read, it never guesses.
func argString(args json.RawMessage, key string) string {
	if len(args) == 0 {
		return ""
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(args, &fields); err != nil {
		return ""
	}
	raw, ok := fields[key]
	if !ok {
		return ""
	}
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return ""
	}

	return value
}

// argSummary is the one line a tool call is remembered by.
func argSummary(call provider.ToolCall) string {
	for _, key := range argKeys {
		if value := argString(call.Args, key); value != "" {
			return clipLine(value, argClip)
		}
	}

	return ""
}

// looksFailed reports a tool result that speaks a failure. The session stores a
// tool result as text only, so the marker of a failure is the wording of the
// tool that produced it: an anchor code, an exit code, a timeout.
func looksFailed(text string) bool {
	head, tail := firstLine(text), lastLine(text)
	switch {
	case strings.HasPrefix(head, "[E_"),
		strings.HasPrefix(head, "unknown tool"),
		strings.HasPrefix(head, "malformed arguments"),
		strings.HasPrefix(head, "tool ") && strings.Contains(head, " failed:"),
		strings.Contains(tail, "exit code:"),
		strings.Contains(tail, "command timed out"):
		return true
	default:
		return false
	}
}
