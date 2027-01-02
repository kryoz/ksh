package protocol

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Kinds of a child activity line: the event of a child run, named so a client
// styles it.
const (
	// ActivityHead opens a stream: it names the role and the mode of the run,
	// carries the brief of the run - the task, the scope, the report form, the
	// bounds and the wall-clock limit - and is the line a client keys the whole
	// output on.
	ActivityHead = "head"
	// ActivityTurn marks a turn of the child model.
	ActivityTurn = "turn"
	// ActivityText is assistant text the child wrote.
	ActivityText = "text"
	// ActivityCall is a tool the child started, with its arguments.
	ActivityCall = "call"
	// ActivityResult is what a tool of the child answered.
	ActivityResult = "result"
	// ActivityCtx is the request metric of one child turn: how full the window
	// of the child's own model was when the child sent its request.
	ActivityCtx = "ctx"
	// ActivityNote is a harness word about the run: the stream's own state.
	ActivityNote = "note"
)

// ChildActivity is one event of a child run's activity stream. The stream rides
// the text channel of a tool update as one JSON object per line, so a client
// that knows the shape draws the run as blocks and a client that does not
// prints the line.
type ChildActivity struct {
	// Kind is one of the Activity constants.
	Kind string `json:"kind"`
	// Role and Mode name the run, on the head line only. The rest of the brief
	// rides the head too: the task the parent asked for, the scope and the
	// report form it was given, the bounds the run works under and the
	// wall-clock limit it answers to.
	Role string `json:"role,omitempty"`
	Mode string `json:"mode,omitempty"`
	Goal string `json:"goal,omitempty"`
	// Scope names the files and boundaries the run stays inside.
	Scope string `json:"scope,omitempty"`
	// ReportForm is the shape the parent asked the result in.
	ReportForm string `json:"report_form,omitempty"`
	// Bounds is the human line about what the run may do.
	Bounds string `json:"bounds,omitempty"`
	// TimeoutMs is the wall-clock limit of the run; 0 is no limit.
	TimeoutMs int `json:"timeout_ms,omitempty"`
	// CallID names the call a line is about: it pairs the answer of a tool with
	// the call that asked for it.
	CallID string `json:"call_id,omitempty"`
	// Name is the tool of a call or of a result.
	Name string `json:"name,omitempty"`
	// Args is the argument text of a call, clipped to the stream's bound.
	Args string `json:"args,omitempty"`
	// Content is the answer of a result, clipped to the stream's bound.
	Content string `json:"content,omitempty"`
	// Bytes is the true size of a result, so a client states the size of what
	// the clip hid.
	Bytes int `json:"bytes,omitempty"`
	// PromptTokens, ContextWindow and WindowUsed are the request metric of a ctx
	// line: how much of the model window the child's request filled.
	PromptTokens  int     `json:"prompt_tokens,omitempty"`
	ContextWindow int     `json:"context_window,omitempty"`
	WindowUsed    float64 `json:"window_used,omitempty"`
	IsError       bool    `json:"is_error,omitempty"`
	// Text is assistant text of the child, or the words of a note.
	Text string `json:"text,omitempty"`
}

// ParseChildActivity reads one activity line. A line the stream did not write -
// the output of any other tool - is not an activity, and the caller keeps it as
// text.
func ParseChildActivity(line string) (ChildActivity, bool) {
	text := strings.TrimSpace(line)
	if !strings.HasPrefix(text, "{") {
		return ChildActivity{}, false
	}
	var activity ChildActivity
	if err := json.Unmarshal([]byte(text), &activity); err != nil {
		return ChildActivity{}, false
	}
	if activity.Kind == "" {
		return ChildActivity{}, false
	}

	return activity, true
}

// Line is the human shape of one activity line, for a client that prints text:
// progress rows and CI logs.
func (a ChildActivity) Line() string {
	switch a.Kind {
	case ActivityHead:
		return strings.TrimSpace("subagent " + a.Role + " " + a.Mode)
	case ActivityTurn:
		return "turn"
	case ActivityCall:
		name := a.Name
		if name == "" {
			name = "tool"
		}

		return strings.TrimSpace(name + " " + a.Args)
	case ActivityResult:
		status := "ok"
		if a.IsError {
			status = "error"
		}

		return strings.TrimSpace(a.Name + " " + status + " " + strconv.Itoa(a.Bytes) + "b")
	case ActivityCtx:
		if a.ContextWindow <= 0 {
			return strings.TrimSpace("ctx " + strconv.Itoa(a.PromptTokens) + " tokens")
		}

		return strings.TrimSpace("ctx " + strconv.Itoa(a.PromptTokens) + "/" + strconv.Itoa(a.ContextWindow) +
			" (" + strconv.Itoa(int(a.WindowUsed*100+0.5)) + "%)")
	default:
		return a.Text
	}
}
