package acp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
)

// Project is one open project as the adapter drives it: the dispatcher that
// answers its commands and the hub that fans the events of its agent out.
type Project struct {
	Root       string
	Dispatcher *transport.Dispatcher
	Hub        *transport.Hub
}

// Opener opens the project of a directory: its configuration, prompt, tools
// and a fresh session, built the way a `ksh` started there builds them. It is
// the app registry, injected so the adapter does not import the app. The
// context bounds the life of the event fan-out the project returns.
type Opener interface {
	Open(ctx context.Context, cwd string) (Project, error)
}

// turn is one open session/prompt: what answers it and how the run ended.
// Everything in it is guarded by the server lock.
type turn struct {
	// done carries the stop reason to the goroutine holding the request open.
	done chan turnOutcome
	// cancelled is set by session/cancel before the run settles.
	cancelled bool
	// lastStop is the stop reason of the last turn_end of the run.
	lastStop string
	// failed is the first error log of a run that ended without any turn_end:
	// the run died before the model answered, and end_turn would hide it.
	failed string
}

// turnOutcome is what a settled turn answers with: a stop reason, or the error
// a run that died before the model answered left behind.
type turnOutcome struct {
	reason string
	failed string
}

// newTurn returns an open turn.
func newTurn() *turn {
	return &turn{done: make(chan turnOutcome, 1)}
}

// stopReason names why the run ended, in the words of ACP.
func (t *turn) stopReason() string {
	if t.cancelled {
		return stopCancelled
	}
	switch t.lastStop {
	case finishLength:
		return stopMaxTokens
	case finishContentFilter:
		return stopRefusal
	}

	return stopEndTurn
}

// newSessionID returns an opaque session id: a random name that tells nothing
// about the file it maps to.
func newSessionID() (string, error) {
	buf := make([]byte, 8)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}

	return "s-" + hex.EncodeToString(buf), nil
}

// updateFor maps one event of the agent onto the session update it becomes,
// or reports that the event does not reach the wire. root turns the path of a
// call into a location.
func updateFor(event protocol.Event, root string) (any, bool) {
	switch event.Type {
	case protocol.EventTextDelta:
		var data protocol.TextDeltaData
		if json.Unmarshal(event.Data, &data) != nil {
			return nil, false
		}

		return chunkUpdate{SessionUpdate: updateAgentMessage, Content: textBlock{Type: blockText, Text: data.Text}}, true
	case protocol.EventThinkingDelta:
		var data protocol.ThinkingDeltaData
		if json.Unmarshal(event.Data, &data) != nil {
			return nil, false
		}

		return chunkUpdate{SessionUpdate: updateAgentThought, Content: textBlock{Type: blockText, Text: data.Thinking}}, true
	case protocol.EventToolStart:
		var data protocol.ToolStartData
		if json.Unmarshal(event.Data, &data) != nil {
			return nil, false
		}
		call := describe(data.Name, data.Args, root)
		call.ToolCallID, call.Status = data.ID, statusInProgress

		return toolCallUpdate{SessionUpdate: updateToolCall, toolCall: call}, true
	case protocol.EventToolUpdate:
		var data protocol.ToolUpdateData
		if json.Unmarshal(event.Data, &data) != nil || data.Text == "" {
			return nil, false
		}

		return toolCallUpdate{SessionUpdate: updateToolCallUpd, toolCall: toolCall{
			ToolCallID: data.ID,
			Content:    []toolContent{{Type: blockContent, Content: textBlock{Type: blockText, Text: data.Text}}},
		}}, true
	case protocol.EventToolEnd:
		var data protocol.ToolEndData
		if json.Unmarshal(event.Data, &data) != nil {
			return nil, false
		}
		call := toolCall{ToolCallID: data.ID, Status: statusCompleted}
		if data.IsError {
			call.Status = statusFailed
		}
		if data.Content != "" {
			call.Content = []toolContent{{Type: blockContent, Content: textBlock{Type: blockText, Text: data.Content}}}
		}

		return toolCallUpdate{SessionUpdate: updateToolCallUpd, toolCall: call}, true
	}

	return nil, false
}
