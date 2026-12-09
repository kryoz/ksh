package rtk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Time bounds of the rtk calls. The rewrite probe runs on every bash call, so
// it is cached; the availability probe is refreshed only when it goes stale.
const (
	rewriteTimeout = 3 * time.Second
	probeTimeout   = 5 * time.Second
	probeTTL       = 30 * time.Second
)

// Reasons a rewrite request settles on.
const (
	ReasonEmpty       = "empty"
	ReasonAlreadyRTK  = "already_rtk"
	ReasonNoRewrite   = "no_rewrite"
	ReasonDenied      = "denied"
	ReasonUnavailable = "unavailable"
	ReasonFailed      = "failed"
	ReasonRewritten   = "rewritten"
	ReasonDisabled    = "disabled"
	ReasonSuggestMode = "suggest_mode"
)

// Decision is the outcome of one rewrite request. Command is always safe to
// run: a rewrite that did not happen leaves it as the caller sent it.
type Decision struct {
	Command   string
	Rewritten bool
	Blocked   bool
	Reason    string
	Detail    string
}

// Rewriter asks the installed rtk binary what a command should become. rtk
// stays the source of truth for command support: the harness keeps no copy of
// its rewrite rules.
type Rewriter struct {
	cfg Config

	mu        sync.Mutex
	path      string
	available bool
	checked   time.Time
	lastErr   string
}

// NewRewriter returns a rewriter for the given configuration.
func NewRewriter(cfg Config) *Rewriter {
	return &Rewriter{cfg: cfg.Normalized()}
}

// Config returns the configuration the rewriter runs with.
func (r *Rewriter) Config() Config {
	return r.cfg
}

// SetConfig replaces the configuration of a running rewriter.
func (r *Rewriter) SetConfig(cfg Config) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.cfg = cfg.Normalized()
	// The next call resolves the configured binary again.
	r.available = false
	r.checked = time.Time{}
}

// Available reports whether the rtk binary answers, probing at most once per
// probeTTL. The returned string is the resolved path, or why it is missing.
func (r *Rewriter) Available(ctx context.Context) (bool, string) {
	r.mu.Lock()
	cfg, path, fresh := r.cfg, r.path, time.Since(r.checked) < probeTTL && r.available
	last := r.lastErr
	r.mu.Unlock()

	if fresh {
		return true, path
	}

	resolved, err := r.resolve(ctx, cfg.Binary)
	r.mu.Lock()
	r.checked = time.Now()
	r.lastErr = ""
	if err != nil {
		r.available = false
		r.path = ""
		r.lastErr = err.Error()
	} else {
		r.available = true
		r.path = resolved
	}
	r.mu.Unlock()

	if err != nil {
		if last == "" {
			last = err.Error()
		}

		return false, last
	}

	return true, resolved
}

// resolve turns the configured name into an executable path, falling back to
// the bare name so a PATH lookup still runs.
func (r *Rewriter) resolve(ctx context.Context, name string) (string, error) {
	path, err := exec.LookPath(name)
	if err != nil {
		return "", fmt.Errorf("rtk executable %q is not on PATH: %w", name, err)
	}
	if _, err := run(ctx, probeTimeout, path, "--version"); err != nil {
		return "", fmt.Errorf("rtk at %s is not usable: %w", path, err)
	}

	return path, nil
}

// Rewrite asks rtk what command should run. The guard is what makes the
// feature safe: with the binary gone, and guardWhenMissing on, the original
// command runs untouched.
func (r *Rewriter) Rewrite(ctx context.Context, command string) Decision {
	trimmed := strings.TrimSpace(command)
	if trimmed == "" {
		return Decision{Command: command, Reason: ReasonEmpty}
	}
	if !r.cfg.Enabled {
		return Decision{Command: command, Reason: ReasonDisabled}
	}
	if _, rest := splitLeadingEnv(trimmed); isRTKInvocation(rest) {
		return Decision{Command: command, Reason: ReasonAlreadyRTK}
	}
	if available, _ := r.Available(ctx); !available {
		if r.cfg.GuardWhenMissing {
			return Decision{Command: command, Reason: ReasonUnavailable}
		}
		r.mu.Lock()
		detail := r.lastErr
		r.mu.Unlock()

		return Decision{Command: command, Reason: ReasonUnavailable, Detail: detail}
	}

	out, execErr := r.runRewrite(ctx, trimmed)
	switch {
	case execErr != nil:
		return Decision{Command: command, Reason: ReasonFailed, Detail: execErr.Error()}
	case out.code == 1:
		return Decision{Command: command, Reason: ReasonNoRewrite}
	case out.code == 2:
		detail := strings.TrimSpace(out.stderr)
		if detail == "" {
			detail = "rtk denied the command"
		}

		return Decision{Command: command, Reason: ReasonDenied, Blocked: out.stderr != "", Detail: detail}
	case out.code == 0 || out.code == 3:
		rewritten := strings.TrimSpace(out.stdout)
		if rewritten == "" {
			return Decision{Command: command, Reason: ReasonFailed, Detail: "rtk returned empty output"}
		}
		if rewritten == trimmed {
			return Decision{Command: command, Reason: ReasonNoRewrite}
		}
		final := applyRTKDatabaseScope(rewritten)
		if r.cfg.Mode == ModeSuggest {
			return Decision{Command: command, Reason: ReasonSuggestMode, Detail: final}
		}

		return Decision{Command: final, Rewritten: true, Reason: ReasonRewritten, Detail: final}
	default:
		return Decision{Command: command, Reason: ReasonFailed, Detail: fmt.Sprintf("unexpected rtk exit code %d", out.code)}
	}
}

