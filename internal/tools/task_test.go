package tools_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/tools"
)

type recordingTaskController struct {
	root   string
	action string
	text   string
	err    error
}

func (c *recordingTaskController) OnToolAction(_ context.Context, root, action, text string) (string, error) {
	c.root, c.action, c.text = root, action, text
	if c.err != nil {
		return "", c.err
	}
	return "ok " + action, nil
}

func TestTaskToolStaticSchema(t *testing.T) {
	t.Parallel()

	ctrl := &recordingTaskController{}
	tool := tools.NewTask("/proj", func() tools.TaskController { return ctrl })
	if tool.Name() != "task" {
		t.Fatalf("Name() = %q, want task", tool.Name())
	}
	first := string(tool.Schema())
	second := string(tool.Schema())
	if first != second || !strings.Contains(first, `"set_code_review"`) || !strings.Contains(first, `"additionalProperties":false`) {
		t.Fatalf("Schema() = %s, want stable canonical enum schema", first)
	}
	desc := tool.Description()
	if !strings.Contains(desc, "PENDING -> PENDING") || !strings.Contains(desc, "cannot set it") {
		t.Fatalf("Description() = %q, want status rules and no set_done", desc)
	}
}

func TestTaskToolExecute(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		args       string
		wantAction string
		wantErr    bool
	}{
		{"review", `{"op":"set_code_review"}`, "set_code_review", false},
		{"pending", `{"op":"set_pending","text":"Which DB?"}`, "set_pending", false},
		{"canceled", `{"op":"set_canceled","text":"blocked"}`, "set_canceled", false},
		{"pending without text", `{"op":"set_pending"}`, "", true},
		{"canceled without text", `{"op":"set_canceled","text":"  "}`, "", true},
		{"done is refused", `{"op":"set_done"}`, "", true},
		{"bad JSON", `{`, "", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctrl := &recordingTaskController{}
			tool := tools.NewTask("/proj/alpha", func() tools.TaskController { return ctrl })
			result, err := tool.Execute(context.Background(), json.RawMessage(test.args), nil)
			if err != nil {
				t.Fatalf("Execute() returned a Go error: %v", err)
			}
			if result.IsError != test.wantErr {
				t.Fatalf("Execute(%s) IsError = %v, Content = %q", test.args, result.IsError, result.Content)
			}
			if !test.wantErr && (ctrl.action != test.wantAction || ctrl.root != "/proj/alpha") {
				t.Fatalf("controller got root=%q action=%q, want /proj/alpha %q", ctrl.root, ctrl.action, test.wantAction)
			}
			if test.wantAction == "set_pending" && ctrl.text != "Which DB?" {
				t.Fatalf("controller got text = %q", ctrl.text)
			}
		})
	}
}

func TestTaskToolWithoutController(t *testing.T) {
	t.Parallel()

	tool := tools.NewTask("/proj", nil)
	result, err := tool.Execute(context.Background(), json.RawMessage(`{"op":"set_code_review"}`), nil)
	if err != nil || !result.IsError {
		t.Fatalf("Execute() = (%+v, %v), want a tool-level refusal", result, err)
	}
}
