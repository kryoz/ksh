package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

func TestOpenAIStream(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		body    string
		want    []provider.Event
		wantErr string
	}{
		{
			name: "text deltas with usage",
			body: sseBody(
				`{"choices":[{"delta":{"content":"He"}}]}`,
				`{"choices":[{"delta":{"content":"llo"}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"stop"}]}`,
				`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5,"prompt_tokens_details":{"cached_tokens":80}}}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Text: "He"},
				{Type: provider.EventDelta, Text: "llo"},
				{Type: provider.EventUsage, Usage: provider.Usage{PromptTokens: 100, CompletionTokens: 5, CacheReadTokens: 80}},
				{Type: provider.EventDone, FinishReason: "stop"},
			},
		},
		{
			name: "reasoning deltas",
			body: sseBody(
				`{"choices":[{"delta":{"reasoning_content":"think"}}]}`,
				`{"choices":[{"delta":{"content":"answer"}}]}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Thinking: "think"},
				{Type: provider.EventDelta, Text: "answer"},
				{Type: provider.EventDone},
			},
		},
		{
			name: "reasoning field of the newer vllm dialect",
			body: sseBody(
				`{"choices":[{"delta":{"reasoning":"think"}}]}`,
				`{"choices":[{"delta":{"content":"answer"}}]}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Thinking: "think"},
				{Type: provider.EventDelta, Text: "answer"},
				{Type: provider.EventDone},
			},
		},
		{
			name: "tool call fragments assemble into one call",
			body: sseBody(
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"pa"}}]}}]}`,
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"th\":\"a.txt\"}"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			),
			want: []provider.Event{
				{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{
					ID:   "call_1",
					Name: "read",
					Args: json.RawMessage(`{"pa`),
				}},
				{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{
					ID:   "call_1",
					Name: "read",
					Args: json.RawMessage(`th":"a.txt"}`),
				}},
				{Type: provider.EventToolCall, ToolCall: provider.ToolCall{
					ID:   "call_1",
					Name: "read",
					Args: json.RawMessage(`{"path":"a.txt"}`),
				}},
				{Type: provider.EventDone, FinishReason: "tool_calls"},
			},
		},
		{
			name: "comment lines and blank lines are ignored",
			body: ": keep-alive\n\n" + sseBody(`{"choices":[{"delta":{"content":"ok"}}]}`) + "\n\n",
			want: []provider.Event{
				{Type: provider.EventDelta, Text: "ok"},
				{Type: provider.EventDone},
			},
		},
		{
			name: "endpoint reports an error inside the stream",
			body: sseBody(
				`{"choices":[{"delta":{"content":"par"}}]}`,
				`{"error":{"message":"model overloaded","type":"server_error"}}`,
			),
			want: []provider.Event{
				{Type: provider.EventDelta, Text: "par"},
				{Type: provider.EventDone},
			},
			wantErr: "model overloaded",
		},
		{
			name:    "plain JSON error body with no SSE framing",
			body:    "{\"error\":{\"message\":\"upstream unavailable\"}}\n",
			want:    []provider.Event{{Type: provider.EventDone}},
			wantErr: "upstream unavailable",
		},
		{
			name: "body closes before the endpoint finishes",
			body: "data: {\"choices\":[{\"delta\":{\"content\":\"par\"}}]}\n\n",
			want: []provider.Event{
				{Type: provider.EventDelta, Text: "par"},
				{Type: provider.EventDone},
			},
			wantErr: "closed the stream",
		},
		{
			name: "half-written call arguments are dropped",
			body: sseBody(
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"read","arguments":"{\"pa"}}]}}]}`,
			),
			want: []provider.Event{
				{Type: provider.EventToolCallDelta, ToolCall: provider.ToolCall{
					ID:   "call_1",
					Name: "read",
					Args: json.RawMessage(`{"pa`),
				}},
				{Type: provider.EventDone},
			},
			wantErr: "tool call arguments",
		},
		{
			name: "a call with no arguments gets an empty object",
			body: sseBody(
				`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","function":{"name":"bash"}}]}}]}`,
				`{"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`,
			),
			want: []provider.Event{
				{Type: provider.EventToolCall, ToolCall: provider.ToolCall{
					ID:   "call_1",
					Name: "bash",
					Args: json.RawMessage(`{}`),
				}},
				{Type: provider.EventDone, FinishReason: "tool_calls"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := sseServer(t, tt.body)
			defer srv.Close()

			events := stream(t, srv.URL)
			if len(events) != len(tt.want) {
				t.Fatalf("events = %+v, want %d events, got %d", events, len(tt.want), len(events))
			}
			for i, want := range tt.want {
				got := events[i]
				if got.Type != want.Type || got.Text != want.Text || got.Thinking != want.Thinking ||
					got.FinishReason != want.FinishReason || got.Usage != want.Usage {
					t.Fatalf("event[%d] = %+v, want %+v", i, got, want)
				}
				if len(want.ToolCall.Args) > 0 && string(got.ToolCall.Args) != string(want.ToolCall.Args) {
					t.Fatalf("event[%d] args = %s, want %s", i, got.ToolCall.Args, want.ToolCall.Args)
				}
				if got.ToolCall.ID != want.ToolCall.ID || got.ToolCall.Name != want.ToolCall.Name {
					t.Fatalf("event[%d] call = %+v, want %+v", i, got.ToolCall, want.ToolCall)
				}
			}
			done := events[len(events)-1]
			if tt.wantErr == "" && done.Error != "" {
				t.Fatalf("done error = %q, want a clean end of stream", done.Error)
			}
			if tt.wantErr != "" && !strings.Contains(done.Error, tt.wantErr) {
				t.Fatalf("done error = %q, want it to mention %q", done.Error, tt.wantErr)
			}
		})
	}
}

