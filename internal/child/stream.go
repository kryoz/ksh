package child

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/protocol"
)

// Activity line sigils. A child run streams its work to the parent's tool call
// as one line per event, and the sigil is the type a client styles by:
// '#' a note, '>' a tool call, '<' a tool result, '|' assistant text,
// 't' a turn separator.
const (
	activityTurn   = 't'
	activityCall   = '>'
	activityResult = '<'
	activityText   = '|'
	activityNote   = '#'
)

const (
	// activityHead is the word the first line of every stream carries: a client
	// reads the role off it and knows the output is a subagent's work.
	activityHead = "subagent"
	// activityClip bounds one activity line: the stream is a shape of the run,
	// not a transcript, so an argument list and an answer are named, not quoted.
	activityClip     = 90
	activityTextClip = 220
	// activityMaxChars bounds one run's stream: the parent's tool output is model
	// context, so a long run streams its shape, not its log.
	activityMaxChars = 16000
	activityDone     = "activity truncated"
)

// stream turns the events of a child run into activity lines for the parent.
// It is stateful: assistant text arrives as deltas and leaves as one line, and
// the byte budget is counted over the whole run.
type stream struct {
	emit  func(string)
	spent int
	text  strings.Builder
}

// newStream returns a stream writing to emit. A nil emit drops every line, so
// a caller that asks for no activity costs nothing on the run's hot path.
func newStream(emit func(string)) *stream {
	return &stream{emit: emit}
}

// head opens the stream with the role and the mode, the one line a client keys
// the whole output on.
func (s *stream) head(role, mode string) {
	s.line(activityNote, activityHead+" "+role+" "+mode)
}

// event turns one child event into activity lines.
func (s *stream) event(ev protocol.Event) {
	switch ev.Type {
	case protocol.EventTurnStart:
		s.line(activityTurn, "turn")
	case protocol.EventTextDelta:
		s.collect(ev.Data)
	case protocol.EventMessageEnd:
		s.flush()
	case protocol.EventToolStart:
		s.call(ev.Data)
	case protocol.EventToolEnd:
		s.result(ev.Data)
	}
}

// collect keeps an assistant text delta; the text leaves as one line at the end
// of the message, so the stream never shows a fragment of a word.
func (s *stream) collect(data []byte) {
	var payload protocol.TextDeltaData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.text.WriteString(payload.Text)
}

// flush writes the collected assistant text as one line.
func (s *stream) flush() {
	text := oneLine(s.text.String())
	s.text.Reset()
	if text == "" {
		return
	}
	s.line(activityText, clipText(text, activityTextClip))
}

// call reports a tool the child started.
func (s *stream) call(data []byte) {
	var payload protocol.ToolStartData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.flush()
	name := payload.Name
	if name == "" {
		name = "tool"
	}
	s.line(activityCall, name+" "+clipText(oneLine(string(payload.Args)), activityClip))
}

// result reports what a tool of the child answered.
func (s *stream) result(data []byte) {
	var payload protocol.ToolEndData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	status := "ok"
	if payload.IsError {
		status = "error"
	}
	s.line(activityResult, payload.Name+" "+status+" "+strconv.Itoa(len(payload.Content))+"b")
}

// line writes one activity line, under the byte budget of the run. Past the
// budget the stream says it stopped and goes quiet: a client must read a cut
// as a cut, not as a run that finished.
func (s *stream) line(sigil byte, text string) {
	if s.emit == nil || s.spent >= activityMaxChars {
		return
	}
	line := string(sigil) + " " + text + "\n"
	if s.spent+len(line) > activityMaxChars {
		s.spent = activityMaxChars + len(activityDone)
		s.emit(string(activityNote) + " " + activityDone + "\n")

		return
	}
	s.spent += len(line)
	s.emit(line)
}

// oneLine folds a text to a single line: an activity stream is one line per
// event, and a newline inside a text would read as two events.
func oneLine(text string) string {
	return strings.Join(strings.Fields(strings.ReplaceAll(text, "\r", " ")), " ")
}

// clipText shortens a text to n runes, marking the cut.
func clipText(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}

	return string(runes[:n]) + "..."
}
