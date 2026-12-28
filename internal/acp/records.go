// Package acp speaks Agent Client Protocol (ACP) v1 on stdio: an editor such
// as Zed or JetBrains runs `ksh acp`, and the adapter translates the protocol
// onto the dispatcher and the event hub the other transports use. The core, the
// session and the prompt layers stay untouched: the adapter is a translation.
package acp

import (
	"bytes"
	"encoding/json"
	"strconv"

	"github.com/kryoz/ksh/internal/protocol"
)

// JSON-RPC 2.0 error codes the adapter answers with.
const (
	codeParseError     = -32700
	codeInvalidRequest = -32600
	codeMethodNotFound = -32601
	codeInvalidParams  = -32602
	codeInternal       = -32603
	codeUnknownSession = -32002
)

// jsonRPCVersion is the envelope version of every record.
const jsonRPCVersion = "2.0"

// protocolVersion is the ACP version the adapter speaks; v2 is a preview and
// changes the record shapes.
const protocolVersion = 1

// Methods of ACP v1 the adapter handles or emits.
const (
	methodInitialize        = "initialize"
	methodSessionNew        = "session/new"
	methodSessionPrompt     = "session/prompt"
	methodSessionCancel     = "session/cancel"
	methodSessionUpdate     = "session/update"
	methodRequestPermission = "session/request_permission"
	methodSetConfigOption   = "session/set_config_option"
	methodSessionOptions    = "session/options"
	methodSessionList       = "session/list"
	methodSessionLoad       = "session/load"
	methodSessionResume     = "session/resume"
	methodSessionDelete     = "session/delete"
	methodSessionClose      = "session/close"
)

// Stop reasons of a session/prompt answer.
const (
	stopEndTurn   = "end_turn"
	stopMaxTokens = "max_tokens"
	stopRefusal   = "refusal"
	stopCancelled = "cancelled"
)

// Session update kinds of a session/update notification.
const (
	updateAgentMessage = "agent_message_chunk"
	updateAgentThought = "agent_thought_chunk"
	updateUserMessage  = "user_message_chunk"
	updateToolCall     = "tool_call"
	updateToolCallUpd  = "tool_call_update"
)

// Tool call statuses.
const (
	statusPending    = "pending"
	statusInProgress = "in_progress"
	statusCompleted  = "completed"
	statusFailed     = "failed"
)

// Content block types.
const (
	blockText         = "text"
	blockImage        = "image"
	blockContent      = "content"
	blockResourceLink = "resource_link"
)

// Finish reasons an endpoint gives when it stopped the answer itself, as the
// core reports them in turn_end.
const (
	finishLength        = "length"
	finishContentFilter = "content_filter"
)

// Permission option kinds and outcome shapes.
const (
	optionAllowOnce       = protocol.DecisionAllowOnce
	optionRejectOnce      = protocol.DecisionRejectOnce
	optionAllowAlways     = protocol.DecisionAllowAlways
	optionAllowAll        = protocol.DecisionAllowAll
	optionRejectAlways    = protocol.DecisionRejectAlways
	optionAllowDirectory  = protocol.DecisionAllowDirectory
	optionRejectDirectory = protocol.DecisionRejectDirectory
	outcomeSelected       = "selected"
	outcomeCancelled      = "cancelled"
)

// AgentInfo names the agent in the initialize answer.
type AgentInfo struct {
	Name    string `json:"name"`
	Version string `json:"version,omitempty"`
}

// wire is the JSON-RPC 2.0 envelope: a request carries Method and Params, a
// notification the same without ID, a response Result or Error under the ID
// of its request.
type wire struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// rpcError is the error object of a failed JSON-RPC response.
type rpcError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// request is one call from the client: the ID bytes to answer under, the
// method and its params. A notification has an empty id.
type request struct {
	id     json.RawMessage
	method string
	params json.RawMessage
}

// response is the answer to one request.
type response struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// notification is an agent-to-client message nobody answers.
type notification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

type initializeParams struct {
	ProtocolVersion    int             `json:"protocolVersion"`
	ClientCapabilities json.RawMessage `json:"clientCapabilities"`
	ClientInfo         json.RawMessage `json:"clientInfo"`
}

type promptCapabilities struct {
	Image bool `json:"image"`
}

type agentCapabilities struct {
	LoadSession         bool                `json:"loadSession"`
	PromptCapabilities  promptCapabilities  `json:"promptCapabilities"`
	MCPCapabilities     struct{}            `json:"mcpCapabilities"`
	SessionCapabilities sessionCapabilities `json:"sessionCapabilities"`
}

type authMethod struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
}

type initializeResult struct {
	ProtocolVersion   int               `json:"protocolVersion"`
	AgentCapabilities agentCapabilities `json:"agentCapabilities"`
	AgentInfo         AgentInfo         `json:"agentInfo"`
	AuthMethods       []authMethod      `json:"authMethods"`
}

type newSessionParams struct {
	Cwd          string          `json:"cwd"`
	McpServers   []mcpServerSpec `json:"mcpServers"`
	ConfigValues []configValue   `json:"configOptions,omitempty"` // the wire name is fixed by the protocol
}