func TestOpenAIRequestPayload(t *testing.T) {
	t.Parallel()

	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			t.Fatalf("path = %q, want /chat/completions", r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer secret" {
			t.Fatalf("Authorization = %q", auth)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	p := provider.NewOpenAI("openai")
	req := provider.Request{
		Model: provider.Model{
			ID:            "qwen-flash",
			BaseURL:       srv.URL,
			APIKey:        "secret",
			Temperature:   0.3,
			PromptCacheID: "session-1",
		},
		System:    "head",
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
		MaxTokens: 128,
		Tools: []provider.ToolSpec{{
			Name:        "read",
			Description: "read a file",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		}},
	}
	if _, err := p.Stream(context.Background(), req); err != nil {
		t.Fatalf("Stream() error = %v", err)
	}

	if got["model"] != "qwen-flash" {
		t.Fatalf("model = %v", got["model"])
	}
	if got["max_tokens"] != float64(128) || got["temperature"] != 0.3 {
		t.Fatalf("max_tokens/temperature = %v/%v", got["max_tokens"], got["temperature"])
	}
	if got["prompt_cache_key"] != "session-1" {
		t.Fatalf("prompt_cache_key = %v", got["prompt_cache_key"])
	}
	if got["stream"] != true {
		t.Fatalf("stream = %v", got["stream"])
	}
	if got["parallel_tool_calls"] != true {
		t.Fatalf("parallel_tool_calls = %v, want true", got["parallel_tool_calls"])
	}
	messages, ok := got["messages"].([]any)
	if !ok || len(messages) != 2 {
		t.Fatalf("messages = %v", got["messages"])
	}
	first, _ := messages[0].(map[string]any)
	if first["role"] != "system" || first["content"] != "head" {
		t.Fatalf("first message = %v, want system head", first)
	}
	tools, ok := got["tools"].([]any)
	if !ok || len(tools) != 1 {
		t.Fatalf("tools = %v", got["tools"])
	}
	tool, _ := tools[0].(map[string]any)
	fn, _ := tool["function"].(map[string]any)
	if fn["name"] != "read" {
		t.Fatalf("tool function = %v", fn)
	}
	params, _ := fn["parameters"].(map[string]any)
	if params["type"] != "object" {
		t.Fatalf("parameters = %v", fn["parameters"])
	}
}

func TestOpenAIStreamRetries(t *testing.T) {
	t.Parallel()

	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = fmt.Fprint(w, "boom")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	defer srv.Close()

	events := stream(t, srv.URL)
	if hits.Load() != 2 {
		t.Fatalf("requests = %d, want 2", hits.Load())
	}
	if len(events) == 0 || events[len(events)-1].FinishReason != "stop" {
		t.Fatalf("events = %+v", events)
	}
}

func TestOpenAIStreamError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status int
		body   string
	}{
		{
			name:   "bad request is not retried",
			status: http.StatusBadRequest,
			body:   `{"error":{"message":"bad model"}}`,
		},
		{
			name:   "server error exhausts retries",
			status: http.StatusInternalServerError,
			body:   `upstream exploded`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tt.status)
				_, _ = fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()

			p := provider.NewOpenAI("openai")
			_, err := p.Stream(context.Background(), provider.Request{
				Model: provider.Model{ID: "m", BaseURL: srv.URL},
			})
			if err == nil {
				t.Fatal("Stream() expected error")
			}
			if !strings.Contains(err.Error(), fmt.Sprint(tt.status)) {
				t.Fatalf("error = %v, want it to mention %d", err, tt.status)
			}
		})
	}
}

