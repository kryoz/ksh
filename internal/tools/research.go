package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Runner is the part of a child-run mode a tool needs. Keeping it an
// interface leaves the tools independent of the runner.
type Runner interface {
	// Run starts one child run and returns its report.
	Run(ctx context.Context, req RunRequest) (RunReport, error)
}

// RunRequest is the input of one child run.
type RunRequest struct {
	// Goal is what the run must deliver, stated as one piece of work.
	Goal string
	// Scope is the boundary of the run: paths, packages, the phase of a task.
	Scope string
	// Report is the form the caller wants the result in.
	Report string
	// Emit receives the activity of the run as lines, so a client can show the
	// child working while it works. Nil keeps the run silent.
	Emit func(chunk string)
}

// RunReport is what a child run reports back, in the shape the tools render.
// The runner fills it; the tool only formats it.
type RunReport struct {
	// Role is the name of the role the run took: research, todoist.
	Role         string
	Mode         string
	PrefixPinned bool
	PrefixReason string
	// OwnContext says the role ran on its own system prompt: the report states
	// its own context instead of a missed shared pin.
	OwnContext       bool
	Requests         int
	PromptTokens     int
	CompletionTokens int
	// Model and Effort name the model and the reasoning effort of the run.
	Model  string
	Effort string
	// TimedOut marks a run that hit its wall-clock deadline.
	TimedOut bool
	// WrappedUp marks a run that answered after the harness asked it to stop.
	WrappedUp bool
	// Cancelled marks a run the parent aborted: the report is partial, and the
	// edits a work role made are already in the project.
	Cancelled bool
	Report    string
	// SessionPath is the child session file, named so the parent can point at
	// the transcript it does not carry.
	SessionPath string
}

// Research asks the research mode for an investigation on the parent's prefix.
type Research struct {
	source Runner
}

// NewResearch returns the research tool. A nil source means the mode is not
// enabled and the tool is not registered.
func NewResearch(source Runner) *Research {
	return &Research{source: source}
}

// Name implements Tool.
func (t *Research) Name() string {
	return "research"
}

// Description implements Tool.
func (t *Research) Description() string {
	return "Run one investigation on a child agent that reads its own compact prompt, on an empty history, with read-only tools. The child returns one report; its transcript stays out of this session. Depth is one: the child has no research tool. Use it for a question that needs many reads and no edits."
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

	out, err := t.source.Run(ctx, RunRequest{
		Goal:   input.Goal,
		Scope:  input.Scope,
		Report: input.Report,
		Emit:   emit,
	})
	if err != nil {
		return errorResult(fmt.Sprintf("research run: %v", err)), nil
	}

	return Result{Content: RenderRun(out)}, nil
}

// RenderRun formats one child report for the model. The role, the mode and the
// context the run read are stated in words: an engine that silently ignores the
// pin reads as a cache hit, and a run that never shared a prefix must not read
// as one that missed a pin.
func RenderRun(r RunReport) string {
	var out strings.Builder

	fmt.Fprintf(&out, "%s mode: %s\n", r.Role, r.Mode)
	switch {
	case r.OwnContext:
		out.WriteString("context: the role's own prompt; the parent's prefix was not shared\n")
	case r.PrefixPinned:
		out.WriteString("shared prefix boundary: pinned\n")
	default:
		reason := strings.TrimSpace(r.PrefixReason)
		if reason == "" {
			reason = "the engine did not confirm it"
		}
		fmt.Fprintf(&out, "shared prefix boundary: NOT pinned (%s); the prefix was re-read in full\n", reason)
	}
	if r.Model != "" {
		fmt.Fprintf(&out, "model: %s", r.Model)
		if r.Effort != "" {
			fmt.Fprintf(&out, " (effort %s)", r.Effort)
		}
		out.WriteString("\n")
	}
	fmt.Fprintf(&out, "model requests: %d, tokens: %d prompt / %d completion\n",
		r.Requests, r.PromptTokens, r.CompletionTokens)
	if r.TimedOut {
		out.WriteString("time limit reached: this report is partial, the run stopped on its deadline\n")
	} else if r.WrappedUp {
		out.WriteString("time limit reached: the run stopped work and reported what it had\n")
	}
	if r.Cancelled {
		out.WriteString("cancelled: the parent aborted this run; the report is partial and any edits the run made are already in the project\n")
	}
	if r.SessionPath != "" {
		fmt.Fprintf(&out, "transcript: %s\n", r.SessionPath)
	}

	out.WriteString("\n")
	out.WriteString(r.Report)

	return out.String()
}
