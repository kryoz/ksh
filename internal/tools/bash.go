package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/rtk"
)

// maxBashBytes bounds captured shell output. It is a safety bound, not a
// preview: a command that prints the filesystem would fill the context window
// and cost the session its cache. The client shows the captured output in full.
const maxBashBytes = 512 << 10

// Progress of a running command: the newest output line travels to the client
// at this cadence, so a long build shows a moving tail instead of a frozen
// card. The cadence is a floor on events, not a promise of one per line.
const (
	bashProgressEvery = 250 * time.Millisecond
	bashProgressRunes = 120
	// bashPartialCap bounds the line a command is still writing: a program that
	// prints progress with carriage returns and no newline would otherwise grow
	// the carried tail without end.
	bashPartialCap = bashProgressRunes * 4
	bashReadChunk  = 32 << 10
	// bashDrainGrace is how long the reader keeps collecting after the process
	// exited, bounded so a background child holding the pipe cannot hang the run.
	bashDrainGrace = 2 * time.Second
	// bashDefaultTimeout bounds a command the model sent no timeout for.
	bashDefaultTimeout = 30 * time.Second
	// bashMaxTimeout is the longest run a model may ask for: a build or a test
	// suite fits, and a command that hangs is still cut within one turn.
	bashMaxTimeout = time.Hour
)

// bashRootCDNotice is what the model reads when its command carried a cd to the
// root it already stands in. The prompt has said a command needs no such prefix;
// the notice is the reply to the command that carried one, so it is the channel
// that can change what the model writes next.
const bashRootCDNotice = `[bash: dropped the leading cd to the root - the shell starts there, so write the command without it]`

// bashSeparators are the shell separators a leading cd can hand the command to.
var bashSeparators = []string{"&&", ";", "\n"}

// Bash runs shell commands in the project directory.
type Bash struct {
	root    string
	shell   string
	timeout time.Duration
	// rewriter is the optional rtk hook: it decides what shell command runs.
	rewriter *rtk.Rewriter
	// env is the environment the project's env files applied, as KEY=value
	// entries. The project keeps them as data instead of leaving them in the
	// process, so a shell command of this project gets them here and a project
	// running beside it does not inherit them.
	env []string
}

// bashOutput is what the reader collected from a running command.
type bashOutput struct {
	text string
	err  error
}

// NewBash returns a shell tool rooted at dir. timeout is the bound of a command
// the model sent no timeout for; a call may raise it up to bashMaxTimeout.
func NewBash(root, shell string, timeout time.Duration) *Bash {
	if shell == "" {
		shell = "/bin/sh"
	}
	if timeout <= 0 {
		timeout = bashDefaultTimeout
	}
	return &Bash{root: root, shell: shell, timeout: timeout}
}

// WithRewriter attaches the rtk command rewriter and returns the tool, so the
// wiring reads as one expression. A nil rewriter leaves commands untouched.
func (t *Bash) WithRewriter(rewriter *rtk.Rewriter) *Bash {
	t.rewriter = rewriter

	return t
}

// WithEnv gives the shell the environment of the project the tool is rooted in
// and returns the tool. The entries go on top of the process environment, so a
// key the project does not name keeps whatever the harness runs with.
func (t *Bash) WithEnv(env []string) *Bash {
	t.env = env

	return t
}

// Name implements Tool.
func (t *Bash) Name() string {
	return "bash"
}

// Description implements Tool.
func (t *Bash) Description() string {
	// The absolute root rides in the description: a model that only learns the
	// shell is rooted "in the project directory" prefixes every command with a
	// cd to a path it reads from the environment layer, and that path is
	// decoding tokens spent on nothing.
	dir := t.root

	where := "in the project directory"
	if dir != "" {
		where = "in the project directory `" + dir + "`"
	}

	return "Run a POSIX shell command " + where + ". The shell starts " +
		"there, so DO NOT prefix your command with `cd` to the project. `cd` inside one call does not carry " +
		"to the next. Returns combined stdout and stderr. A command is limited by timeout and will be killed after " +
		t.timeout.String() + " unless `timeout_seconds` (1 to " + fmt.Sprint(int(bashMaxTimeout/time.Second)) +
		") says otherwise: give a build or a test run the time it needs."
}

