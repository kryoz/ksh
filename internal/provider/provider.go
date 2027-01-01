// Package provider abstracts LLM backends: remote OpenAI-compatible
// endpoints, local llama.cpp/vLLM servers, and scripted fakes for tests.
package provider

import (
	"context"
	"encoding/json"
	"time"
)

// Message roles.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// NonVisionImagePlaceholder stands in for an image the active model cannot see.
// The text is model-facing and stable: the conversation keeps the fact that an
// image was there, and the endpoint never receives bytes it would reject.
const NonVisionImagePlaceholder = "[image omitted: model does not support vision]"

// ImageTokenCost is the token count an image adds to a prompt. What a vision
// endpoint charges for one image is not a function of the text length, so the
// byte-based estimator cannot see it; this is the flat figure the analytics
// price an image with.
const ImageTokenCost = 1000

// Reasoning efforts a model can be asked for. The list is the vocabulary of the
// OpenAI-compatible `reasoning_effort` field; an empty effort sends no field and
// leaves the decision to the endpoint.
const (
	EffortMinimal = "minimal"
	EffortLow     = "low"
	EffortMedium  = "medium"
	EffortHigh    = "high"
)

// ThinkingFormatZai is the wire dialect of the Z.AI/GLM endpoints: the thinking
// level rides a `thinking` object next to `reasoning_effort`, and a request that
// names no level has to say "off" because the endpoint thinks by default.
const ThinkingFormatZai = "zai"

// ReasoningEffortNone is the Responses API value that switches reasoning off.
// It is not in Efforts: /effort never asks for it, the model's reasoning switch does.
const ReasoningEffortNone = "none"

// Stream event types.
const (
	EventDelta    = "delta"
	EventToolCall = "tool_call"
	// EventToolCallDelta carries one argument fragment of a call the model is
	// still writing, so a client can show a long call growing.
	EventToolCallDelta = "tool_call_delta"
	EventUsage         = "usage"
	EventDone          = "done"
)

// ToolCall is a fully assembled call requested by the model.
type ToolCall struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

// Image is one image attachment: a base64 payload with its MIME type, the pair
// every OpenAI-compatible endpoint takes as a data URL.
type Image struct {
	MIME     string `json:"mime"`
	DataB64  string `json:"data_b64"`
	Filename string `json:"filename,omitempty"`
}

// Message is one entry of a chat conversation. Images ride on user and tool
// messages: the two places an image enters a conversation.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	Images     []Image    `json:"images,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
	// Thinking is the reasoning an endpoint streamed before the answer. It
	// is kept so a thinking-mode endpoint gets it back for the tool loop
	// of its own turn, which is where one asks for it.
	Thinking string `json:"thinking,omitempty"`
	// ReasoningItems are the raw reasoning items the Responses API returned
	// for this turn (encrypted content included). Only the Codex provider
	// sets them, and only it replays them: a function_call without its
	// preceding reasoning item is a 400 on the Codex models.
	ReasoningItems []json.RawMessage `json:"reasoning_items,omitempty"`
	// ReasoningModel is the model that produced ReasoningItems. Encrypted
	// reasoning is model-bound: replaying it to another model is a 400, so
	// the Codex provider replays only items from its own model.
	ReasoningModel string `json:"reasoning_model,omitempty"`
	// TS is the time the session recorded the message. It is nil for a message
	// that has no entry of its own, a stand-in result of a run cut short.
	TS *time.Time `json:"ts,omitempty"`
	// EntryID is the id of the session entry the message came from. It is set
	// by Session.Messages for display only and is never stored: a fork names
	// the message to rewind to by it.
	EntryID string `json:"entry_id,omitempty"`
}

// Artifact kinds stored beside a session's messages for replay in a client.
const (
	ArtifactAdvisor  = "advisor"
	ArtifactActivity = "activity"
)

// Artifact is a visual block of a turn that must survive a reload without
// entering the model's context: an advisor reviewer note or the activity stream
// of a child run. After names the entry id of the message it follows, or "" for
// a note that precedes the first message. Data holds the kind's payload, which
// clients decode from the protocol record of the same name.
type Artifact struct {
	Kind  string          `json:"kind"`
	After string          `json:"after,omitempty"`
	TS    *time.Time      `json:"ts,omitempty"`
	Data  json.RawMessage `json:"data"`
}