type newSessionResult struct {
	SessionID     string          `json:"sessionId"`
	ConfigOptions []sessionConfig `json:"configOptions,omitempty"`
}

// Config option ids and shapes of the model selector.
const (
	configIDModel       = "model"
	configCategoryModel = "model"
	configTypeSelect    = "select"
)

// configValue is one initial value of a session/new configOptions entry: the
// option and the value it starts with.
type configValue struct {
	ConfigID string `json:"configId"`
	Value    string `json:"value"`
}

// setConfigOptionParams is the call that changes one option of a session.
type setConfigOptionParams struct {
	SessionID string `json:"sessionId"`
	ConfigID  string `json:"configId"`
	Value     string `json:"value"`
}

// setConfigOptionResult answers with the complete option state, as the
// protocol lays it out.
type setConfigOptionResult struct {
	ConfigOptions []sessionConfig `json:"configOptions"`
}

// sessionOptionsParams asks what a session on cwd would start with, without
// creating one.
type sessionOptionsParams struct {
	Cwd                   string   `json:"cwd"`
	AdditionalDirectories []string `json:"additionalDirectories,omitempty"`
	SessionID             string   `json:"sessionId,omitempty"`
}

// sessionOptionsResult answers with the options a session would start with.
type sessionOptionsResult struct {
	ConfigOptions []sessionConfig `json:"configOptions"`
}

// sessionConfig is one selectable option of a session: the model selector
// the adapter offers.
type sessionConfig struct {
	ID           string               `json:"id"`
	Name         string               `json:"name"`
	Description  string               `json:"description,omitempty"`
	Category     string               `json:"category,omitempty"`
	Type         string               `json:"type"`
	CurrentValue string               `json:"currentValue"`
	Options      []configSelectOption `json:"options,omitempty"`
}

// configSelectOption is one value a select option takes.
type configSelectOption struct {
	Value       string `json:"value"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
}

type promptBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text"`
	Data     string `json:"data"`
	MimeType string `json:"mimeType"`
	URI      string `json:"uri"`
	Name     string `json:"name"`
}

type promptParams struct {
	SessionID string        `json:"sessionId"`
	Prompt    []promptBlock `json:"prompt"`
}

type promptResult struct {
	StopReason string `json:"stopReason"`
}

type sessionIDParams struct {
	SessionID string `json:"sessionId"`
}

type textBlock struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type toolLocation struct {
	Path string `json:"path"`
	Line int    `json:"line,omitempty"`
}

// toolCall is what a client shows of one tool call: the shape of a tool_call
// update and of the toolCall a permission request carries.
type toolCall struct {
	ToolCallID string          `json:"toolCallId"`
	Title      string          `json:"title,omitempty"`
	Kind       string          `json:"kind,omitempty"`
	Status     string          `json:"status,omitempty"`
	Content    []toolContent   `json:"content,omitempty"`
	Locations  []toolLocation  `json:"locations,omitempty"`
	RawInput   json.RawMessage `json:"rawInput,omitempty"`
}

type toolContent struct {
	Type    string    `json:"type"`
	Content textBlock `json:"content"`
}

// chunkUpdate is the update of a stream fragment: answer text or reasoning.
// The content block rides flat beside the kind, as the protocol lays it out.
type chunkUpdate struct {
	SessionUpdate string    `json:"sessionUpdate"`
	Content       textBlock `json:"content"`
}

// toolCallUpdate is the update of one tool call: its announcement or a later
// state of it. The tool call fields ride flat beside the kind.
type toolCallUpdate struct {
	SessionUpdate string `json:"sessionUpdate"`
	toolCall
}

// sessionUpdateParams carries one update to the session it belongs to.
type sessionUpdateParams struct {
	SessionID string `json:"sessionId"`
	Update    any    `json:"update"`
}

type permissionOption struct {
	OptionID string `json:"optionId"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
}

type requestPermissionParams struct {
	SessionID string             `json:"sessionId"`
	ToolCall  toolCall           `json:"toolCall"`
	Options   []permissionOption `json:"options"`
}

type permissionOutcome struct {
	Outcome  string `json:"outcome"`
	OptionID string `json:"optionId,omitempty"`
}

// newError builds the error object of a failed response.
func newError(code int, message string) *rpcError {
	return &rpcError{Code: code, Message: message}
}

// withData attaches a data object to an error.
func (e *rpcError) withData(data any) *rpcError {
	raw, err := json.Marshal(data)
	if err != nil {
		return e
	}
	e.Data = raw

	return e
}

// outgoingRequest is an agent-to-client call the client has to answer, such as
// a permission question.
type outgoingRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params"`
}

// responseKey is the map key of a response ID: a string id without its
// quotes, any other id as its JSON bytes. The agent issues string ids.
func responseKey(id json.RawMessage) string {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		if key, err := strconv.Unquote(string(trimmed)); err == nil {
			return key
		}
	}

	return idKey(id)
}

