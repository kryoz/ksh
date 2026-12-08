package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/anchor"
)

// defaultReadLines caps one read call. A file larger than this is paged, which
// keeps a single tool result inside the context budget.
const defaultReadLines = 2000

// maxReadBytes caps the rendered rows of one read call.
const maxReadBytes = 256 << 10

// ReadFile serves a file as anchored rows: every line carries a five-letter
// handle that the edit tools address, so edits never name a line by number.
type ReadFile struct {
	root     string
	registry *anchor.Registry
}

// NewRead returns a reader whose anchors live in the given registry.
func NewRead(root string, registry *anchor.Registry) *ReadFile {
	return &ReadFile{root: root, registry: registry}
}

// Name implements Tool.
func (t *ReadFile) Name() string {
	return "read"
}

// Description implements Tool.
func (t *ReadFile) Description() string {
	return "Read a text file inside the project as anchor-prefixed rows: a five-letter anchor, the separator, then the line. Target edits by anchor, never by line number. Page long files with offset and limit; offset accepts a line number or a served anchor."
}

// Schema implements Tool.
func (t *ReadFile) Schema() json.RawMessage {
	return Schema(map[string]any{
		"path": map[string]any{
			"type":        "string",
			"description": "File path relative to the project root.",
		},
		"offset": map[string]any{
			"type":        []string{"integer", "string"},
			"description": "1-indexed line number, or a served anchor to start from that line.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Maximum number of lines to return.",
		},
	}, "path")
}

// Execute implements Tool.
func (t *ReadFile) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Path   string          `json:"path"`
		Offset json.RawMessage `json:"offset"`
		Limit  int             `json:"limit"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if input.Path == "" {
		return errorResult("path is required"), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	path, err := SafePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	start, err := t.startLine(path, input.Offset)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	limit := input.Limit
	if limit <= 0 {
		limit = defaultReadLines
	}

	rows, err := t.registry.Serve(path, start, start+limit-1)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	total, err := t.registry.Lines(path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: renderRead(input.Path, rows, start, total)}, nil
}

// startLine turns the offset argument into a line number. A number addresses
// a line directly; a string is resolved as an anchor, which is how a model
// continues from the row it was last shown.
func (t *ReadFile) startLine(path string, raw json.RawMessage) (int, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return 1, nil
	}

	var number int
	if err := json.Unmarshal(raw, &number); err == nil {
		if number < 1 {
			return 0, fmt.Errorf("[E_BAD_SHAPE] offset must be a positive integer, got %d", number)
		}
		return number, nil
	}

	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, fmt.Errorf("[E_BAD_SHAPE] offset must be a line number or a served anchor")
	}

	return t.registry.LineOf(path, text)
}

// renderRead assembles rows plus the paging note a model needs to continue.
func renderRead(path string, rows []string, start, total int) string {
	if len(rows) == 1 && strings.TrimPrefix(rows[0], strings.SplitN(rows[0], anchor.Sep, 2)[0]+anchor.Sep) == "" && total == 1 {
		return rows[0] + "\n[File is empty. Use replace to insert content.]"
	}

	if start > total {
		return fmt.Sprintf("Offset %d is beyond the end of %s (%d lines total). Use offset=1 to read from the start.", start, path, total)
	}

	first := start
	last := start + len(rows) - 1

	body := strings.Join(rows, "\n")
	if len(body) > maxReadBytes {
		cut := strings.LastIndex(body[:maxReadBytes], "\n")
		if cut <= 0 {
			cut = maxReadBytes
		}
		kept := body[:cut]
		last = first + strings.Count(kept, "\n")
		body = kept + fmt.Sprintf("\n[Read stopped at the byte limit; continue with offset=%d.]", last+1)
		return body
	}

	if last >= total {
		return body
	}

	lastAnchor := strings.SplitN(rows[len(rows)-1], anchor.Sep, 2)[0]

	return body + fmt.Sprintf("\n[Showing lines %d-%d of %d. Use offset=%d or offset=%s to continue.]",
		first, last, total, last+1, strconv.Quote(lastAnchor))
}
