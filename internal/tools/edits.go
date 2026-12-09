package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/anchor"
)

// Replace removes an anchored line range and writes new text in its place.
type Replace struct {
	root     string
	registry *anchor.Registry
}

// NewReplace returns the range replacement tool.
func NewReplace(root string, registry *anchor.Registry) *Replace {
	return &Replace{root: root, registry: registry}
}

// Name implements Tool.
func (t *Replace) Name() string {
	return "replace"
}

// Description implements Tool.
func (t *Replace) Description() string {
	return "Replace a range of lines with new text. Target the range by the first and last anchor from a read or grep row. An empty text deletes the range. A trailing line break sets the newline of the last line written instead of adding a blank line; a lone newline writes one blank line."
}

// Schema implements Tool.
func (t *Replace) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
		"remove_from": map[string]any{
			"type":        "string",
			"description": "Anchor of the first line to remove.",
		},
		"remove_to": map[string]any{
			"type":        "string",
			"description": "Anchor of the last line to remove.",
		},
		"text": map[string]any{
			"type":        "string",
			"description": "Exact text to write in place of the range. Empty deletes it.",
		},
	}, "path", "remove_from", "remove_to", "text")
}

// Execute implements Tool.
func (t *Replace) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path       string `json:"path"`
		RemoveFrom string `json:"remove_from"`
		RemoveTo   string `json:"remove_to"`
		Text       string `json:"text"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(
		requiredArgument("path", &input.Path),
		requiredArgument("remove_from", &input.RemoveFrom),
		requiredArgument("remove_to", &input.RemoveTo),
	); err != nil {
		return errorResult(err.Error()), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	result, err := t.registry.Replace(path, input.RemoveFrom, input.RemoveTo, input.Text)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderEdit("replaced", result), Path: input.Path}, nil
}

// ReplaceMatch rewrites occurrences of a fragment inside an anchored range.
type ReplaceMatch struct {
	root     string
	registry *anchor.Registry
}

// NewReplaceMatch returns the in-line replacement tool.
func NewReplaceMatch(root string, registry *anchor.Registry) *ReplaceMatch {
	return &ReplaceMatch{root: root, registry: registry}
}

// Name implements Tool.
func (t *ReplaceMatch) Name() string {
	return "replace_match"
}

// Description implements Tool.
func (t *ReplaceMatch) Description() string {
	return "Replace part of a line, or the same fragment on several lines of a range, without retyping the rest. The text around each match is kept untouched. Send only the fragment that changes. An occurrence whose edge touches an identifier character is refused with E_MATCH_NOT_ISOLATED unless allowEmbeddedMatch is set."
}

// Schema implements Tool.
func (t *ReplaceMatch) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
		"replace_from": map[string]any{
			"type":        "string",
			"description": "Anchor of the first line searched.",
		},
		"replace_to": map[string]any{
			"type":        "string",
			"description": "Anchor of the last line searched; same as replace_from for a single line.",
		},
		"match": map[string]any{
			"type":        "string",
			"description": "Exact text to find inside the selected lines. It stays within one line; a trailing line break is the line's own terminator.",
		},
		"replacement": map[string]any{
			"type":        "string",
			"description": "Replacement for every occurrence. Empty deletes the matches.",
		},
		"allowEmbeddedMatch": map[string]any{
			"type":        "boolean",
			"description": "Replace inside a larger identifier too.",
		},
	}, "path", "replace_from", "replace_to", "match", "replacement")
}

// Execute implements Tool.
func (t *ReplaceMatch) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path               string `json:"path"`
		ReplaceFrom        string `json:"replace_from"`
		ReplaceTo          string `json:"replace_to"`
		Match              string `json:"match"`
		Replacement        string `json:"replacement"`
		AllowEmbeddedMatch bool   `json:"allowEmbeddedMatch"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(
		requiredArgument("path", &input.Path),
		requiredArgument("replace_from", &input.ReplaceFrom),
		requiredArgument("replace_to", &input.ReplaceTo),
		requiredArgument("match", &input.Match),
	); err != nil {
		return errorResult(err.Error()), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	result, err := t.registry.ReplaceMatch(path, input.ReplaceFrom, input.ReplaceTo, input.Match, input.Replacement, input.AllowEmbeddedMatch)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderEdit("matched", result), Path: input.Path}, nil
}

// Insert writes text next to an anchored line.
type Insert struct {
	root     string
	registry *anchor.Registry
}

// NewInsert returns the insertion tool.
func NewInsert(root string, registry *anchor.Registry) *Insert {
	return &Insert{root: root, registry: registry}
}

// Name implements Tool.
func (t *Insert) Name() string {
	return "insert"
}

// Description implements Tool.
func (t *Insert) Description() string {
	return "Insert text next to an anchored line without removing it. The anchor line stays in place."
}