// decodeWire reads one line into its envelope and reports the protocol error
// of a malformed one. A line that is not JSON is a parse error; one that is
// JSON but not a well-formed envelope is an invalid request.
func decodeWire(line []byte) (wire, *rpcError) {
	var msg wire
	if err := json.Unmarshal(line, &msg); err != nil {
		return wire{}, newError(codeParseError, "the record is not valid JSON: "+err.Error())
	}
	if msg.JSONRPC != jsonRPCVersion {
		return msg, newError(codeInvalidRequest, `jsonrpc must be "2.0"`)
	}
	if !validID(msg.ID) {
		return msg, newError(codeInvalidRequest, "id must be a string or a number")
	}
	if msg.Method != "" {
		if len(msg.Result) > 0 || msg.Error != nil {
			return msg, newError(codeInvalidRequest, "a request carries a method and no result")
		}

		return msg, nil
	}
	if isNullID(msg.ID) {
		return msg, newError(codeInvalidRequest, "a response carries the id of its request")
	}
	switch {
	case len(msg.Result) > 0 && msg.Error != nil:
		return msg, newError(codeInvalidRequest, "a response carries a result or an error, not both")
	case len(msg.Result) == 0 && msg.Error == nil:
		return msg, newError(codeInvalidRequest, "a record carries a method, a result or an error")
	}

	return msg, nil
}

// request splits an envelope into the call the client made. respondable is
// false for a notification, which nobody answers. A response also has an id,
// so callers route on the absent method first.
func (w wire) request() (request, bool) {
	return request{id: w.ID, method: w.Method, params: w.Params}, !isNullID(w.ID)
}

// idKey is the map key of an envelope ID: its JSON bytes, compared verbatim.
func idKey(id json.RawMessage) string {
	return string(bytes.TrimSpace(id))
}

func isNullID(id json.RawMessage) bool {
	return len(bytes.TrimSpace(id)) == 0 || bytes.Equal(bytes.TrimSpace(id), []byte("null"))
}

// validID accepts an absent ID (a notification), a string or a number.
func validID(id json.RawMessage) bool {
	trimmed := bytes.TrimSpace(id)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return true
	}

	switch trimmed[0] {
	case '"', '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		return true
	}

	return false
}

// decodeParams reads the params of a call into dst. Absent params leave dst
// zeroed; a mismatch is an invalid-params error.
func decodeParams(raw json.RawMessage, dst any) *rpcError {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return newError(codeInvalidParams, "params do not match the method: "+err.Error())
	}

	return nil
}

// sessionCapabilities states the session features the adapter supports. The
// options of the model selector, listing, loading, resuming, deleting and
// closing are advertised; set_title and additionalDirectories are not.
type sessionCapabilities struct {
	Options struct{} `json:"options"`
	List    struct{} `json:"list"`
	Resume  struct{} `json:"resume"`
	Close   struct{} `json:"close"`
	Delete  struct{} `json:"delete"`
}

// mcpServerSpec is one server a client sends with session/new, session/load
// or session/resume. Only the stdio transport is supported: the manager of
// the project starts commands, and an http or sse entry is ignored.
type mcpServerSpec struct {
	Type    string        `json:"type,omitempty"`
	Name    string        `json:"name"`
	Command string        `json:"command"`
	Args    []string      `json:"args"`
	Env     []envVariable `json:"env"`
	URL     string        `json:"url,omitempty"`
	Headers []envVariable `json:"headers,omitempty"`
}

// envVariable is one environment variable or header of a server spec.
type envVariable struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// sessionListParams asks for the sessions of a project. The cursor is refused:
// the adapter returns the whole family in one answer and never issues one.
type sessionListParams struct {
	Cwd    string `json:"cwd,omitempty"`
	Cursor string `json:"cursor,omitempty"`
}

// sessionInfo is one session of a list answer: the id a session/load names,
// the title a picker shows and when the conversation was last touched.
type sessionInfo struct {
	SessionID string      `json:"sessionId"`
	Cwd       string      `json:"cwd"`
	Title     string      `json:"title,omitempty"`
	UpdatedAt string      `json:"updatedAt,omitempty"`
	Meta      sessionMeta `json:"_meta,omitempty"`
}

// sessionMeta is the agent-specific part of a SessionInfo.
type sessionMeta struct {
	MessageCount int `json:"messageCount,omitempty"`
}

type sessionListResult struct {
	Sessions []sessionInfo `json:"sessions"`
}

// setupParams is the shared shape of session/load and session/resume: which
// session, on which directory, with which client MCP servers and which initial
// config option values. session/load replays the history, session/resume does
// not.
type setupParams struct {
	SessionID    string          `json:"sessionId"`
	Cwd          string          `json:"cwd"`
	McpServers   []mcpServerSpec `json:"mcpServers"`
	ConfigValues []configValue   `json:"configOptions,omitempty"`
}

// setupResult answers with the option state the session starts from.
type setupResult struct {
	ConfigOptions []sessionConfig `json:"configOptions,omitempty"`
}
