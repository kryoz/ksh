package child

import (
	"encoding/json"
	"strings"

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
)

// stream turns the events of a child run into activity lines for the parent.
// It is stateful: assistant text arrives as deltas and leaves as one event at
// the end of the message, and the byte budget is counted over the whole run.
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
	s.line(protocol.ChildActivity{Kind: protocol.ActivityHead, Role: role, Mode: mode})
}

// event turns one child event into activity lines.
func (s *stream) event(ev protocol.Event) {
	switch ev.Type {
	case protocol.EventTurnStart:
		s.line(protocol.ChildActivity{Kind: protocol.ActivityTurn})
	case protocol.EventTextDelta:
		s.collect(ev.Data)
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
}

// flush writes the collected assistant text as one event.
func (s *stream) flush() {
	text := s.text.String()
	s.text.Reset()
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
	s.line(protocol.ChildActivity{
		Kind:    protocol.ActivityResult,
		CallID:  payload.ID,
		Name:    payload.Name,
		Content: clipText(payload.Content, activityResultClip),
		Bytes:   len(payload.Content),
		IsError: payload.IsError,
	})
}

// metrics reports the request metric of a child turn: the child shares the model
// of the parent, so its share of the window is the number a client shows while the
// run works. A request the analyzer priced without a window is no metric to show.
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
	s.emit(line)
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
