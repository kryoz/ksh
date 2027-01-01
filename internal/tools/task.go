package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// TaskController applies a status change requested by the built-in task tool.
type TaskController interface {
	OnToolAction(ctx context.Context, root, action, text string) (string, error)
}

// Task is the built-in status tool of a task run. Its static description and
// schema are fixed at build time so the prompt cache prefix stays stable.
type Task struct {
	root       string
	controller func() TaskController
}

// NewTask returns the status tool for one project root.
func NewTask(root string, controller func() TaskController) *Task {
	return &Task{root: root, controller: controller}
}

func (t *Task) Name() string {
	return "task"
}

func (t *Task) Description() string {
	return "Manage the status of the current queued task. Ops: set_code_review (hand off a coding task from IN PROGRESS to CODE REVIEW early; the manager does this automatically when the coding turn settles), set_pending (pause with a question or reason, text required), set_canceled (cancel with a reason, text required). PENDING is only allowed from IN PROGRESS or CODE REVIEW, and PENDING -> PENDING is forbidden. DONE is set by the manager after code review (or when a common task settles); the agent cannot set it."
}

func (t *Task) Schema() json.RawMessage {
	return Schema(map[string]any{
		"op": map[string]any{
			"type": "string",
			"enum": []string{"set_code_review", "set_pending", "set_canceled"},
		},
		"text": map[string]any{
			"type": "string",
		},
	}, "op")
}

func (t *Task) Execute(ctx context.Context, args json.RawMessage, _ func(string)) (Result, error) {
	var input struct {
		Op   string `json:"op"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return errorResult(fmt.Sprintf("[E_BAD_SHAPE] decoding task args: %v", err)), nil
	}
	switch input.Op {
	case "set_code_review", "set_pending", "set_canceled":
	default:
		return errorResult(fmt.Sprintf("[E_BAD_SHAPE] unknown task op %q", input.Op)), nil
	}
	if input.Op != "set_code_review" && strings.TrimSpace(input.Text) == "" {
		return errorResult(fmt.Sprintf("[E_BAD_SHAPE] %s needs a non-empty text", input.Op)), nil
	}
	var ctrl TaskController
	if t.controller != nil {
		ctrl = t.controller()
	}
	if ctrl == nil {
		return errorResult("task status control is not available"), nil
	}
	reply, err := ctrl.OnToolAction(ctx, t.root, input.Op, input.Text)
	if err != nil {
		return errorResult(err.Error()), nil
	}
	return Result{Content: reply}, nil
}
