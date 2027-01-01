package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// maxFindResults caps a file listing.
const maxFindResults = 1000

// Find lists project files matching a glob, using ripgrep's file walker so
// .gitignore keeps being respected.
type Find struct {
	root   string
	binary string

	// env is the environment of the project, as KEY=value entries, given to the
	// listing binary on top of the harness environment.
	env []string
}

// NewFind returns a file listing tool.
func NewFind(root, binary string) *Find {
	if binary == "" {
		binary = "rg"
	}

	return &Find{root: root, binary: binary}
}

// WithEnv gives the listing binary the environment of the project the tool is
// rooted in and returns the tool.
func (t *Find) WithEnv(env []string) *Find {
	t.env = env

	return t
}

// Name implements Tool.
func (t *Find) Name() string {
	return "find"
}

// Description implements Tool.
func (t *Find) Description() string {
	return "Find files by glob pattern, returning paths relative to the project root. Respects .gitignore."
}

// Schema implements Tool.
func (t *Find) Schema() json.RawMessage {
	return Schema(map[string]any{
		"pattern": map[string]any{
			"type":        "string",
			"description": "Glob pattern relative to the project root, e.g. src/**/*.go. Without a slash it matches file names at any depth.",
		},
		"path": map[string]any{
			"type":        "string",
			"description": "Directory to search (default the project root).",
		},
		"limit": map[string]any{
			"type":        "integer",
			"description": "Maximum number of results (default 1000).",
		},
	}, "pattern")
}

// Execute implements Tool.
func (t *Find) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Pattern string `json:"pattern"`
		Path    string `json:"path"`
		Limit   int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if input.Pattern == "" {
		return errorResult("pattern is required"), nil
	}
	if input.Limit <= 0 {
		input.Limit = maxFindResults
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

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

	argv := []string{"--files", "--hidden", "--no-config", "--sort=path", "--glob", "!.git", "--glob", input.Pattern, searchPath}

	cmd := exec.CommandContext(ctx, t.binary, argv...)
	cmd.Dir = t.root
	if len(t.env) > 0 {
		cmd.Env = append(os.Environ(), t.env...)
	}

	out, err := cmd.Output()
	if err != nil && !noMatches(err) {
		return errorResult(fmt.Sprintf("find failed: %v", err)), nil
	}

	paths := strings.FieldsFunc(string(out), func(r rune) bool { return r == '\n' || r == '\r' })
	sort.Strings(paths)

	note := ""
	if len(paths) > input.Limit {
		note = fmt.Sprintf("\n... (%d more results not listed; narrow the pattern)", len(paths)-input.Limit)
		paths = paths[:input.Limit]
	}

	for index, path := range paths {
		paths[index] = displayPath(root, path)
	}

	if len(paths) == 0 {
		return Result{Content: "No matching files."}, nil
	}

	return Result{Content: strings.Join(paths, "\n") + note}, nil
}
