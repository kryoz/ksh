package tools

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/provider"
)

// defaultReadLines caps one read call. A file larger than this is paged, which
// keeps a single tool result inside the context budget.
const defaultReadLines = 2000

// maxReadBytes caps the rendered rows of one read call.
const maxReadBytes = 256 << 10

// maxImageBytes bounds the image payload of one read: a screenshot is a few
// hundred kilobytes, and a raw scan base64s into a request body no endpoint
// accepts.
const maxImageBytes = 5 << 20

// ReadFile serves a file as anchored rows: every line carries a five-letter
// handle that the edit tools address, so edits never name a line by number.
type ReadFile struct {
	root     string
	registry *anchor.Registry
	// vision reports whether the active model sees images. It is a reader, not
	// a bool, because the model is switched mid-session.
	vision func() bool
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
	return "Read a text file as anchored rows: a line number, a five-letter anchor, then the line. The number is for reading only: target edits by anchor, never by line number. Page long files with offset and limit; offset accepts a line number or a served anchor. An image file is served as an attachment when the model supports vision; otherwise it is refused as E_NOT_TEXT."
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

// WithVision installs the vision capability reader of the running model.
// Without it a read of an image file stays a refusal, which is the behaviour of
// a text-only model and the safe default.
func (t *ReadFile) WithVision(vision func() bool) *ReadFile {
	t.vision = vision

	return t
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

	path, err := ResolvePath(t.root, input.Path)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	// An image file is not anchored text. On a vision model it goes out as an
	// attachment; on any other model the refusal stays, so the model is told in
	// words that the harness cannot see the picture.
	if result, handled, imageErr := t.readImage(input.Path, path); handled {
		return result, imageErr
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
	if len(rows) == 1 && total == 1 {
		if content, ok := anchor.RowContent(rows[0]); ok && content == "" {
			return rows[0] + "\n[File is empty. Use replace to insert content.]"
		}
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

	lastAnchor, _ := anchor.AnchorOf(rows[len(rows)-1])

	return body + fmt.Sprintf("\n[Showing lines %d-%d of %d. Use offset=%d or offset=%s to continue.]",
		first, last, total, last+1, strconv.Quote(lastAnchor))
}

// readImage answers a read of an image file. handled says the path is an image
// and the caller must return this result. On a model without the vision
// capability nothing is handled and the anchored-text refusal stands: that code
// is the one the model already branches on.
func (t *ReadFile) readImage(argPath, path string) (Result, bool, error) {
	if t.vision == nil || !t.vision() {
		return Result{}, false, nil
	}

	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return Result{}, false, nil
	}
	head, err := readHead(path, anchor.SniffBytes)
	if err != nil {
		return Result{}, false, nil
	}
	mime := anchor.ImageMIME(head)
	if mime == "" {
		return Result{}, false, nil
	}
	if info.Size() > maxImageBytes {
		return errorResult(fmt.Sprintf(
			"[E_IMAGE_TOO_LARGE] %s is an image of %d bytes, over the %d byte limit. Downscale it, then read it again.",
			argPath, info.Size(), maxImageBytes)), true, nil
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		return errorResult("reading image: " + err.Error()), true, nil
	}

	return Result{
		Content: fmt.Sprintf("Attached image %s (%s, %d bytes).", argPath, mime, info.Size()),
		Images: []provider.Image{{
			MIME:     mime,
			DataB64:  base64.StdEncoding.EncodeToString(raw),
			Filename: argPath,
		}},
	}, true, nil
}

// readHead returns the first n bytes of a file, the prefix the format sniff
// needs.
func readHead(path string, n int) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()

	buf := make([]byte, n)
	read, err := file.Read(buf)
	if read == 0 {
		return nil, err
	}

	return buf[:read], nil
}
