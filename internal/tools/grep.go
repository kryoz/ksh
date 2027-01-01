package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/anchor"
)

// maxGrepBytes bounds one search result.
const maxGrepBytes = 200 << 10

// Grep searches project files with ripgrep and serves every hit as an anchored
// row, so a matched line can be edited without reading the file first.
type Grep struct {
	root     string
	binary   string
	registry *anchor.Registry

	// env is the environment of the project, as KEY=value entries, given to the
	// search binary on top of the harness environment.
	env []string
}

// NewGrep returns a search tool rooted at dir.
func NewGrep(root, binary string, registry *anchor.Registry) *Grep {
	if binary == "" {
		binary = "rg"
	}

	return &Grep{root: root, binary: binary, registry: registry}
}

// WithEnv gives the search binary the environment of the project the tool is
// rooted in and returns the tool. The entries go on top of the harness
// environment, so a key the project does not name keeps what the harness runs with.
func (t *Grep) WithEnv(env []string) *Grep {
	t.env = env

	return t
}

// Name implements Tool.
func (t *Grep) Name() string {
	return "grep"
}

// Description implements Tool.
func (t *Grep) Description() string {
	return "Search project files with ripgrep. Hits come back as served rows, with context lines, editable without a separate read."
}

// Schema implements Tool.
func (t *Grep) Schema() json.RawMessage {
	return Schema(map[string]any{
		"pattern": map[string]any{
			"type":        "string",
			"description": "Ripgrep pattern (Rust regex syntax).",
		},
		"path": map[string]any{
			"type":        "string",
			"description": "File or directory to search (default the project root).",
		},
		"glob": map[string]any{
			"type":        "string",
			"description": "Glob filter for file names, e.g. *.go.",
		},
		"ignoreCase": map[string]any{
			"type":        "boolean",
			"description": "Case-insensitive matching.",
		},
		"context": map[string]any{
			"type":        "integer",
			"description": "Lines of context before and after each match.",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Maximum number of matched lines to return (default 100).",
		},
	}, "pattern")
}

// Execute implements Tool.
func (t *Grep) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		Glob       string `json:"glob"`
		IgnoreCase bool   `json:"ignoreCase"`
		Context    int    `json:"context"`
		Limit      int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if input.Pattern == "" {
		return errorResult("pattern is required"), nil
	}
	if input.Limit <= 0 {
		input.Limit = 100
	}
	if input.Context < 0 {
		return errorResult("[E_BAD_SHAPE] context must not be negative"), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	// The anchor registry is keyed by the resolved path, so search must walk
	// and serve that spelling even when the project root is reached via a symlink.
	root, err := ResolvePath(t.root, "")
	if err != nil {
		return errorResult(err.Error()), nil
	}
	searchPath := root
	if input.Path != "" {
		resolved, err := ResolvePath(t.root, input.Path)
		if err != nil {
			return errorResult(err.Error()), nil
		}
		searchPath = resolved
	}

	// Arguments go to ripgrep as an argv array, never through a shell, so a
	// pattern cannot inject a command.
	argv := []string{"--json", "--hidden", "--no-config", "--max-count", strconv.Itoa(input.Limit), "--glob", "!.git"}
	if input.Context > 0 {
		argv = append(argv, "--context", strconv.Itoa(input.Context))
	}
	if input.IgnoreCase {
		argv = append(argv, "--ignore-case")
	}
	if input.Glob != "" {
		argv = append(argv, "--glob", input.Glob)
	}
	argv = append(argv, "--", input.Pattern, searchPath)

	cmd := exec.CommandContext(ctx, t.binary, argv...)
	cmd.Dir = t.root
	if len(t.env) > 0 {
		cmd.Env = append(os.Environ(), t.env...)
	}

	out, err := cmd.Output()
	if err != nil && !noMatches(err) {
		return errorResult(fmt.Sprintf("grep failed: %v", err)), nil
	}

	body, matches := t.render(string(out), root)
	if matches == 0 {
		return Result{Content: "No matches found."}, nil
	}

	return Result{Content: capText(body, maxGrepBytes)}, nil
}

// hit is one output row of a search, match or context.
type hit struct {
	line    int
	matched bool
}

// render groups ripgrep's JSON events by file and prints anchored rows.
func (t *Grep) render(output, root string) (string, int) {
	type group struct {
		path string
		hits []hit
	}

	var (
		groups  []*group
		byPath  = map[string]*group{}
		matches int
	)

	scanner := bufio.NewScanner(strings.NewReader(output))
	scanner.Buffer(make([]byte, 0, 64*1024), 1<<20)

	for scanner.Scan() {
		event, ok := decodeEvent(scanner.Text())
		if !ok {
			continue
		}

		if event.kind == "match" {
			matches++
		}

		item, found := byPath[event.path]
		if !found {
			item = &group{path: event.path}
			byPath[event.path] = item
			groups = append(groups, item)
		}
		item.hits = append(item.hits, hit{line: event.line, matched: event.kind == "match"})
	}

	var out strings.Builder
	for _, item := range groups {
		relative := displayPath(root, item.path)
		lines := make([]int, 0, len(item.hits))
		for _, entry := range item.hits {
			lines = append(lines, entry.line)
		}

		view, err := t.registry.FileView(item.path, lines)
		if err != nil {
			continue
		}

		fmt.Fprintf(&out, "=== %s ===\n", relative)
		for _, entry := range item.hits {
			anchorOf := view.AnchorAt(entry.line)
			if anchorOf == "" {
				continue
			}
			separator := ":"
			if !entry.matched {
				separator = "-"
			}
			out.WriteString(view.RowAt(entry.line, separator))
			out.WriteString("\n")
		}
	}

	return out.String(), matches
}

// event is the subset of a ripgrep JSON record the tool needs.
type event struct {
	kind string
	path string
	line int
}

// decodeEvent parses one ripgrep JSON line.
func decodeEvent(raw string) (event, bool) {
	var record struct {
		Type string `json:"type"`
		Data struct {
			Path struct {
				Text string `json:"text"`
			} `json:"path"`
			LineNumber int `json:"line_number"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(raw), &record); err != nil {
		return event{}, false
	}
	if record.Type != "match" && record.Type != "context" {
		return event{}, false
	}
	if record.Data.Path.Text == "" {
		return event{}, false
	}

	return event{
		kind: record.Type,
		path: record.Data.Path.Text,
		line: record.Data.LineNumber,
	}, true
}

// displayPath shortens an absolute path to the project-relative form.
func displayPath(root, path string) string {
	relative, err := filepath.Rel(root, path)
	if err != nil || strings.HasPrefix(relative, "..") {
		return path
	}

	return relative
}

// noMatches reports ripgrep exit code 1, which means "no matches found".
func noMatches(err error) bool {
	exitErr, ok := err.(*exec.ExitError)

	return ok && exitErr.ExitCode() == 1
}

func capText(text string, limit int) string {
	if len(text) <= limit {
		return text
	}

	return text[:limit] + "\n[grep: output truncated; refine the pattern or narrow the path.]"
}