func TestOpenAIStreamCutMidBodyReportsIt(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"call_1\",\"function\":{\"name\":\"read\",\"arguments\":\"{\\\"pa\"}}]}}]}\n\n")
		w.(http.Flusher).Flush()
		panic(http.ErrAbortHandler)
	}))
	defer srv.Close()

	events := stream(t, srv.URL)
	if len(events) < 2 || events[len(events)-1].Type != provider.EventDone {
		t.Fatalf("events = %+v, want the argument fragment and a done event", events)
	}
	for _, ev := range events {
		if ev.Type == provider.EventToolCall {
			t.Fatalf("events = %+v, want the half-written call dropped", events)
		}
	}
	done := events[len(events)-1]
	if !strings.Contains(done.Error, "the stream broke before the endpoint finished") || done.FinishReason != "" {
		t.Fatalf("done = %+v, want the transport error and no finish reason", done)
	}
}

func TestOpenAIThinkingReplayedOnlyInsideToolLoop(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		message provider.Message
		want    bool
	}{
		{
			name: "assistant with tool calls sends the reasoning back",
			message: provider.Message{Role: provider.RoleAssistant, Thinking: "plan", ToolCalls: []provider.ToolCall{
				{ID: "c1", Name: "read", Args: json.RawMessage(`{}`)},
			}},
			want: true,
		},
		{
			name:    "finished assistant turn leaves it out",
			message: provider.Message{Role: provider.RoleAssistant, Content: "done", Thinking: "plan"},
			want:    false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Errorf("Decode() error = %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()

			p := provider.NewOpenAI("openai")
			ch, err := p.Stream(context.Background(), provider.Request{
				Model:    provider.Model{ID: "m", BaseURL: srv.URL},
				Messages: []provider.Message{tc.message},
			})
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			for range ch {
			}

			messages, _ := got["messages"].([]any)
			if len(messages) != 1 {
				t.Fatalf("messages = %v, want the one sent", got["messages"])
			}
			first, _ := messages[0].(map[string]any)
			if _, has := first["reasoning_content"]; has != tc.want {
				t.Fatalf("reasoning_content present = %v, want %v (message %v)", has, tc.want, first)
			}
		})
	}
}

func stream(t *testing.T, baseURL string) []provider.Event {
	t.Helper()

	p := provider.NewOpenAI("openai")
	ch, err := p.Stream(context.Background(), provider.Request{
		Model: provider.Model{ID: "m", BaseURL: baseURL},
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}
	var events []provider.Event
	for ev := range ch {
		events = append(events, ev)
	}
	return events
}

func sseBody(chunks ...string) string {
	var sb strings.Builder
	for _, chunk := range chunks {
		sb.WriteString("data: ")
		sb.WriteString(chunk)
		sb.WriteString("\n\n")
	}
	sb.WriteString("data: [DONE]\n\n")
	return sb.String()
}

// TestOpenAIReasoningEffort pins the effort on the wire: a model that carries one
// asks the endpoint for it, a model that carries none sends no field at all, so an
// endpoint that has never been asked keeps its own default.
func TestOpenAIReasoningEffort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name   string
		effort string
		want   any
	}{
		{name: "a set effort is sent", effort: "high", want: "high"},
		{name: "no effort sends no field", effort: ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatalf("Decode() error = %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()

			p := provider.NewOpenAI("openai")
			req := provider.Request{
				Model:    provider.Model{ID: "m", BaseURL: srv.URL, ReasoningEffort: tc.effort},
				Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
			}
			if _, err := p.Stream(context.Background(), req); err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			if got["reasoning_effort"] != tc.want {
				t.Fatalf("reasoning_effort = %v, want %v", got["reasoning_effort"], tc.want)
			}
		})
	}
}

