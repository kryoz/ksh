package child

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/protocol"
)

// Bounds of the activity stream. The stream is a client's view of the run, not
// the model's context, so a call travels with its arguments and its answer: a
// client draws the work of a child as the blocks it draws anywhere else, and a
// block of a call needs the arguments and the result, not a note about them.
const (
	// activityArgsClip bounds the argument text of one call.
	activityArgsClip = 4000
	// activityTextClip bounds one assistant text of the child.
	activityTextClip = 2000
	// activityResultClip bounds the answer of one tool of the child.
	activityResultClip = 2000
	// activityMaxChars bounds one run's stream: a long run streams its shape,
	// not its log, and the cut is announced.
	activityMaxChars = 200000
	activityDone     = "activity truncated"
	// progressInterval bounds the silence of a child that is generating a model
	// answer or waiting on a tool: a client sees work even with no events.
	progressInterval = 2 * time.Second
)

// stream turns the events of a child run into activity lines for the parent.
// It is stateful: assistant text arrives as deltas and leaves as one event at
// the end of the message, and the byte budget is counted over the whole run.
type stream struct {
	emit   func(string)
	spent  int
	text   strings.Builder
	phase  string
	bytes  int
	lastAt time.Time
}

// newStream returns a stream writing to emit. A nil emit drops every line, so
// a caller that asks for no activity costs nothing on the run's hot path.
func newStream(emit func(string)) *stream {
	return &stream{emit: emit}
}

// brief is what a run tells about itself before its work: who runs, the task
// the parent asked for, the scope and the report form it was given, and the
// bounds the run works under.
type brief struct {
	role, mode, goal, scope, report, bounds string
	timeoutMs                               int
}

// head opens the stream with the brief of the run: the line a client keys the
// whole output on. The task and the limits ride it, so a reader sees what the
// child is on and what it may do without opening the call's modal. Long texts
// are clipped to the text bound: the brief is a caption, the first user
// message of the run holds the whole words.
func (s *stream) head(b brief) {
	s.line(protocol.ChildActivity{
		Kind:       protocol.ActivityHead,
		Role:       b.role,
		Mode:       b.mode,
		Goal:       clipText(b.goal, activityTextClip),
		Scope:      clipText(b.scope, activityTextClip),
		ReportForm: clipText(b.report, activityTextClip),
		Bounds:     b.bounds,
		TimeoutMs:  b.timeoutMs,
	})
}

// event turns one child event into activity lines.
func (s *stream) event(ev protocol.Event) {
	switch ev.Type {
	case protocol.EventTurnStart:
		s.phase = "thinking"
		s.bytes = 0
		s.line(protocol.ChildActivity{Kind: protocol.ActivityTurn})
	case protocol.EventTextDelta:
		s.collect(ev.Data)
	case protocol.EventThinkingDelta:
		s.thinking(ev.Data)
	case protocol.EventToolCallDelta:
		s.arguments(ev.Data)
	case protocol.EventMessageEnd:
		s.flush()
	case protocol.EventToolStart:
		s.call(ev.Data)
	case protocol.EventToolEnd:
		s.result(ev.Data)
	case protocol.EventRequestReport:
		s.metrics(ev.Data)
	}
}

// collect keeps an assistant text delta; the text leaves as one event at the end
// of the message, so the stream never shows a fragment of a word.
func (s *stream) collect(data []byte) {
	var payload protocol.TextDeltaData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.text.WriteString(payload.Text)
	s.phase = "writing"
	s.bytes += len(payload.Text)
}

// thinking counts reasoning the model streams before it writes or calls a tool.
func (s *stream) thinking(data []byte) {
	var payload protocol.ThinkingDeltaData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.phase = "thinking"
	s.bytes += len(payload.Thinking)
}

// arguments counts the call arguments the model is writing.
func (s *stream) arguments(data []byte) {
	var payload protocol.ToolCallDeltaData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.phase = "arguments"
	s.bytes = payload.Bytes
}

