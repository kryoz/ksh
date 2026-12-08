package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"
)

// maxBashBytes bounds captured shell output. It is a safety bound, not a
// preview: a command that prints the filesystem would fill the context window
// and cost the session its cache. The client shows the captured output in full.
const maxBashBytes = 512 << 10

// Bash runs shell commands in the project directory.
type Bash struct {
	root    string
	shell   string
	timeout time.Duration
}

// NewBash returns a shell tool rooted at dir with a per-command timeout.
func NewBash(root, shell string, timeout time.Duration) *Bash {
	if shell == "" {
		shell = "/bin/sh"
	}
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	return &Bash{root: root, shell: shell, timeout: timeout}
}

// Name implements Tool.
func (t *Bash) Name() string {
	return "bash"
}

// Description implements Tool.
func (t *Bash) Description() string {
	return "Run a POSIX shell command in the project directory. Returns combined stdout and stderr."
}

// Schema implements Tool.
func (t *Bash) Schema() json.RawMessage {
	return Schema(map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "Shell command to run.",
		},
		"timeout_seconds": map[string]any{
			"type":        "integer",
			"description": "Per-command timeout, capped by the harness default.",
		},
	}, "command")
}

// Execute implements Tool.
func (t *Bash) Execute(ctx context.Context, args json.RawMessage, emit func(string)) (Result, error) {
	var input struct {
		Command        string `json:"command"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return Result{Content: "malformed arguments: " + err.Error(), IsError: true}, nil
	}
	if input.Command == "" {
		return Result{Content: "command is required", IsError: true}, nil
	}

	timeout := t.timeout
	if input.TimeoutSeconds > 0 && time.Duration(input.TimeoutSeconds)*time.Second < timeout {
		timeout = time.Duration(input.TimeoutSeconds) * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, t.shell, "-c", input.Command)
	cmd.Dir = t.root

	out, err := cmd.CombinedOutput()
	text := capBashText(string(out))
	if runCtx.Err() == context.DeadlineExceeded {
		return Result{
			Content: fmt.Sprintf("%s\ncommand timed out after %s", text, timeout),
			IsError: true,
		}, nil
	}
	if err != nil {
		exit := "unknown"
		if exitErr, ok := err.(*exec.ExitError); ok {
			exit = fmt.Sprint(exitErr.ExitCode())
		}
		if text == "" {
			text = err.Error()
		}
		return Result{
			Content: fmt.Sprintf("%s\nexit code: %s", text, exit),
			IsError: true,
		}, nil
	}
	if text == "" {
		text = "(no output)\n"
	}
	return Result{Content: text}, nil
}

// capBashText keeps the head of an oversized run and names the cut: a silent
// bound would read as the whole output, and the model would act on that.
func capBashText(text string) string {
	if len(text) <= maxBashBytes {
		return text
	}

	return fmt.Sprintf("%s\n[bash: output cut at %d bytes, the command printed more. Redirect it to a file and read what you need.]",
		text[:maxBashBytes], maxBashBytes)
}
