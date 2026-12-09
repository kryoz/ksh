package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// maxSSELineBytes bounds one SSE line so a broken server cannot exhaust memory.
const maxSSELineBytes = 8 << 20

// streamRetries bounds retries on retryable HTTP statuses.
const streamRetries = 2

// OpenAI speaks the OpenAI chat-completions dialect, which is also served by
// DashScope (qwen), llama.cpp server and vLLM.
type OpenAI struct {
	httpClient *http.Client
	id         string
}

// NewOpenAI returns a provider with the given identifier.
func NewOpenAI(id string) *OpenAI {
	return &OpenAI{
		id: id,
		httpClient: &http.Client{
			Transport: http.DefaultTransport,
		},
	}
}

// ID implements Provider.
func (o *OpenAI) ID() string {
	return o.id
}

// Stream implements Provider over SSE streaming chat completions.
func (o *OpenAI) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	payload, err := buildBody(req)
	if err != nil {
		return nil, fmt.Errorf("encoding completion request: %w", err)
	}
	endpoint := strings.TrimRight(req.Model.BaseURL, "/") + "/chat/completions"

	resp, err := o.doWithRetry(ctx, endpoint, req.Model.APIKey, payload)
	if err != nil {
		return nil, err
	}

	out := make(chan Event, 64)
	go func() {
		defer close(out)
		defer func() { _ = resp.Body.Close() }()
		o.consume(ctx, resp.Body, out)
	}()
	return out, nil
}

