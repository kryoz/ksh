package acp

import (
	"encoding/json"
	"path/filepath"

	"strings"
)

// Tool call kinds of ACP v1.
const (
	kindRead    = "read"
	kindSearch  = "search"
	kindEdit    = "edit"
	kindExecute = "execute"
	kindFetch   = "fetch"
	kindOther   = "other"
)

// toolKinds names the kind of every harness tool by name. A name that is not
// here (an MCP server tool) is other.
var toolKinds = map[string]string{
	"read":             kindRead,
	"grep":             kindSearch,
	"find":             kindSearch,
	"recall":           kindSearch,
	"replace":          kindEdit,
	"replace_match":    kindEdit,
	"insert":           kindEdit,
	"write":            kindEdit,
	"undo_last_change": kindEdit,
	"bash":             kindExecute,
	"web_search":       kindFetch,
	"web_fetch":        kindFetch,
	"lsp_diagnostics":  kindOther,
	"todo":             kindOther,
	"research":         kindOther,
	"memory_search":    kindOther,
	"memory_get":       kindOther,
	"memory_propose":   kindOther,
}

// gatedTools are the tools that change the project or the machine. The gate
// asks the client before each of them runs; every other tool runs unchecked.
var gatedTools = map[string]bool{
	"bash":             true,
	"write":            true,
	"replace":          true,
	"replace_match":    true,
	"insert":           true,
	"undo_last_change": true,
}

// titleArgs are the arguments a client reads first in the title of a call, in
// order of preference: the path a tool edits, the command a shell runs.
var titleArgs = []string{"command", "path", "url", "query", "goal", "id"}

// titleLimit bounds the title of a call: it is a line in a tool card, not the
// arguments themselves.
const titleLimit = 120

// isGated reports whether the client is asked before the tool runs.
func isGated(name string) bool {
	return gatedTools[name]
}

// toolKind returns the ACP kind of a tool by name.
func toolKind(name string) string {
	if kind, ok := toolKinds[name]; ok {
		return kind
	}

	return kindOther
}

// describe builds the call a client shows for one tool call: its kind, a
// title read off the arguments, the locations it names and the raw input.
// root turns a project-relative path into a location; an arguments document
// that is not an object leaves the title the bare name.
func describe(name string, args json.RawMessage, root string) toolCall {
	call := toolCall{Title: name, Kind: toolKind(name)}

	fields := map[string]any{}
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return call
	}
	call.RawInput = args

	if summary := firstString(fields, titleArgs); summary != "" {
		call.Title = name + ": " + truncate(summary, titleLimit)
	}
	if path, ok := fields["path"].(string); ok && path != "" {
		call.Locations = []toolLocation{{Path: locate(root, path)}}
	}

	return call
}

// firstString returns the first string argument of the keys, in order.
func firstString(fields map[string]any, keys []string) string {
	for _, key := range keys {
		if text, ok := fields[key].(string); ok && strings.TrimSpace(text) != "" {
			return text
		}
	}

	return ""
}

// locate turns the path argument of a call into the path a client opens.
func locate(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(root, path)
}

// truncate cuts a one-line summary to limit runes, naming the cut.
func truncate(text string, limit int) string {
	text = strings.Join(strings.Fields(text), " ")
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}

	return string(runes[:limit]) + "..."
}
