package tools

import (
	"context"
	"encoding/json"
)

// RecallSource answers one recall query over the session history. It is the
// compaction feature's engine, injected so the tools stay independent of it.
type RecallSource interface {
	Recall(query string, page int) (string, error)
}

// Recall searches the session history a compaction summary left out.
type Recall struct {
	source RecallSource
}

// NewRecall returns the recall tool. A nil source means the feature is not
// enabled and the tool is not registered.
func NewRecall(source RecallSource) *Recall {
	return &Recall{source: source}
}

// Name implements Tool.
func (t *Recall) Name() string {
	return "recall"
}

// Description implements Tool.
func (t *Recall) Description() string {
	return "Search the raw session history, including the entries a compaction folded away. " +
		"Free text is ranked, a pattern is honored. #N expands one entry; #N:text pages a stored message body " +
		"and #N:path the file content a write stored, each with :offset, :offset:limit or :full. " +
		"mode:file searches written file content only, mode:touched aggregates the files by path, " +
		"mode:sessions searches every session of the project database (hits are labeled with the session handle). " +
		"page:N walks the results. The response is bounded: the marker that names the omitted part says how to continue."
}

// Schema implements Tool.
func (t *Recall) Schema() json.RawMessage {
	return Schema(map[string]any{
		"query": map[string]any{
			"type": "string",
			"description": "Text, regex, #N, #N:text, #N:path, and the tokens page:N and mode:file|touched|sessions. " +
				"Empty lists the newest entries.",
		},
		"page": map[string]any{
			"type":        "integer",
			"description": "1-based page of the results. Default: 1.",
		},
	})
}

// Execute implements Tool.
func (t *Recall) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (Result, error) {
	var input struct {
		Query string `json:"query"`
		Page  int    `json:"page"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if ctx.Err() != nil {
		return errorResult("recall cancelled: " + ctx.Err().Error()), nil
	}

	text, err := t.source.Recall(input.Query, input.Page)
	if err != nil {
		return errorResult(err.Error()), nil
	}

	return Result{Content: text}, nil
}