// TestOpenAIThinkingFormatDialect pins the Z.AI wire shape: the level rides a
// `thinking` object next to `reasoning_effort`, a request that names no level
// says "off" itself, and the tool arguments stream only when the dialect asks.
func TestOpenAIThinkingFormatDialect(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		format         string
		effort         string
		tools          bool
		wantThinking   string
		wantEffort     any
		wantToolStream any
	}{
		{name: "a set level rides the toggle and the depth",
			format: "zai", effort: "high", wantThinking: "enabled", wantEffort: "high"},
		{name: "no level says off itself",
			format: "zai", wantThinking: "disabled"},
		{name: "the tool arguments stream when the dialect asks",
			format: "zai", tools: true, wantThinking: "disabled", wantToolStream: true},
		{name: "another endpoint gets no dialect field",
			effort: "high", wantEffort: "high"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatalf("Decode() error = %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()

			req := provider.Request{
				Model: provider.Model{
					ID:              "glm-5.4",
					BaseURL:         srv.URL,
					ThinkingFormat:  tc.format,
					ReasoningEffort: tc.effort,
				},
				Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
			}
			if tc.tools {
				req.Tools = []provider.ToolSpec{{
					Name:       "read",
					Parameters: json.RawMessage(`{"type":"object","properties":{}}`),
				}}
			}

			p := provider.NewOpenAI("zai")
			if _, err := p.Stream(context.Background(), req); err != nil {
				t.Fatalf("Stream() error = %v", err)
			}

			kind := ""
			if thinking, ok := got["thinking"].(map[string]any); ok {
				kind, _ = thinking["type"].(string)
			}
			if kind != tc.wantThinking {
				t.Fatalf("thinking.type = %q, want %q", kind, tc.wantThinking)
			}
			if got["reasoning_effort"] != tc.wantEffort {
				t.Fatalf("reasoning_effort = %v, want %v", got["reasoning_effort"], tc.wantEffort)
			}
			if got["tool_stream"] != tc.wantToolStream {
				t.Fatalf("tool_stream = %v, want %v", got["tool_stream"], tc.wantToolStream)
			}
		})
	}
}

// TestOpenAIReasoningSwitch pins the reasoning toggle on chat-completions:
// false suppresses the effort even when configured, true enables the Z.AI
// dialect without an effort, absence keeps the existing wire behavior, and
// a switched-off model never replays the thinking of an earlier one.
func TestOpenAIReasoningSwitch(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		reason     *bool
		effort     string
		format     string
		replay     bool
		want       any
		thinking   any
		wantReplay bool
	}{
		{name: "false suppresses a configured effort", reason: boolPtr(false), effort: "high", want: nil},
		{name: "false disables the zai dialect", reason: boolPtr(false), effort: "high", format: "zai",
			thinking: map[string]any{"type": "disabled"}},
		{name: "false drops the thinking of an earlier model", reason: boolPtr(false), effort: "high", replay: true},
		{name: "true keeps a configured effort", reason: boolPtr(true), effort: "high", want: "high"},
		{name: "true enables the zai dialect without an effort", reason: boolPtr(true), format: "zai",
			thinking: map[string]any{"type": "enabled"}},
		{name: "absence keeps the effort", effort: "medium", want: "medium"},
		{name: "absence replays the thinking with the tool calls", effort: "medium", want: "medium", replay: true, wantReplay: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatalf("Decode() error = %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()

			req := provider.Request{
				Model: provider.Model{
					ID:              "m",
					BaseURL:         srv.URL,
					Reasoning:       tc.reason,
					ReasoningEffort: tc.effort,
					ThinkingFormat:  tc.format,
				},
				Messages: []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
			}
			if tc.replay {
				req.Messages = append(req.Messages, provider.Message{
					Role: provider.RoleAssistant,
					ToolCalls: []provider.ToolCall{{
						ID: "call_1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`),
					}},
					Thinking: "why read the file",
				})
			}
			if _, err := provider.NewOpenAI("openai").Stream(context.Background(), req); err != nil {
				t.Fatalf("Stream() error = %v", err)
			}
			if got["reasoning_effort"] != tc.want {
				t.Fatalf("reasoning_effort = %v, want %v", got["reasoning_effort"], tc.want)
			}
			if tc.format != "" {
				if fmt.Sprint(got["thinking"]) != fmt.Sprint(tc.thinking) {
					t.Fatalf("thinking = %v, want %v", got["thinking"], tc.thinking)
				}
			}
			messages, _ := got["messages"].([]any)
			replayed := false
			for _, m := range messages {
				if m, ok := m.(map[string]any); ok && m["role"] == "assistant" {
					_, replayed = m["reasoning_content"]
				}
			}
			if replayed != tc.wantReplay {
				t.Fatalf("reasoning_content replayed = %v, want %v", replayed, tc.wantReplay)
			}
		})
	}
}