// Schema implements Tool.
func (t *Bash) Schema() json.RawMessage {
	return Schema(map[string]any{
		"command": map[string]any{
			"type":        "string",
			"description": "Shell command to run. The shell starts in the project root, so the command needs no leading cd to it.",
		},
		"timeout_seconds": map[string]any{
			"type":        "integer",
			"minimum":     1,
			"maximum":     int(bashMaxTimeout / time.Second),
			"description": "How long the command may run, in seconds; omit for the default.",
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

	timeout, timeoutErr := bashTimeout(t.timeout, input.TimeoutSeconds)
	if timeoutErr != nil {
		return Result{Content: timeoutErr.Error(), IsError: true}, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	run, dropped := stripRootCD(input.Command, t.root)
	command, notice, blocked := t.rewrite(runCtx, run)
	if blocked != "" {
		return Result{Content: blocked, IsError: true}, nil
	}
	if dropped {
		// The strip is a rewrite of the command, so the model is told what ran.
		// The result is also the one channel that reaches the model's next
		// command: the prompt has warned about the prefix, the result has not.
		notice = strings.TrimSpace(bashRootCDNotice + "\n" + notice)
	}

	cmd := exec.CommandContext(runCtx, t.shell, "-c", command)
	cmd.Dir = t.root
	ownProcessGroup(cmd)

	if len(t.env) > 0 {
		// The project's env files are its own, not the process's: the shell of
		// this project gets them on top of the harness environment.
		cmd.Env = append(os.Environ(), t.env...)
	}

	// One pipe carries stdout and stderr as a single ordered stream, so a long
	// run can report its progress while it writes and the whole output is still
	// captured for the result. Closing the parent's write end after Start is what
	// turns the process exit into the EOF the reader waits for.
	readEnd, writeEnd, pipeErr := os.Pipe()
	if pipeErr != nil {
		return Result{Content: "opening the output pipe: " + pipeErr.Error(), IsError: true}, nil
	}
	cmd.Stdout = writeEnd
	cmd.Stderr = writeEnd

	if err := cmd.Start(); err != nil {
		_ = readEnd.Close()
		_ = writeEnd.Close()
		return Result{Content: "starting command: " + err.Error(), IsError: true}, nil
	}
	_ = writeEnd.Close()

	// The reader runs beside the wait: a command that leaves a background child
	// holding the pipe keeps the stream open past its own exit, so the read end
	// is closed once the grace window ends and the reader stops on it.
	captured := make(chan bashOutput, 1)
	go func() {
		text, readErr := captureBashOutput(readEnd, emit)
		captured <- bashOutput{text: text, err: readErr}
	}()

	err := cmd.Wait()
	var out bashOutput
	select {
	case out = <-captured:
	case <-time.After(bashDrainGrace):
		_ = readEnd.Close()
		out = <-captured
	}
	_ = readEnd.Close()

	text := out.text
	if text == "" && out.err != nil {
		text = out.err.Error()
	}
	if notice != "" {
		// The model is told what actually ran: a rewritten command whose
		// rewrite it cannot see leaves it reasoning about a command that did
		// not happen.
		text = notice + "\n" + text
	}
	if runCtx.Err() == context.DeadlineExceeded {
		return Result{
			Content: fmt.Sprintf("%s\ncommand timed out after %s; timeout_seconds may give it up to %s", text, timeout, bashMaxTimeout),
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

// rewrite asks rtk what the command should become. It returns the command to
// run, the notice for the model, and a blocking message when rtk refused the
// command outright. Without a rewriter the command runs as the caller sent it.
func (t *Bash) rewrite(ctx context.Context, command string) (run, notice, blocked string) {
	run = command
	if t.rewriter == nil {
		return run, "", ""
	}

	decision := t.rewriter.Rewrite(ctx, command)
	switch {
	case decision.Blocked:
		return command, "", "[rtk blocked this command] " + decision.Detail
	case decision.Rewritten:
		run = decision.Command
		if t.rewriter.Config().ShowRewriteNotices {
			notice = rtk.RewriteNotice(command, decision.Command)
		}
	case decision.Reason == rtk.ReasonSuggestMode && t.rewriter.Config().ShowRewriteNotices:
		notice = rtk.SuggestNotice(decision.Detail)
	}

	return run, notice, ""
}

// captureBashOutput reads the output of a running command as it arrives: every
// byte lands in the captured text, and the newest line goes to emit at most
// every bashProgressEvery, so a long run shows a moving tail without one event
// per printed line.
func captureBashOutput(stream io.Reader, emit func(string)) (string, error) {
	reader := bufio.NewReaderSize(stream, bashReadChunk)
	buf := make([]byte, bashReadChunk)

	var (
		captured strings.Builder
		printed  int
		partial  string
		line     string
		lastSend time.Time
	)

	for {
		n, readErr := reader.Read(buf)
		if n > 0 {
			printed += n
			if room := maxBashBytes - captured.Len(); room > 0 {
				captured.Write(buf[:min(n, room)])
			}
			line, partial = splitBashTail(partial + string(buf[:n]))
			if len(partial) > bashPartialCap {
				partial = partial[len(partial)-bashPartialCap:]
			}
			if emit != nil && time.Since(lastSend) >= bashProgressEvery {
				if text := bashProgressLine(line, partial); text != "" {
					emit(text)
					lastSend = time.Now()
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return captured.String(), fmt.Errorf("reading command output: %w", readErr)
		}
	}

	text := captured.String()
	if printed > maxBashBytes {
		text += fmt.Sprintf("\n[bash: output cut at %d bytes, the command printed more. Redirect it to a file and read what you need.]",
			maxBashBytes)
	}
	return text, nil
}

// splitBashTail splits a chunk into its newest complete line and the partial
// line that follows it. Carrying the partial across chunks keeps the reported
// line whole no matter where a read happens to end.
func splitBashTail(chunk string) (line, partial string) {
	cut := strings.LastIndex(chunk, "\n")
	if cut < 0 {
		return "", chunk
	}

	line = chunk[:cut]
	if at := strings.LastIndex(line, "\n"); at >= 0 {
		line = line[at+1:]
	}
	return strings.TrimRight(line, "\r"), chunk[cut+1:]
}

// bashProgressLine is the run's current position: the newest complete line, or
// the line a command is still writing when there is no complete one yet.
func bashProgressLine(line, partial string) string {
	text := line
	if text == "" {
		text = partial
	}

	runes := []rune(strings.TrimSpace(text))
	if len(runes) > bashProgressRunes {
		runes = runes[len(runes)-bashProgressRunes:]
	}
	return string(runes)
}

// bashTimeout resolves the bound of one command: the tool default when the model
// sent none, else its value clamped to bashMaxTimeout. The clamp runs in seconds,
// before the conversion to a Duration, so a huge number cannot wrap negative.
func bashTimeout(def time.Duration, seconds int) (time.Duration, error) {
	switch {
	case seconds == 0:
		return def, nil
	case seconds < 0:
		return 0, fmt.Errorf("timeout_seconds must be a positive integer, got %d", seconds)
	}

	return min(time.Duration(seconds), bashMaxTimeout/time.Second) * time.Second, nil
}

// stripRootCD drops the leading "cd <root> &&" a model writes in front of a
// command that already starts in the root. The prefix costs the model its
// decoding time on an absolute path it does not need, hides the real command
// from the rtk rewriter, and changes nothing about where the shell runs, so the
// tool removes it and reports it as dropped. A target that is not the root, and
// a cd with nothing behind it, are left exactly as sent.
func stripRootCD(command, root string) (run string, dropped bool) {
	if root == "" {
		return command, false
	}
	rest, ok := strings.CutPrefix(strings.TrimLeft(command, " \t"), "cd")
	if !ok {
		return command, false
	}
	word, rest := bashWord(strings.TrimLeft(rest, " \t"))
	if target := unquoteWord(word); target != root && target != "." {
		return command, false
	}
	body, ok := bashSeparator(rest)
	if !ok || body == "" {
		return command, false
	}

	return body, true
}

// bashWord is the first word of a shell line and the text that follows it. A
// quoted run is one word, a separator ends it, and an unterminated quote leaves
// the rest as the word, which then matches no path.
func bashWord(text string) (word, rest string) {
	for i := 0; i < len(text); i++ {
		switch ch := text[i]; ch {
		case '\'', '"':
			for i++; i < len(text) && text[i] != ch; i++ {
			}
			if i >= len(text) {
				return text, ""
			}
		case ' ', '\t', '\n', ';':
			return text[:i], text[i:]
		}
	}

	return text, ""
}

// unquoteWord removes one layer of shell quotes around a word.
func unquoteWord(word string) string {
	if len(word) >= 2 && (word[0] == '\'' || word[0] == '"') && word[len(word)-1] == word[0] {
		return word[1 : len(word)-1]
	}

	return word
}

// bashSeparator is a command separator at the head of the text: it answers with
// the command that follows it.
func bashSeparator(text string) (string, bool) {
	text = strings.TrimLeft(text, " \t")
	for _, sep := range bashSeparators {
		if strings.HasPrefix(text, sep) {
			return strings.TrimLeft(text[len(sep):], " \t\n"), true
		}
	}

	return "", false
}