// ToolSpec describes one callable tool. Parameters holds a canonical JSON
// Schema document: its bytes are part of the cached prompt prefix.
type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// Model is the endpoint and capability description of one LLM.
type Model struct {
	ID            string  `json:"id"`
	Name          string  `json:"name,omitempty"`
	Provider      string  `json:"provider"`
	BaseURL       string  `json:"base_url"`
	APIKey        string  `json:"-"`
	ContextWindow int     `json:"context_window"`
	MaxOutput     int     `json:"max_output"`
	PromptCacheID string  `json:"prompt_cache_id"`
	Temperature   float64 `json:"temperature"`
	// Vision says the model takes image input. It is a declared capability from
	// the catalog, off by default: an endpoint that receives image parts it does
	// not support answers with a 400, so the flag has to be a fact the user
	// states, never a guess.
	Vision bool `json:"vision"`
	// ReasoningEffort is how much thinking the endpoint is asked for: one of
	// the Efforts below, empty means the endpoint decides. It rides the model
	// so a switch to another model returns to that model's own setting.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// Reasoning switches the endpoint's reasoning on or off. Nil leaves the
	// choice to ReasoningEffort and the endpoint; false suppresses reasoning
	// on the wire even when an effort is configured.
	Reasoning *bool `json:"reasoning,omitempty"`
	// ThinkingFormat names the wire dialect the thinking level is sent in: one of
	// the ThinkingFormats below, empty means the endpoint decides and no dialect
	// field is sent.
	ThinkingFormat string `json:"thinking_format,omitempty"`
}

// Request is a single completion call.
type Request struct {
	Model     Model
	System    string
	Messages  []Message
	Tools     []ToolSpec
	MaxTokens int
	// PrefixMessages pins the shared prefix boundary at the provider: the
	// number of leading messages every sibling request shares, 0 means "do not
	// pin". A pinned boundary is not evicted, so a child run that reuses the
	// parent prefix pays one read for it.
	PrefixMessages int
}

// Usage reports token counts of one call. CacheReadTokens are tokens served
// from the provider-side prompt cache, CacheWriteTokens are tokens written.
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CacheReadTokens  int `json:"cache_read_tokens"`
	CacheWriteTokens int `json:"cache_write_tokens"`
}

// Event is one streamed chunk. Text and Thinking carry incremental deltas;
// ToolCall is emitted once per assembled call; Usage and FinishReason arrive
// with the final events.
type Event struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Thinking string `json:"thinking,omitempty"`
	// Reasoning is one completed raw reasoning item of a Responses stream,
	// carried on a delta event so the caller can store it for replay.
	Reasoning    json.RawMessage `json:"reasoning,omitempty"`
	ToolCall     ToolCall        `json:"tool_call,omitempty"`
	FinishReason string          `json:"finish_reason,omitempty"`
	Usage        Usage           `json:"usage,omitempty"`
	// Speed is the throughput measured over this stream, set on the usage
	// event of providers ksh cannot probe for rates.
	Speed Speed  `json:"speed,omitempty"`
	Error string `json:"error,omitempty"`
}

// Provider streams one completion. The returned channel is closed when the
// call is finished, and Stream returns early on ctx cancellation.
type Provider interface {
	ID() string
	Stream(ctx context.Context, req Request) (<-chan Event, error)
}

// Efforts lists the reasoning efforts a client can pick, in the order a picker
// shows them. The empty effort is the "endpoint decides" choice and is not here:
// a client names it by sending nothing.
func Efforts() []string {
	return []string{EffortMinimal, EffortLow, EffortMedium, EffortHigh}
}

// ValidEffort reports whether name is an effort the harness can send. The empty
// name is valid: it is the effort switched off.
func ValidEffort(name string) bool {
	if name == "" {
		return true
	}
	for _, effort := range Efforts() {
		if effort == name {
			return true
		}
	}

	return false
}

// ThinkingFormats lists the wire dialects of the thinking level a model entry
// may declare. The empty format is the "endpoint decides" choice and is not
// here, the same way the empty effort is not.
func ThinkingFormats() []string {
	return []string{ThinkingFormatZai}
}

// ValidThinkingFormat reports whether name is a dialect the harness can send.
// The empty name is valid: it is the dialect switched off.
func ValidThinkingFormat(name string) bool {
	if name == "" {
		return true
	}
	for _, format := range ThinkingFormats() {
		if format == name {
			return true
		}
	}

	return false
}

// SupportsVision reports whether a model sees image input. It is the single
// reader of the capability: every place that ships, gates or reports images
// asks it, so a model entry cannot be half-supported.
func SupportsVision(model Model) bool {
	return model.Vision
}

// Display is the label of a model in lists: the name when the catalog gave
// one, the id otherwise.
func (m Model) Display() string {
	if m.Name != "" {
		return m.Name
	}
	return m.ID
}

// EffectiveEffort is the effort to put on the wire. An explicit reasoning
// switch off suppresses even a configured effort.
func (m Model) EffectiveEffort() string {
	if m.ReasoningDisabled() {
		return ""
	}
	return m.ReasoningEffort
}

// ReasoningDisabled reports whether the model explicitly turns reasoning off.
func (m Model) ReasoningDisabled() bool {
	return m.Reasoning != nil && !*m.Reasoning
}

// ReasoningEnabled reports whether the model explicitly turns reasoning on.
func (m Model) ReasoningEnabled() bool {
	return m.Reasoning != nil && *m.Reasoning
}
