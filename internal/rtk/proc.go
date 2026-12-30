package rtk

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// procResult is what a finished process left behind: its exit code and both
// streams, which is everything the rtk protocol speaks in.
type procResult struct {
	code   int
	stdout string
	stderr string
}

// run executes a command and returns its stdout. A non-zero exit is an error.
func run(ctx context.Context, timeout time.Duration, name string, args ...string) (string, error) {
	out, err := runCapture(ctx, timeout, name, args...)
	if err != nil {
		return "", err
	}
	if out.code != 0 {
		return "", fmt.Errorf("%s exited with %d: %s", name, out.code, firstLine(out.stderr, out.stdout))
	}

	return out.stdout, nil
}

// runCapture executes a command and collects both streams. A non-zero exit is
// reported as an ExitError so the caller can read the code: rtk answers
// through exit codes, so they are data, not failure.
func runCapture(ctx context.Context, timeout time.Duration, name string, args ...string) (procResult, error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	out := procResult{code: 0, stdout: stdout.String(), stderr: stderr.String()}
	if err == nil {
		return out, nil
	}

	var exit *exec.ExitError
	if asExit(err, &exit) {
		out.code = exit.ExitCode()

		return out, err
	}
	out.code = -1

	return out, fmt.Errorf("running %s: %w", name, err)
}

func asExit(err error, target **exec.ExitError) bool {
	exit, ok := err.(*exec.ExitError)
	if !ok {
		return false
	}
	*target = exit

	return true
}

// firstLine returns the first non-blank line of the candidates that has one.
func firstLine(candidates ...string) string {
	for _, text := range candidates {
		line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}

	return ""
}
