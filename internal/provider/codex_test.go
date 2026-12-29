package provider_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

func TestCodexStream(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		want    []provider.Event
		wantErr string
	}{
		{
			name: "text, reasoning and usage",
			body: sseBody(
				`{"type":"response.reasoning_summary_text.delta","delta":"think"}`,
				`{"type":"response.output_text.delta","delta":"He"}`,
				`{"type":"response.output_text.delta","delta":"llo"}`,
				`{"type":"response.completed","response":{"status":"completed","usage":{"input_tokens":100,"output_tokens":5,"input_tokens_details":{"cached_tokens":80}}}}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Thinking: "think"},
				{Type: provider.EventDelta, Text: "He"},
				{Type: provider.EventDelta, Text: "llo"},
				{Type: provider.EventUsage, Usage: provider.Usage{PromptTokens: 100, CompletionTokens: 5, CacheReadTokens: 80}},
				{Type: provider.EventDone, FinishReason: "stop"},
			},
		},
		{
			name: "tool call assembles from item and argument deltas",
			body: sseBody(
				`{"type":"response.output_item.added","item":{"id":"fc_1","type":"function_call","call_id":"call_1","name":"read"}}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"{\"pa"}`,
				`{"type":"response.function_call_arguments.delta","item_id":"fc_1","delta":"th\":\"a.txt\"}"}`,
				`{"type":"response.completed","response":{"status":"completed"}}`,
			),
			want: []provider.Event{
				{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{ID: "call_1", Name: "read", Args: json.RawMessage(`{"pa`)}},
				{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{ID: "call_1", Name: "read", Args: json.RawMessage(`th":"a.txt"}`)}},
				{Type: provider.EventToolCall, ToolCall: provider.ToolCall{ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}},
				{Type: provider.EventDone, FinishReason: "stop"},
			},
		},
		{
			name: "reasoning item with encrypted content is handed back for replay",
			body: sseBody(
				`{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","encrypted_content":"enc"}}`,
				`{"type":"response.completed","response":{"status":"completed"}}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Reasoning: json.RawMessage(`{"id":"rs_1","type":"reasoning","encrypted_content":"enc"}`)},
				{Type: provider.EventDone, FinishReason: "stop"},
			},
		},
		{
			name: "summary-only reasoning item is not replayed",
			body: sseBody(
				`{"type":"response.output_item.done","item":{"id":"rs_1","type":"reasoning","summary":[]}}`,
				`{"type":"response.completed","response":{"status":"completed"}}`,
			),
			want: []provider.Event{{Type: provider.EventDone, FinishReason: "stop"}},
		},
		{
			name: "incomplete response is a length finish",
			body: sseBody(`{"type":"response.incomplete","response":{"status":"incomplete"}}`),
			want: []provider.Event{{Type: provider.EventDone, FinishReason: "length"}},
		},
		{
			name:    "failed response reports an error",
			body:    sseBody(`{"type":"response.failed","response":{"status":"failed"}}`),
			want:    []provider.Event{{Type: provider.EventDone}},
			wantErr: "failed",
		},
		{
			name:    "stream error event reports an error",
			body:    sseBody(`{"type":"error","error":{"message":"overloaded"}}`),
			want:    []provider.Event{{Type: provider.EventDone}},
			wantErr: "overloaded",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var gotAuth string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotAuth = r.Header.Get("Authorization")
				if r.URL.Path != "/codex/responses" {
					t.Errorf("path = %s, want /codex/responses", r.URL.Path)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			p := provider.NewCodex("openai-codex")
			stream, err := p.Stream(context.Background(), provider.Request{
				Model:    provider.Model{ID: "gpt-5.1-codex", Provider: "openai-codex", BaseURL: server.URL, APIKey: "test-key"},
				Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
			})
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			var got []provider.Event
			for ev := range stream {
				got = append(got, ev)
			}
			if gotAuth != "Bearer test-key" {
				t.Errorf("Authorization = %q, want Bearer test-key", gotAuth)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("events = %v, want %v", got, tc.want)
			}
			for i := range tc.want {
				want, have := tc.want[i], got[i]
				if want.Type != have.Type || want.Text != have.Text || want.Thinking != have.Thinking ||
					want.FinishReason != have.FinishReason || want.Usage != have.Usage ||
					string(want.Reasoning) != string(have.Reasoning) ||
					want.ToolCall.ID != have.ToolCall.ID || want.ToolCall.Name != have.ToolCall.Name ||
					string(want.ToolCall.Args) != string(have.ToolCall.Args) {
					t.Errorf("event %d = %+v, want %+v", i, have, want)
				}
			}
			if tc.wantErr != "" {
				done := got[len(got)-1]
				if !strings.Contains(done.Error, tc.wantErr) {
					t.Errorf("done error = %q, want containing %q", done.Error, tc.wantErr)
				}
			}
		})
	}
}

func TestCodexRequestBody(t *testing.T) {
	t.Parallel()

	var captured []byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		captured, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, sseBody(`{"type":"response.completed","response":{"status":"completed"}}`))
	}))
	defer server.Close()

	p := provider.NewCodex("openai-codex")
	stream, err := p.Stream(context.Background(), provider.Request{
		Model: provider.Model{
			ID: "gpt-5.1-codex", Provider: "openai-codex", BaseURL: server.URL, APIKey: "k",
			ReasoningEffort: "high", Vision: true,
		},
		System: "you are helpful",
		Messages: []provider.Message{
			{Role: provider.RoleUser, Content: "read a file"},
			{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}},
				ReasoningItems: []json.RawMessage{json.RawMessage(`{"id":"rs_1","type":"reasoning","encrypted_content":"enc"}`)},
				ReasoningModel: "gpt-5.1-codex"},
			{Role: provider.RoleTool, ToolCallID: "call_1", Content: "file contents"},
		},
		Tools: []provider.ToolSpec{{Name: "read", Description: "read a file", Parameters: json.RawMessage(`{"type":"object"}`)}},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	for range stream {
	}

	var body map[string]any
	if err := json.Unmarshal(captured, &body); err != nil {
		t.Fatalf("decoding captured body: %v", err)
	}
	if body["instructions"] != "you are helpful" {
		t.Errorf("instructions = %v, want system prompt", body["instructions"])
	}
	if _, ok := body["temperature"]; ok {
		t.Error("Codex request must not carry temperature")
	}
	if _, ok := body["max_tokens"]; ok {
		t.Error("Codex request must not carry max_tokens")
	}
	reasoning, _ := body["reasoning"].(map[string]any)
	if reasoning["effort"] != "high" {
		t.Errorf("reasoning.effort = %v, want high", reasoning["effort"])
	}
	include, _ := body["include"].([]any)
	if len(include) != 1 || include[0] != "reasoning.encrypted_content" {
		t.Errorf("include = %v, want reasoning.encrypted_content", include)
	}
	input, _ := body["input"].([]any)
	if len(input) != 4 {
		t.Fatalf("input items = %d, want 4 (user, reasoning, function_call, output)", len(input))
	}
	// Reasoning item replays before the function_call, and the tool result
	// is a function_call_output paired by call_id.
	var types []string
	for _, item := range input {
		if m, ok := item.(map[string]any); ok {
			types = append(types, m["type"].(string))
		}
	}
	want := []string{"message", "reasoning", "function_call", "function_call_output"}
	if strings.Join(types, ",") != strings.Join(want, ",") {
		t.Errorf("input types = %v, want %v", types, want)
	}
}

// TestCodexReasoningSwitch pins the reasoning toggle on the Responses wire:
// false sends effort none, drops encrypted-content replay, and wins over a
// configured effort; true enables reasoning even without an effort level.
func TestCodexReasoningSwitch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		reason      *bool
		effort      string
		wantEffort  any
		wantReason  bool
		wantInclude bool
		wantTypes   string
	}{
		{name: "false turns reasoning off and skips replay", reason: boolPtr(false), effort: "high",
			wantEffort: "none", wantReason: true, wantTypes: "message,function_call,function_call_output"},
		{name: "true sends the configured effort", reason: boolPtr(true), effort: "high",
			wantEffort: "high", wantReason: true, wantInclude: true,
			wantTypes: "message,reasoning,function_call,function_call_output"},
		{name: "true enables without an effort", reason: boolPtr(true),
			wantReason: true, wantInclude: true, wantTypes: "message,reasoning,function_call,function_call_output"},
		{name: "absence keeps the endpoint default", wantInclude: true,
			wantTypes: "message,reasoning,function_call,function_call_output"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var captured []byte
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				captured, _ = io.ReadAll(r.Body)
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, sseBody(`{"type":"response.completed","response":{"status":"completed"}}`))
			}))
			defer server.Close()

			req := provider.Request{
				Model: provider.Model{
					ID: "gpt-5.1-codex", Provider: "openai-codex", BaseURL: server.URL, APIKey: "k",
					Reasoning: tc.reason, ReasoningEffort: tc.effort,
				},
				Messages: []provider.Message{
					{Role: provider.RoleUser, Content: "read a file"},
					{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}},
						ReasoningItems: []json.RawMessage{json.RawMessage(`{"id":"rs_1","type":"reasoning","encrypted_content":"enc"}`)},
						ReasoningModel: "gpt-5.1-codex"},
					{Role: provider.RoleTool, ToolCallID: "call_1", Content: "file contents"},
				},
			}
			stream, err := provider.NewCodex("openai-codex").Stream(context.Background(), req)
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			for range stream {
			}

			var body map[string]any
			if err := json.Unmarshal(captured, &body); err != nil {
				t.Fatalf("decoding captured body: %v", err)
			}
			reasoning, hasReasoning := body["reasoning"].(map[string]any)
			if hasReasoning != tc.wantReason {
				t.Fatalf("reasoning present = %v, want %v", hasReasoning, tc.wantReason)
			}
			if hasReasoning && reasoning["effort"] != tc.wantEffort {
				t.Fatalf("reasoning.effort = %v, want %v", reasoning["effort"], tc.wantEffort)
			}
			include, _ := body["include"].([]any)
			if (len(include) > 0) != tc.wantInclude {
				t.Fatalf("include = %v, want present = %v", include, tc.wantInclude)
			}
			if tc.wantInclude && len(include) > 0 && include[0] != "reasoning.encrypted_content" {
				t.Fatalf("include[0] = %v, want reasoning.encrypted_content", include[0])
			}
			input, _ := body["input"].([]any)
			var types []string
			for _, item := range input {
				if m, ok := item.(map[string]any); ok {
					types = append(types, m["type"].(string))
				}
			}
			if got := strings.Join(types, ","); got != tc.wantTypes {
				t.Fatalf("input types = %q, want %q", got, tc.wantTypes)
			}
		})
	}
}
