package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/kryoz/ksh/internal/lsp"
)

// DiagnosticSource is the part of the language server layer the diagnostics
// tool needs. Keeping it an interface here means the tool does not import the
// manager's lifecycle.
type DiagnosticSource interface {
	// Check syncs one file to its server and waits for the report.
	Check(ctx context.Context, path string) (report string, owned bool, err error)
	// Cached returns the last report for a file without starting anything.
	Cached(path string) (report string, owned bool, err error)
}

// Diagnostics exposes language server findings to the model.
type Diagnostics struct {
	root   string
	source DiagnosticSource
}

// NewDiagnostics returns the diagnostics tool for one project. A nil source
// means no language server is configured and the tool is not registered.
func NewDiagnostics(root string, source DiagnosticSource) *Diagnostics {
	return &Diagnostics{root: root, source: source}
}

// Name implements Tool.
func (t *Diagnostics) Name() string {
	return "lsp_diagnostics"
}

// Description implements Tool.
func (t *Diagnostics) Description() string {
	return "Read language server diagnostics for files: the compiler-grade errors and warnings a language server reports. An empty report for a file means the check ran and found nothing; a file with no report was never checked, which is not the same claim. mode all syncs the file to the server and waits for a fresh report, mode cached reads only what an earlier check left behind."
}

// Schema implements Tool.
func (t *Diagnostics) Schema() json.RawMessage {
	return Schema(map[string]any{
		"paths": map[string]any{
			"type":        "array",
			"description": "File paths relative to the project root.",
			"items":       map[string]any{"type": "string"},
		},
		"mode": map[string]any{
			"type":        "string",
			"description": "all syncs and waits for a fresh report, cached reads the last one. Default all.",
			"enum":        []string{"all", "cached"},
		},
	}, "paths")
}

// Execute implements Tool.
func (t *Diagnostics) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Paths []string `json:"paths"`
		Mode  string   `json:"mode"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if len(input.Paths) == 0 {
		return errorResult("[E_BAD_SHAPE] missing paths"), nil
	}
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	reports := make([]string, 0, len(input.Paths))
	for _, wanted := range input.Paths {
		path, err := SafePath(ctx, t.root, wanted)
		if err != nil {
			reports = append(reports, fmt.Sprintf("%s: %v", wanted, err))

			continue
		}

		var (
			report string
			owned  bool
		)
		if input.Mode == "cached" {
			report, owned, err = t.source.Cached(path)
		} else {
			report, owned, err = t.source.Check(ctx, path)
		}

		reports = append(reports, describeReport(wanted, report, owned, err))
	}

	return Result{Content: strings.Join(reports, "\n")}, nil
}

// describeReport turns one check outcome into a line the model can act on.
func describeReport(path, report string, owned bool, err error) string {
	switch {
	case errors.Is(err, lsp.ErrNoServer):
		return fmt.Sprintf("%s: no language server owns this file, it has not been checked.", path)
	case errors.Is(err, lsp.ErrDisabled):
		return fmt.Sprintf("%s: language server checks are disabled in this project.", path)
	case err != nil:
		return fmt.Sprintf("%s: %v", path, err)
	case !owned:
		return fmt.Sprintf("%s: no language server owns this file, it has not been checked.", path)
	default:
		return report
	}
}