// flush writes the collected assistant text as one event.
func (s *stream) flush() {
	text := s.text.String()
	s.text.Reset()
	s.phase = ""
	s.bytes = 0
	if strings.TrimSpace(text) == "" {
		return
	}
	s.line(protocol.ChildActivity{Kind: protocol.ActivityText, Text: clipText(text, activityTextClip)})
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
	s.phase = "running " + name
	s.bytes = 0
	s.line(protocol.ChildActivity{
		Kind:   protocol.ActivityCall,
		CallID: payload.ID,
		Name:   name,
		Args:   clipText(string(payload.Args), activityArgsClip),
	})
}

// result reports what a tool of the child answered. The size is the true one,
// so a client states the volume the clip hid.
func (s *stream) result(data []byte) {
	var payload protocol.ToolEndData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	s.phase = "thinking"
	s.bytes = 0
	s.line(protocol.ChildActivity{
		Kind:    protocol.ActivityResult,
		CallID:  payload.ID,
		Name:    payload.Name,
		Content: clipText(payload.Content, activityResultClip),
		Bytes:   len(payload.Content),
		IsError: payload.IsError,
	})
}

// metrics reports the request metric of a child turn against the window of the
// child's own model. A request the analyzer priced without a window is no metric
// to show.
func (s *stream) metrics(data []byte) {
	var payload protocol.RequestReportData
	if err := json.Unmarshal(data, &payload); err != nil {
		return
	}
	var report struct {
		Totals analysis.Totals `json:"totals"`
	}
	if err := json.Unmarshal(payload.Report, &report); err != nil {
		return
	}
	totals := report.Totals
	if totals.PromptTokens <= 0 {
		return
	}
	s.line(protocol.ChildActivity{
		Kind:          protocol.ActivityCtx,
		PromptTokens:  totals.PromptTokens,
		ContextWindow: totals.ContextWindow,
		WindowUsed:    totals.WindowUsed,
	})
}

// line writes one activity line, under the byte budget of the run. Past the
// budget the stream says it stopped and goes quiet: a client must read a cut
// as a cut, not as a run that finished.
func (s *stream) line(activity protocol.ChildActivity) {
	if s.emit == nil || s.spent >= activityMaxChars {
		return
	}
	data, err := json.Marshal(activity)
	if err != nil {
		return
	}
	line := string(data) + "\n"
	if s.spent+len(line) > activityMaxChars {
		s.spent = activityMaxChars
		s.note(activityDone)

		return
	}
	s.spent += len(line)
	s.lastAt = time.Now()
	s.emit(line)
}

// progress writes one throttled note about what the child is waiting on, so a
// client sees movement while the model generates a long answer in silence.
func (s *stream) progress(now time.Time) {
	if s.emit == nil || s.spent >= activityMaxChars || s.phase == "" {
		return
	}
	if now.Sub(s.lastAt) < progressInterval {
		return
	}
	text := s.phase
	if s.bytes > 0 {
		text += " " + progressSize(s.bytes)
	}
	s.line(protocol.ChildActivity{Kind: protocol.ActivityNote, Text: text})
}

// note writes a harness word about the stream itself. It rides the budget
// guard of line, so it is the one line a cut stream always ends on.
func (s *stream) note(text string) {
	if s.emit == nil {
		return
	}
	data, err := json.Marshal(protocol.ChildActivity{Kind: protocol.ActivityNote, Text: text})
	if err != nil {
		return
	}
	s.emit(string(data) + "\n")
}

// clipText shortens a text to n runes, marking the cut.
func clipText(text string, n int) string {
	runes := []rune(text)
	if len(runes) <= n {
		return text
	}

	return string(runes[:n]) + "..."
}

// progressSize is the byte volume a progress note shows.
func progressSize(n int) string {
	if n >= 1024 {
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	}

	return strconv.Itoa(n) + " B"
}
