package tools

import (
	"encoding/json"
	"strings"
)

// gatedTools are the tools that change the project or the machine. Every
// transport that asks the user before a tool runs gates exactly this set: one
// table, so the gate of one client cannot drift from the gate of another.
var gatedTools = map[string]bool{
	"bash":             true,
	"write":            true,
	"edit":             true,
	"replace_match":    true,
	"insert":           true,
	"undo_last_change": true,
}

// titleArgs are the arguments a client reads first in the title of a call, in
// order of preference: the path a tool edits, the command a shell runs.
var titleArgs = []string{"command", "path", "url", "query", "goal", "id"}

// titleLimit bounds the title of a call: it is a line in a card, not the
// arguments themselves.
const titleLimit = 120

// IsGated reports whether the user is asked before the tool runs.
func IsGated(name string) bool {
	return gatedTools[name]
}

// CallTitle is the one-line summary of a tool call: the name of the tool and
// the first argument a reader cares about. Every client that shows a call - an
// editor, a web page - titles it the same way.
func CallTitle(name string, args json.RawMessage) string {
	var fields map[string]any
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return name
	}

	for _, key := range titleArgs {
		text, ok := fields[key].(string)
		if !ok || strings.TrimSpace(text) == "" {
			continue
		}

		return name + ": " + truncateTitle(text, titleLimit)
	}

	return name
}

// truncateTitle cuts a one-line summary to the limit, naming the cut.
func truncateTitle(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}

	return string(runes[:limit]) + "..."
}
