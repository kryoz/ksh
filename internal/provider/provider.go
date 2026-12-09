// Package provider abstracts LLM backends: remote OpenAI-compatible
// endpoints, local llama.cpp/vLLM servers, and scripted fakes for tests.
package provider

import (
	"context"
	"encoding/json"
)

// Message roles.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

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

// Message is one entry of a chat conversation.
type Message struct {
	Role       string     `json:"role"`
	Content    string     `json:"content"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID string     `json:"tool_call_id,omitempty"`
	Name       string     `json:"name,omitempty"`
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
	Provider      string  `json:"provider"`
	BaseURL       string  `json:"base_url"`
	APIKey        string  `json:"-"`
	ContextWindow int     `json:"context_window"`
	MaxOutput     int     `json:"max_output"`
	CacheFormat   string  `json:"cache_format"`
	PromptCacheID string  `json:"prompt_cache_id"`
	Temperature   float64 `json:"temperature"`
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
	Type         string   `json:"type"`
	Text         string   `json:"text,omitempty"`
	Thinking     string   `json:"thinking,omitempty"`
	ToolCall     ToolCall `json:"tool_call,omitempty"`
	FinishReason string   `json:"finish_reason,omitempty"`
	Usage        Usage    `json:"usage,omitempty"`
	Error        string   `json:"error,omitempty"`
}

// Provider streams one completion. The returned channel is closed when the
// call is finished, and Stream returns early on ctx cancellation.
type Provider interface {
	ID() string
	Stream(ctx context.Context, req Request) (<-chan Event, error)
}
