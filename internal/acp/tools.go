package acp

import (
	"encoding/json"
	"path/filepath"

	"github.com/kryoz/ksh/internal/tools"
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
	"edit":             kindEdit,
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

// isGated reports whether the client is asked before the tool runs. The set is
// the shared table of the tools package, so the gate of one client cannot drift
// from the gate of another.
func isGated(name string) bool {
	return tools.IsGated(name)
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
	call := toolCall{Title: tools.CallTitle(name, args), Kind: toolKind(name)}

	fields := map[string]any{}
	if err := json.Unmarshal(args, &fields); err != nil || fields == nil {
		return call
	}
	call.RawInput = args
	if path, ok := fields["path"].(string); ok && path != "" {
		call.Locations = []toolLocation{{Path: locate(root, path)}}
	}

	return call
}

// locate turns the path argument of a call into the path a client opens.
func locate(root, path string) string {
	if filepath.IsAbs(path) {
		return path
	}

	return filepath.Join(root, path)
}
