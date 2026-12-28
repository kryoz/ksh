package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// AdviseSink receives one note from the advisor. It returns the ack the
// advisor reads back: a note accepted by the emission guard is delivered to
// the main agent, a dropped one answers with the reason it was dropped.
type AdviseSink func(ctx context.Context, note, severity string) string

// Advise is the advisor's only way to report a note. It is not in the main
// agent's registry: the schema is part of the advisor's own prefix only.
type Advise struct {
	sink AdviseSink
}

// NewAdvise returns the advise tool bound to one review's sink.
func NewAdvise(sink AdviseSink) *Advise {
	return &Advise{sink: sink}
}

// Name implements Tool.
func (t *Advise) Name() string {
	return "advise"
}

// Description implements Tool.
func (t *Advise) Description() string {
	return "Report one note about the main agent's recent work. severity is nit (style, low risk), concern (material risk, wrong direction) or blocker (the work will waste effort or come out broken). A nit never interrupts the run; concern and blocker may bring the run back. Silence is better than a note: call this only for a concrete risk or a fact proved by the transcript."
}

// Schema implements Tool.
func (t *Advise) Schema() json.RawMessage {
	return Schema(map[string]any{
		"note": map[string]any{
			"type":        "string",
			"description": "The note, one concrete risk or fact, in one or two sentences.",
		},
		"severity": map[string]any{
			"type":        "string",
			"enum":        []string{"nit", "concern", "blocker"},
			"description": "How serious the note is. Defaults to nit.",
		},
	}, "note")
}

// Execute implements Tool.
func (t *Advise) Execute(ctx context.Context, args json.RawMessage, _ func(chunk string)) (Result, error) {
	var params struct {
		Note     string `json:"note"`
		Severity string `json:"severity"`
	}
	if err := json.Unmarshal(args, &params); err != nil {
		return Result{Content: fmt.Sprintf("advise: decoding args: %v", err), IsError: true}, nil
	}
	note := strings.TrimSpace(params.Note)
	if note == "" {
		return Result{Content: "advise: note is required", IsError: true}, nil
	}
	severity := strings.ToLower(strings.TrimSpace(params.Severity))
	if severity == "" {
		severity = "nit"
	}
	switch severity {
	case "nit", "concern", "blocker":
	default:
		return Result{Content: fmt.Sprintf("advise: severity %q is not one of nit, concern, blocker", params.Severity), IsError: true}, nil
	}
	if t.sink == nil {
		return Result{Content: "advise: no reviewer is listening", IsError: true}, nil
	}
	return Result{Content: t.sink(ctx, note, severity)}, nil
}