// Schema implements Tool.
func (t *Insert) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
		"anchor": map[string]any{
			"type":        "string",
			"description": "Anchor of the line to insert next to.",
		},
		"direction": map[string]any{
			"type":        "string",
			"description": "before or after the anchor line.",
			"enum":        []string{"before", "after"},
		},
		"text": map[string]any{
			"type":        "string",
			"description": "Exact text to insert. A lone newline writes one blank line.",
		},
	}, "path", "anchor", "direction", "text")
}

// Execute implements Tool.
func (t *Insert) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path      string `json:"path"`
		Anchor    string `json:"anchor"`
		Direction string `json:"direction"`
		Text      string `json:"text"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(
		requiredArgument("path", &input.Path),
		requiredArgument("anchor", &input.Anchor),
		requiredArgument("direction", &input.Direction),
	); err != nil {
		return errorResult(err.Error()), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	result, err := t.registry.Insert(path, input.Anchor, input.Direction, input.Text)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderEdit("inserted", result), Path: input.Path}, nil
}

// Undo reverts the last anchored change to a file.
type Undo struct {
	root     string
	registry *anchor.Registry
}

// NewUndo returns the undo tool.
func NewUndo(root string, registry *anchor.Registry) *Undo {
	return &Undo{root: root, registry: registry}
}

// Name implements Tool.
func (t *Undo) Name() string {
	return "undo_last_change"
}

// Description implements Tool.
func (t *Undo) Description() string {
	return "Undo the last anchored change to a file, restoring its previous content, byte order mark and line endings. Refused when the file changed after that edit."
}

// Schema implements Tool.
func (t *Undo) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
	}, "path")
}

// Execute implements Tool.
func (t *Undo) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(requiredArgument("path", &input.Path)); err != nil {
		return errorResult(err.Error()), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	result, err := t.registry.Undo(path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderEdit("undone", result), Path: input.Path}, nil
}

// Write replaces whole file content, for files that do not exist yet.
type Write struct {
	root     string
	registry *anchor.Registry
}

// NewWrite returns the whole-file writer.
func NewWrite(root string, registry *anchor.Registry) *Write {
	return &Write{root: root, registry: registry}
}

// Name implements Tool.
func (t *Write) Name() string {
	return "write"
}

// Description implements Tool.
func (t *Write) Description() string {
	return "Write content to a file, creating the file and its parent directories when missing. The written rows come back with fresh anchors, so the file is editable in the next call without a read; limit caps how many rows are echoed (default 120, max 400), and the rest is read with the read tool. Content carrying the \"N:anchor|\" gutter of a row you were shown is refused: write plain text. Editing an existing file uses replace, which keeps the surrounding lines intact."
}

// Schema implements Tool.
func (t *Write) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
		"content": map[string]any{
			"type":        "string",
			"description": "Full content to write.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Maximum number of written rows to echo with fresh anchors (default 120, max 400).",
		},
	}, "path", "content")
}

// Execute implements Tool.
func (t *Write) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path    string `json:"path"`
		Content string `json:"content"`
		Limit   int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(requiredArgument("path", &input.Path)); err != nil {
		return errorResult(err.Error()), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	result, err := t.registry.Write(path, input.Content, input.Limit)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderEdit("written", result), Path: input.Path}, nil
}

// required reports the empty arguments by their schema names. Naming them is
// the point: a refusal that says "argument 2" cannot be mapped back to a field
// the model sent, and the model retries blind.

// argument names one schema field for the required check.
type argument struct {
	name  string
	value *string
}

func required(fields ...argument) error {
	missing := []string{}
	for _, field := range fields {
		if strings.TrimSpace(*field.value) == "" {
			missing = append(missing, field.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("[E_BAD_SHAPE] missing %s", strings.Join(missing, ", "))
	}

	return nil
}

// requiredArgument binds a schema field name to the field that carries its
// value.
func requiredArgument(name string, value *string) argument {
	return argument{name: name, value: value}
}

// renderEdit formats the outcome of one edit for the model.
func renderEdit(verb string, result *anchor.Result) string {
	var out strings.Builder

	fmt.Fprintf(&out, "Successfully %s in %s. Added %d line(s), removed %d line(s).",
		verb, result.Path, result.Added, result.Removed)

	for _, warning := range result.Warnings {
		out.WriteString("\n")
		out.WriteString(warning)
	}

	if len(result.Rows) > 0 {
		out.WriteString("\n\nAnchors of the written file:\n")
		out.WriteString(strings.Join(result.Rows, "\n"))
	}

	if len(result.Diff) > 0 {
		out.WriteString("\n\n")
		out.WriteString(strings.Join(result.Diff, "\n"))
	}

	return out.String()
}
