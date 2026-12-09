package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// ResearchSource is the part of the research mode the tool needs. Keeping it an
// interface leaves the tools independent of the child runner.
type ResearchSource interface {
	// Run starts one research run and returns its report.
	Run(ctx context.Context, goal, scope, report string) (ResearchReport, error)
}

// ResearchReport is what a research run reports back, in the shape the tool
// renders. The runner fills it; the tool only formats it.
type ResearchReport struct {
	Mode             string
	PrefixPinned     bool
	PrefixReason     string
	Requests         int
	PromptTokens     int
	CompletionTokens int
	BudgetExhausted  bool
	Report           string
	// SessionPath is the child session file, named so the parent can point at
	// the transcript it does not carry.
	SessionPath string
}

// Research asks the research mode for an investigation on the parent's prefix.
type Research struct {
	source ResearchSource
}

// NewResearch returns the research tool. A nil source means the mode is not
// enabled and the tool is not registered.
func NewResearch(source ResearchSource) *Research {
	return &Research{source: source}
}

// Name implements Tool.
func (t *Research) Name() string {
	return "research"
}

// Description implements Tool.
func (t *Research) Description() string {
	return "Run one investigation on a child agent that shares this session's prompt prefix, on an empty history, with read-only tools. The child returns one report; its transcript stays out of this session. Depth is one: the child has no research tool. Use it for a question that needs many reads and no edits."
}

// Schema implements Tool.
func (t *Research) Schema() json.RawMessage {
	return Schema(map[string]any{
		"goal": map[string]any{
			"type":        "string",
			"description": "What the investigation must answer. One question, stated as a question.",
		},
		"scope": map[string]any{
			"type":        "string",
			"description": "What exactly to investigate: paths, packages, boundaries to stay inside.",
		},
		"report": map[string]any{
			"type":        "string",
			"description": "The form of the result you want: short lines, a file map, the full report.",
		},
	}, "goal")
}

// Execute implements Tool.
func (t *Research) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (Result, error) {
	var input struct {
		Goal   string `json:"goal"`
		Scope  string `json:"scope"`
		Report string `json:"report"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult("malformed arguments: " + err.Error()), nil
	}
	if err := required(requiredArgument("goal", &input.Goal)); err != nil {
		return errorResult(err.Error()), nil
	}

	out, err := t.source.Run(ctx, input.Goal, input.Scope, input.Report)
	if err != nil {
		return errorResult(fmt.Sprintf("research run: %v", err)), nil
	}

	return Result{Content: RenderResearch(out)}, nil
}

// RenderResearch formats one research report for the model. The mode and the
// pinning state are stated in words: an engine that silently ignores the pin
// reads as a cache hit, and the reader has to be able to tell the difference.
func RenderResearch(r ResearchReport) string {
	var out strings.Builder

	fmt.Fprintf(&out, "research mode: %s\n", r.Mode)
	if r.PrefixPinned {
		out.WriteString("shared prefix boundary: pinned\n")
	} else {
		reason := strings.TrimSpace(r.PrefixReason)
		if reason == "" {
			reason = "the engine did not confirm it"
		}
		fmt.Fprintf(&out, "shared prefix boundary: NOT pinned (%s); the prefix was re-read in full\n", reason)
	}
	fmt.Fprintf(&out, "model requests: %d, tokens: %d prompt / %d completion\n",
		r.Requests, r.PromptTokens, r.CompletionTokens)
	if r.BudgetExhausted {
		out.WriteString("budget exhausted: this report is partial, the run stopped on its request budget\n")
	}
	if r.SessionPath != "" {
		fmt.Fprintf(&out, "transcript: %s\n", r.SessionPath)
	}

	out.WriteString("\n")
	out.WriteString(r.Report)

	return out.String()
}