func (o *OpenAI) doWithRetry(ctx context.Context, endpoint, apiKey string, payload []byte) (*http.Response, error) {
	var lastErr error
	for attempt := 0; attempt <= streamRetries; attempt++ {
		if attempt > 0 {
			delay := time.Duration(attempt*attempt) * 500 * time.Millisecond
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
		}
		httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(payload))
		if err != nil {
			return nil, fmt.Errorf("building completion request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		if apiKey != "" {
			httpReq.Header.Set("Authorization", "Bearer "+apiKey)
		}

		resp, err := o.httpClient.Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("calling completion endpoint: %w", err)
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		_ = resp.Body.Close()
		lastErr = fmt.Errorf("completion endpoint returned %d: %s", resp.StatusCode, previewBody(body))
		if !retryable(resp.StatusCode) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// consume parses the SSE stream and translates chunks into provider events.
func (o *OpenAI) consume(ctx context.Context, body io.Reader, out chan<- Event) {
	calls := map[int]*toolCallAccum{}
	var (
		order   []int
		usage   Usage
		finish  string
		scanner = newSSEScanner(body)
		send    = func(ev Event) bool { return emit(ctx, out, ev) }
	)

	for {
		line, ok := scanner.Next()
		if !ok {
			break
		}
		if o.handleLine(line, calls, &order, &usage, &finish, send) == lineDone {
			break
		}
	}

	for _, idx := range order {
		call := calls[idx]
		if !emit(ctx, out, Event{Type: EventToolCall, ToolCall: ToolCall{
			ID:   call.id,
			Name: call.name,
			Args: json.RawMessage(call.args.String()),
		}}) {
			return
		}
	}
	if usage.PromptTokens > 0 || usage.CompletionTokens > 0 {
		if !emit(ctx, out, Event{Type: EventUsage, Usage: usage}) {
			return
		}
	}
	emit(ctx, out, Event{Type: EventDone, FinishReason: finish})
}

// handleResult tells consume how to treat the line that was parsed.
type handleResult int

const (
	lineHandled handleResult = iota
	lineDone
)

func (o *OpenAI) handleLine(line string, calls map[int]*toolCallAccum, order *[]int, usage *Usage, finish *string, send func(Event) bool) handleResult {
	data, ok := sseData(line)
	if !ok {
		return lineHandled
	}
	if data == "[DONE]" {
		return lineDone
	}
	var chunk sseChunk
	if err := json.Unmarshal([]byte(data), &chunk); err != nil {
		send(Event{Type: EventDelta, Error: fmt.Sprintf("malformed chunk: %v", err)})
		return lineHandled
	}
	if chunk.Usage != nil {
		usage.PromptTokens = chunk.Usage.PromptTokens
		usage.CompletionTokens = chunk.Usage.CompletionTokens
		usage.CacheReadTokens = chunk.Usage.PromptTokensDetails.CachedTokens
		usage.CacheWriteTokens = chunk.Usage.PromptTokensDetails.CacheCreationTokens
	}
	for _, choice := range chunk.Choices {
		if choice.FinishReason != "" {
			*finish = choice.FinishReason
		}
		if choice.Delta.Content != "" {
			if !send(Event{Type: EventDelta, Text: choice.Delta.Content}) {
				return lineDone
			}
		}
		if choice.Delta.ReasoningContent != "" {
			if !send(Event{Type: EventDelta, Thinking: choice.Delta.ReasoningContent}) {
				return lineDone
			}
		}
		for _, tc := range choice.Delta.ToolCalls {
			if !mergeToolCall(calls, order, tc, send) {
				return lineDone
			}
		}
	}
	return lineHandled
}

// mergeToolCall folds one streamed fragment into the call it belongs to. A
// fragment that carries arguments is reported as it lands: a write of a
// thousand lines is a minute of generation, and a client that sees nothing
// during it looks hung.
func mergeToolCall(calls map[int]*toolCallAccum, order *[]int, tc sseToolCall, send func(Event) bool) bool {
	idx := tc.Index
	call, ok := calls[idx]
	if !ok {
		call = &toolCallAccum{}
		calls[idx] = call
		*order = append(*order, idx)
	}
	if tc.ID != "" {
		call.id = tc.ID
	}
	if tc.Function.Name != "" {
		call.name += tc.Function.Name
	}
	if tc.Function.Arguments == "" {
		return true
	}
	call.args.WriteString(tc.Function.Arguments)

	return send(Event{Type: EventToolCallDelta, ToolCall: ToolCall{
		ID:   call.id,
		Name: call.name,
		Args: json.RawMessage(tc.Function.Arguments),
	}})
}

func emit(ctx context.Context, out chan<- Event, ev Event) bool {
	select {
	case <-ctx.Done():
		return false
	case out <- ev:
		return true
	}
}

func buildBody(req Request) ([]byte, error) {
	messages := make([]wireMessage, 0, len(req.Messages)+1)
	if req.System != "" {
		messages = append(messages, wireMessage{Role: RoleSystem, Content: req.System})
	}
	for _, msg := range req.Messages {
		wm := wireMessage{
			Role:       msg.Role,
			Content:    msg.Content,
			ToolCallID: msg.ToolCallID,
			Name:       msg.Name,
		}
		for _, call := range msg.ToolCalls {
			wm.ToolCalls = append(wm.ToolCalls, wireToolCall{
				ID:   call.ID,
				Type: "function",
				Function: wireFunction{
					Name:      call.Name,
					Arguments: string(call.Args),
				},
			})
		}
		messages = append(messages, wm)
	}

	body := map[string]any{
		"model":          req.Model.ID,
		"messages":       messages,
		"stream":         true,
		"stream_options": map[string]any{"include_usage": true},
	}
	if req.MaxTokens > 0 {
		body["max_tokens"] = req.MaxTokens
	}
	if req.Model.Temperature > 0 {
		body["temperature"] = req.Model.Temperature
	}
	if req.Model.PromptCacheID != "" {
		body["prompt_cache_key"] = req.Model.PromptCacheID
	}
	// The shared-prefix boundary is a Strata field: an OpenAI-compatible
	// backend that is not Strata ignores it, so no separate transport is needed.
	if req.PrefixMessages > 0 {
		body["strata_prefix"] = map[string]any{"messages": req.PrefixMessages}
	}
	// Parallel calls are on by default: a model that wants to read several
	// files at once says so in one turn, and the engine runs the batch in order.
	if len(req.Tools) > 0 {
		body["parallel_tool_calls"] = true
		tools := make([]wireTool, 0, len(req.Tools))
		for _, spec := range req.Tools {
			params := spec.Parameters
			if len(params) == 0 {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, wireTool{
				Type: "function",
				Function: wireToolFunction{
					Name:        spec.Name,
					Description: spec.Description,
					Parameters:  params,
				},
			})
		}
		body["tools"] = tools
	}
	return json.Marshal(body)
}

func newSSEScanner(body io.Reader) *sseScanner {
	scanner := bufio.NewScanner(body)
	scanner.Buffer(make([]byte, 0, 16*1024), maxSSELineBytes)
	return &sseScanner{scanner: scanner}
}

// sseScanner yields non-empty SSE lines.
type sseScanner struct {
	scanner *bufio.Scanner
}

// Next returns the next SSE line, or false at end of stream.
func (s *sseScanner) Next() (string, bool) {
	for s.scanner.Scan() {
		line := strings.TrimRight(s.scanner.Text(), "\r")
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		return line, true
	}
	return "", false
}

func sseData(line string) (string, bool) {
	trimmed := strings.TrimSpace(line)
	if !strings.HasPrefix(trimmed, "data:") {
		return "", false
	}
	return strings.TrimSpace(strings.TrimPrefix(trimmed, "data:")), true
}

func retryable(status int) bool {
	return status == http.StatusTooManyRequests ||
		status == http.StatusRequestTimeout ||
		status >= http.StatusInternalServerError
}

func previewBody(body []byte) string {
	const limit = 400
	text := strings.TrimSpace(string(body))
	if len(text) > limit {
		return text[:limit] + "..."
	}
	return text
}

type wireMessage struct {
	Role       string         `json:"role"`
	Content    string         `json:"content"`
	ToolCalls  []wireToolCall `json:"tool_calls,omitempty"`
	ToolCallID string         `json:"tool_call_id,omitempty"`
	Name       string         `json:"name,omitempty"`
}

type wireToolCall struct {
	ID       string       `json:"id"`
	Type     string       `json:"type"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

type wireTool struct {
	Type     string           `json:"type"`
	Function wireToolFunction `json:"function"`
}

type wireToolFunction struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type sseChunk struct {
	Usage *struct {
		PromptTokens        int `json:"prompt_tokens"`
		CompletionTokens    int `json:"completion_tokens"`
		PromptTokensDetails struct {
			CachedTokens        int `json:"cached_tokens"`
			CacheCreationTokens int `json:"cache_creation_input_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
	Choices []struct {
		Delta struct {
			Content          string        `json:"content"`
			ReasoningContent string        `json:"reasoning_content"`
			ToolCalls        []sseToolCall `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
}

// toolCallAccum accumulates streamed tool-call fragments by index.
type toolCallAccum struct {
	id   string
	name string
	args strings.Builder
}

// sseToolCall is one streamed tool-call fragment.
type sseToolCall struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}