func (r *Rewriter) runRewrite(ctx context.Context, command string) (procResult, error) {
	r.mu.Lock()
	path := r.path
	r.mu.Unlock()
	if path == "" {
		path = r.cfg.Binary
	}

	out, err := runCapture(ctx, rewriteTimeout, path, "rewrite", command)
	if err != nil {
		var exit *exec.ExitError
		// rtk signals its decision through the exit code, so a non-zero code
		// is an answer, not a failure. Only a real exec error is one.
		if errors.As(err, &exit) {
			out.code = exit.ExitCode()

			return out, nil
		}

		return procResult{}, err
	}

	return out, nil
}

// applyRTKDatabaseScope points the rewritten command at a history database of
// its own, so rtk tracking of harness runs cannot touch a project-scoped DB
// the operator configured.
func applyRTKDatabaseScope(command string) string {
	if hasRTKDatabaseScope(command) || os.Getenv("RTK_DB_PATH") != "" {
		return command
	}
	target := filepath.Join(os.TempDir(), "ksh-rtk", "history.db")

	return "export RTK_DB_PATH=" + shellSingleQuote(target) + "; " + command
}

func hasRTKDatabaseScope(command string) bool {
	trimmed := strings.TrimLeft(command, " \t")
	if strings.HasPrefix(trimmed, "export RTK_DB_PATH=") {
		return true
	}
	_, rest := splitLeadingEnv(trimmed)

	return len(rest) < len(trimmed)
}

// splitLeadingEnv splits a leading run of NAME=value assignments from the
// command they prefix.
func splitLeadingEnv(command string) (env, rest string) {
	at := 0
	for at < len(command) {
		name, value, next, ok := readEnvAssignment(command[at:])
		if !ok {
			break
		}
		at += next
		env += name + "=" + value + " "
	}

	return strings.TrimSpace(env), strings.TrimLeft(command[at:], " \t")
}

// readEnvAssignment reads one leading NAME=value assignment and reports how
// many bytes it took, quotes included.
func readEnvAssignment(text string) (name, value string, size int, ok bool) {
	at := 0
	for at < len(text) && (isNameByte(text[at]) || text[at] == '_') {
		at++
	}
	if at == 0 || at >= len(text) || text[at] != '=' {
		return "", "", 0, false
	}
	name, at = text[:at], at+1
	if at >= len(text) {
		return "", "", 0, false
	}

	switch text[at] {
	case '\'':
		end := at + 1
		for end < len(text) && text[end] != '\'' {
			end++
		}
		if end >= len(text) {
			return "", "", 0, false
		}
		value, end = text[at:end+1], end+1
		skipSpace(text, &end)

		return name, value, end, true
	case '"':
		end := at + 1
		for end < len(text) && text[end] != '"' {
			if text[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(text) {
			return "", "", 0, false
		}
		value, end = text[at:end+1], end+1
		skipSpace(text, &end)

		return name, value, end, true
	}
	end := at
	for end < len(text) && text[end] != ' ' && text[end] != '\t' {
		end++
	}
	value = text[at:end]
	skipSpace(text, &end)

	return name, value, end, true
}

func skipSpace(text string, at *int) {
	for *at < len(text) && (text[*at] == ' ' || text[*at] == '\t') {
		*at++
	}
}

func isNameByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// isRTKInvocation reports whether a command already calls rtk, so a rewritten
// command is never rewritten again.
func isRTKInvocation(command string) bool {
	first, _, _ := strings.Cut(strings.TrimLeft(command, " \t"), " ")

	return first == "rtk"
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}