// TestOpenAIMeasuredSpeed pins the rates the stream measures itself: an
// external endpoint reports token counts only, so prefill and decode come
// from the time to the first token and the time the rest of the answer took.
func TestOpenAIMeasuredSpeed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		body           string
		wantCacheRead  int
		wantCacheWrite int
		wantSource     string
		wantDecode     bool
		wantNoPrefill  bool
	}{
		{
			name: "a plain answer measures both rates",
			body: sseBody(
				`{"choices":[{"delta":{"content":"He"}}]}`,
				`{"choices":[{"delta":{"content":"llo"}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":5}}`,
			),
			wantSource: "measured",
			wantDecode: true,
		},
		{
			name: "a prompt served from cache is not prefill time",
			body: sseBody(
				`{"choices":[{"delta":{"content":"ok"}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":100}}}`,
			),
			wantSource:    "measured",
			wantDecode:    true,
			wantNoPrefill: true,
		},
		{
			name: "DeepSeek cache hit fields are read as cache tokens",
			body: sseBody(
				`{"choices":[{"delta":{"content":"ok"}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":50,"completion_tokens":1,"prompt_cache_hit_tokens":40,"prompt_cache_miss_tokens":10}}`,
			),
			wantCacheRead: 40,
			wantSource:    "measured",
			wantDecode:    true,
		},
		{
			name: "vLLM names the cache writes by another key",
			body: sseBody(
				`{"choices":[{"delta":{"content":"ok"}}]}`,
				`{"choices":[],"usage":{"prompt_tokens":100,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":80,"created_cache_tokens":20}}}`,
			),
			wantCacheRead:  80,
			wantCacheWrite: 20,
			wantSource:     "measured",
			wantDecode:     true,
		},
		{
			name:       "a stream with no tokens measures nothing",
			body:       sseBody(`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":0}}`),
			wantSource: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := sseServer(t, tt.body)
			defer srv.Close()

			var usage provider.Event
			for _, ev := range stream(t, srv.URL) {
				if ev.Type == provider.EventUsage {
					usage = ev
				}
			}
			if tt.wantCacheRead != 0 && usage.Usage.CacheReadTokens != tt.wantCacheRead {
				t.Fatalf("cache read = %d, want %d", usage.Usage.CacheReadTokens, tt.wantCacheRead)
			}
			if tt.wantCacheWrite != 0 && usage.Usage.CacheWriteTokens != tt.wantCacheWrite {
				t.Fatalf("cache write = %d, want %d", usage.Usage.CacheWriteTokens, tt.wantCacheWrite)
			}
			if usage.Speed.Source != tt.wantSource {
				t.Fatalf("speed source = %q, want %q", usage.Speed.Source, tt.wantSource)
			}
			if tt.wantDecode && usage.Speed.DecodeTokS <= 0 {
				t.Fatalf("decode = %v, want a positive rate", usage.Speed.DecodeTokS)
			}
			if tt.wantNoPrefill && usage.Speed.PrefillTokS != 0 {
				t.Fatalf("prefill = %v, want none for a fully cached prompt", usage.Speed.PrefillTokS)
			}
		})
	}
}

func sseServer(t *testing.T, body string) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, body)
	}))
}

func boolPtr(v bool) *bool { return &v }
