package acp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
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
// and a fresh session, built the way a `ksh` started there builds them. The
// servers are the MCP servers the client named on the setup call, merged into
// the configuration of the project. It is the app registry, injected so the
// adapter does not import the app. The context bounds the life of the event
// fan-out the project returns.
type Opener interface {
	Open(ctx context.Context, cwd string, servers []MCPServer) (Project, error)
}

// turn is one open session/prompt: what answers it and how the run ended.
// Everything in it is guarded by the server lock.
type turn struct {
	// done carries the stop reason to the goroutine holding the request open.
	done chan turnOutcome
	// finished closes once the turn no longer answers: session/close waits on it.
	finished chan struct{}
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
	return &turn{done: make(chan turnOutcome, 1), finished: make(chan struct{})}
}

// finish wakes a session/close waiting on the turn to settle.
func (t *turn) finish() {
	close(t.finished)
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

// sessionIDForPath returns the opaque id of a session handle or of the legacy
// session file it was migrated from: a hash of the canonical identity, so
// every connection names the same session by the same id and a client can load
// a session it kept from an earlier run.
func sessionIDForPath(path string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(path)))

	return "s-" + hex.EncodeToString(sum[:12])
}

// MCPServer is one stdio server a client asked the project to connect: the
// shape the opener receives, before the app maps it onto its manager.
type MCPServer struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

// mcpSpecs folds the server specs of a setup call onto the servers the opener
// gets. Only the stdio transport is supported: an http or sse entry is
// ignored, because the manager of the project starts commands and nothing
// else.
func mcpSpecs(specs []mcpServerSpec) ([]MCPServer, []string) {
	var servers []MCPServer
	var skipped []string
	for i, spec := range specs {
		if spec.Type != "" && spec.Type != "stdio" {
			skipped = append(skipped, fmt.Sprintf("mcpServers[%d] %q: transport %q is not supported, only stdio is", i, spec.Name, spec.Type))
			continue
		}
		if strings.TrimSpace(spec.Name) == "" {
			skipped = append(skipped, fmt.Sprintf("mcpServers[%d]: name is required", i))
			continue
		}
		if strings.TrimSpace(spec.Command) == "" {
			skipped = append(skipped, fmt.Sprintf("mcpServers[%d] %q: command is required", i, spec.Name))
			continue
		}
		server := MCPServer{Name: spec.Name, Command: spec.Command, Args: spec.Args}
		for _, variable := range spec.Env {
			if strings.TrimSpace(variable.Name) == "" {
				skipped = append(skipped, fmt.Sprintf("mcpServers[%d] %q: an env variable needs a name", i, spec.Name))
				continue
			}
			if server.Env == nil {
				server.Env = map[string]string{}
			}
			server.Env[variable.Name] = variable.Value
		}
		servers = append(servers, server)
	}

	return servers, skipped
}

// replayFor maps one recorded message onto the session updates a session/load
// replays: the words of the user, the thinking and the answer of the agent,
// and the tool calls with their results. Images of the history are skipped:
// a replay carries pixels no endpoint re-reads, and the text is what the
// conversation reads by.
func replayFor(msg provider.Message, root string) []any {
	var updates []any
	switch msg.Role {
	case provider.RoleUser:
		if severity, note, ok := advisor.ParseNote(msg.Content); ok {
			// A delivered advisor note is stored as a user message: replay it
			// without the envelope, named so it does not read as a prompt.
			updates = append(updates, chunkUpdate{SessionUpdate: updateUserMessage, Content: textBlock{Type: blockText, Text: fmt.Sprintf("advisor[%s]: %s", severity, note)}})
			break
		}
		if msg.Content != "" {
			updates = append(updates, chunkUpdate{SessionUpdate: updateUserMessage, Content: textBlock{Type: blockText, Text: msg.Content}})
		}
	case provider.RoleAssistant:
		if msg.Thinking != "" {
			updates = append(updates, chunkUpdate{SessionUpdate: updateAgentThought, Content: textBlock{Type: blockText, Text: msg.Thinking}})
		}
		if msg.Content != "" {
			updates = append(updates, chunkUpdate{SessionUpdate: updateAgentMessage, Content: textBlock{Type: blockText, Text: msg.Content}})
		}
		for _, call := range msg.ToolCalls {
			callUpdate := toolCallUpdate{SessionUpdate: updateToolCall, toolCall: describe(call.Name, json.RawMessage(call.Args), root)}
			callUpdate.ToolCallID = call.ID
			callUpdate.Status = statusInProgress
			updates = append(updates, callUpdate)
		}
	case provider.RoleTool:
		call := toolCall{ToolCallID: msg.ToolCallID, Status: statusCompleted}
		if msg.Content != "" {
			call.Content = []toolContent{{Type: blockContent, Content: textBlock{Type: blockText, Text: msg.Content}}}
		}
		updates = append(updates, toolCallUpdate{SessionUpdate: updateToolCallUpd, toolCall: call})
	}

	return updates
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
