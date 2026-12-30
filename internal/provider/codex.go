package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Codex speaks the Responses API of the ChatGPT backend: the provider
// "openai-codex", authenticated by a ChatGPT OAuth grant (ksh codex-login)
// or by an OpenAI API key in apiKey. It is the Codex half of the oh-my-pi
// integration; the chat-completions OpenAI provider stays for API keys and
// local servers.
type Codex struct {
	httpClient *http.Client
	id         string
	authPath   string
}

var _ Provider = (*Codex)(nil)

// NewCodex returns a provider with the given identifier.
func NewCodex(id string) *Codex {
	return &Codex{
		id:         id,
		httpClient: &http.Client{Transport: http.DefaultTransport},
		authPath:   defaultCodexAuthPath(),
	}
}

// ID implements Provider.
func (c *Codex) ID() string { return c.id }

// Stream implements Provider over SSE streaming Responses.
func (c *Codex) Stream(ctx context.Context, req Request) (<-chan Event, error) {
	token, accountID, err := resolveCodexToken(ctx, req.Model, c.httpClient, c.authPath)
	if err != nil {
		return nil, err
	}
	endpoint := codexResponsesURL(req.Model.BaseURL)
	resp, err := c.doWithRetry(ctx, endpoint, token, accountID, req, !req.Model.ReasoningDisabled())
	if err != nil {
		return nil, err
	}
	out := make(chan Event, 64)
	go func() {
		defer close(out)
		defer func() { _ = resp.Body.Close() }()
		c.consume(ctx, resp.Body, out)
	}()
	return out, nil
}

// doWithRetry posts one Responses request, retrying retryable statuses and
// retrying once without reasoning items when the backend refuses a replayed
// encrypted reasoning item (the dropEncryptedReasoning fallback of oh-my-pi).
func (c *Codex) doWithRetry(ctx context.Context, endpoint, token, accountID string, req Request, withReasoning bool) (*http.Response, error) {
	payload, err := buildCodexBody(req, withReasoning)
	if err != nil {
		return nil, fmt.Errorf("encoding Responses request: %w", err)
	}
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
			return nil, fmt.Errorf("building Responses request: %w", err)
		}
		httpReq.Header.Set("Content-Type", "application/json")
		httpReq.Header.Set("Accept", "text/event-stream")
		httpReq.Header.Set("Authorization", "Bearer "+token)
		httpReq.Header.Set("originator", codexOriginator)
		httpReq.Header.Set("x-codex-routing-hint", "model="+req.Model.ID)
		if accountID != "" {
			httpReq.Header.Set("chatgpt-account-id", accountID)
		}
		resp, err := c.httpClient.Do(httpReq)
		if err != nil {
			lastErr = fmt.Errorf("calling Responses endpoint: %w", err)
			continue
		}
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			return resp, nil
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 8*1024))
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusBadRequest && withReasoning && hasReasoningItems(req.Messages) && strings.Contains(string(body), "reasoning") {
			// Replayed encrypted reasoning from another model or a retired
			// item: send the turn without it rather than fail the request.
			payload, err = buildCodexBody(req, false)
			if err != nil {
				return nil, fmt.Errorf("encoding Responses request without reasoning: %w", err)
			}
			withReasoning = false
			continue
		}
		lastErr = fmt.Errorf("responses endpoint returned %d: %s", resp.StatusCode, previewBody(body))
		if !retryable(resp.StatusCode) {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

func hasReasoningItems(messages []Message) bool {
	for _, msg := range messages {
		if len(msg.ReasoningItems) > 0 {
			return true
		}
	}
	return false
}

// codexResponsesURL resolves the Responses endpoint: the ChatGPT backend
// serves it under /codex/responses, an API-key base under /responses.
func codexResponsesURL(baseURL string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = codexDefaultBaseURL
	}
	if strings.HasSuffix(base, "/codex/responses") || strings.HasSuffix(base, "/responses") {
		return base
	}
	if strings.HasSuffix(base, "/codex") {
		return base + "/responses"
	}
	if strings.HasSuffix(base, "/v1") {
		return base + "/responses"
	}
	return base + "/codex/responses"
}

// buildCodexBody encodes one Responses request. The Codex backend takes no
// temperature or output cap: both are refused, so neither is sent.
func buildCodexBody(req Request, withReasoning bool) ([]byte, error) {
	// A model with reasoning switched off neither asks for thinking nor replays
	// the encrypted reasoning items of its earlier turns.
	replayReasoning := withReasoning && !req.Model.ReasoningDisabled()
	body := map[string]any{
		"model":  req.Model.ID,
		"stream": true,
		"store":  false,
		"input":  buildCodexInput(req.Messages, replayReasoning, req.Model.Vision, req.Model.ID),
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	effort := req.Model.EffectiveEffort()
	switch {
	case req.Model.ReasoningDisabled():
		body["reasoning"] = map[string]any{"effort": ReasoningEffortNone}
	case effort != "":
		body["reasoning"] = map[string]any{"effort": effort}
	case req.Model.ReasoningEnabled():
		body["reasoning"] = map[string]any{}
	}
	if !req.Model.ReasoningDisabled() {
		// Asking for the encrypted content is what makes the reasoning item
		// replayable on the next turn; without it the item carries only a
		// summary and the tool loop has to go without it.
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if req.Model.PromptCacheID != "" {
		body["prompt_cache_key"] = req.Model.PromptCacheID
	}
	if len(req.Tools) > 0 {
		tools := make([]map[string]any, 0, len(req.Tools))
		for _, spec := range req.Tools {
			params := spec.Parameters
			if len(params) == 0 {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			tools = append(tools, map[string]any{
				"type":        "function",
				"name":        spec.Name,
				"description": spec.Description,
				"parameters":  json.RawMessage(params),
			})
		}
		body["tools"] = tools
	}
	return json.Marshal(body)
}

// buildCodexInput converts conversation messages into Responses input items.
// A tool result is a function_call_output paired by call_id; images on a
// tool result travel in a following user message, the same split as the
// chat-completions wire.
func buildCodexInput(messages []Message, withReasoning bool, vision bool, modelID string) []any {
	input := make([]any, 0, len(messages))
	var deferred []Image
	flushImages := func() {
		if len(deferred) == 0 {
			return
		}
		parts := make([]any, 0, len(deferred))
		for _, image := range deferred {
			parts = append(parts, map[string]any{
				"type":      "input_image",
				"image_url": "data:" + image.MIME + ";base64," + image.DataB64,
			})
		}
		input = append(input, map[string]any{"type": "message", "role": "user", "content": parts})
		deferred = nil
	}
	for _, msg := range messages {
		switch msg.Role {
		case RoleUser:
			flushImages()
			if len(msg.Images) > 0 && vision {
				parts := []any{}
				if msg.Content != "" {
					parts = append(parts, map[string]any{"type": "input_text", "text": msg.Content})
				}
				for _, image := range msg.Images {
					parts = append(parts, map[string]any{
						"type":      "input_image",
						"image_url": "data:" + image.MIME + ";base64," + image.DataB64,
					})
				}
				input = append(input, map[string]any{"type": "message", "role": "user", "content": parts})
			} else {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "user",
					"content": []any{map[string]any{"type": "input_text", "text": joinImagePlaceholder(msg.Content)}},
				})
			}
		case RoleAssistant:
			if withReasoning && msg.ReasoningModel == modelID {
				for _, item := range msg.ReasoningItems {
					input = append(input, json.RawMessage(item))
				}
			}
			if msg.Content != "" {
				input = append(input, map[string]any{
					"type":    "message",
					"role":    "assistant",
					"content": []any{map[string]any{"type": "output_text", "text": msg.Content}},
				})
			}
			for _, call := range msg.ToolCalls {
				input = append(input, map[string]any{
					"type":      "function_call",
					"call_id":   call.ID,
					"name":      call.Name,
					"arguments": string(call.Args),
				})
			}
		case RoleTool:
			input = append(input, map[string]any{
				"type":    "function_call_output",
				"call_id": msg.ToolCallID,
				"output":  msg.Content,
			})
			deferred = append(deferred, msg.Images...)
		case RoleSystem:
			// System rides as instructions, built by the caller.
		}
	}
	flushImages()
	return input
}

// consume parses the Responses SSE stream into provider events. Function
// calls assemble by item_id from output_item.added, which carries the
// name and call_id, and the argument deltas that follow it.
func (c *Codex) consume(ctx context.Context, body io.Reader, out chan<- Event) {
	st := &codexStream{calls: map[string]*codexCallAccum{}, start: time.Now()}
	scanner := newSSEScanner(body)
	send := func(ev Event) bool { return emit(ctx, out, ev) }
	for {
		line, ok := scanner.Next()
		if !ok {
			break
		}
		if st.handle(line, send) == lineDone {
			break
		}
	}
	reason := st.stopReason(scanner.Err(), ctx)
	for _, key := range st.order {
		call := st.calls[key]
		args := json.RawMessage(call.args.String())
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		if !json.Valid(args) {
			if reason == "" {
				reason = "the endpoint stopped writing the tool call arguments before they were complete"
			}
			continue
		}
		if !emit(ctx, out, Event{Type: EventToolCall, ToolCall: ToolCall{ID: call.id, Name: call.name, Args: args}}) {
			return
		}
	}
	if st.usage.PromptTokens > 0 || st.usage.CompletionTokens > 0 {
		emit(ctx, out, Event{Type: EventUsage, Usage: st.usage, Speed: st.speed()})
	}
	done := Event{Type: EventDone, FinishReason: st.finish}
	if reason != "" {
		done.Error = reason
	}
	emit(ctx, out, done)
}

// codexStream accumulates one Responses stream.
type codexStream struct {
	calls   map[string]*codexCallAccum
	order   []string
	usage   Usage
	finish  string
	settled bool
	err     string
	start   time.Time
	first   time.Time
}

type codexCallAccum struct {
	id   string
	name string
	args strings.Builder
}

func (st *codexStream) handle(line string, send func(Event) bool) handleResult {
	data, ok := sseData(line)
	if !ok {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "{") {
			return lineHandled
		}
		data = trimmed
	}
	var ev struct {
		Type     string          `json:"type"`
		Delta    string          `json:"delta"`
		Item     json.RawMessage `json:"item"`
		Error    json.RawMessage `json:"error"`
		Response *struct {
			Status string `json:"status"`
			Usage  *struct {
				InputTokens        int `json:"input_tokens"`
				OutputTokens       int `json:"output_tokens"`
				InputTokensDetails *struct {
					CachedTokens int `json:"cached_tokens"`
				} `json:"input_tokens_details"`
			} `json:"usage"`
		} `json:"response"`
	}
	if err := json.Unmarshal([]byte(data), &ev); err != nil {
		send(Event{Type: EventDelta, Error: fmt.Sprintf("malformed chunk: %v", err)})
		return lineHandled
	}
	switch ev.Type {
	case "response.output_text.delta", "response.refusal.delta":
		if ev.Delta != "" {
			if st.first.IsZero() {
				st.first = time.Now()
			}
			if !send(Event{Type: EventDelta, Text: ev.Delta}) {
				return lineDone
			}
		}
	case "response.reasoning_summary_text.delta", "response.reasoning_text.delta":
		if ev.Delta != "" {
			if st.first.IsZero() {
				st.first = time.Now()
			}
			if !send(Event{Type: EventDelta, Thinking: ev.Delta}) {
				return lineDone
			}
		}
	case "response.output_item.added":
		st.addItem(ev.Item)
	case "response.function_call_arguments.delta":
		var delta struct {
			ItemID string `json:"item_id"`
			Delta  string `json:"delta"`
		}
		if err := json.Unmarshal([]byte(data), &delta); err != nil || delta.ItemID == "" {
			return lineHandled
		}
		if st.first.IsZero() {
			st.first = time.Now()
		}
		call, ok := st.calls[delta.ItemID]
		if !ok {
			call = &codexCallAccum{}
			st.calls[delta.ItemID] = call
			st.order = append(st.order, delta.ItemID)
		}
		call.args.WriteString(delta.Delta)
		return func() handleResult {
			if send(Event{Type: EventToolCallDelta, ToolCall: ToolCall{ID: call.id, Name: call.name, Args: json.RawMessage(delta.Delta)}}) {
				return lineHandled
			}
			return lineDone
		}()
	case "response.output_item.done":
		st.doneItem(ev.Item, send)
	case "response.completed", "response.done":
		st.settled = true
		if ev.Response != nil {
			st.finish = "stop"
			if ev.Response.Usage != nil {
				st.usage.PromptTokens = ev.Response.Usage.InputTokens
				st.usage.CompletionTokens = ev.Response.Usage.OutputTokens
				if ev.Response.Usage.InputTokensDetails != nil {
					st.usage.CacheReadTokens = ev.Response.Usage.InputTokensDetails.CachedTokens
				}
			}
		}
		return lineDone
	case "response.incomplete":
		st.settled = true
		st.finish = "length"
		if ev.Response != nil && ev.Response.Usage != nil {
			st.usage.PromptTokens = ev.Response.Usage.InputTokens
			st.usage.CompletionTokens = ev.Response.Usage.OutputTokens
			if ev.Response.Usage.InputTokensDetails != nil {
				st.usage.CacheReadTokens = ev.Response.Usage.InputTokensDetails.CachedTokens
			}
		}
		return lineDone
	case "response.failed":
		st.settled = true
		if ev.Response != nil && ev.Response.Status != "" {
			st.err = "the Responses endpoint failed: " + ev.Response.Status
		} else {
			st.err = "the Responses endpoint failed"
		}
		return lineDone
	case "error":
		if len(ev.Error) > 0 {
			var e struct {
				Message string `json:"message"`
			}
			if json.Unmarshal(ev.Error, &e) == nil && e.Message != "" {
				st.err = "the endpoint reported an error: " + e.Message
			} else {
				st.err = "the endpoint reported an error"
			}
		} else {
			st.err = "the endpoint reported an error"
		}
		return lineDone
	}
	return lineHandled
}

// addItem records a function_call item's identity by item_id so the
// argument deltas that follow can be attributed to it.
func (st *codexStream) addItem(raw json.RawMessage) {
	var item struct {
		ID     string `json:"id"`
		Type   string `json:"type"`
		CallID string `json:"call_id"`
		Name   string `json:"name"`
	}
	if json.Unmarshal(raw, &item) != nil || item.Type != "function_call" || item.ID == "" {
		return
	}
	call := st.calls[item.ID]
	if call == nil {
		call = &codexCallAccum{}
		st.calls[item.ID] = call
		st.order = append(st.order, item.ID)
	}
	call.id = item.CallID
	call.name = item.Name
}

// doneItem handles a finished output item: a reasoning item is handed to
// the caller for replay, a function_call needs no action here because its
// assembled call is emitted at stream end.
func (st *codexStream) doneItem(raw json.RawMessage, send func(Event) bool) {
	var item struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(raw, &item) != nil || item.Type != "reasoning" {
		return
	}
	// Only items carrying encrypted content replay: a summary-only item is
	// the one the backend rejects on replay without its following item.
	var check struct {
		EncryptedContent string `json:"encrypted_content"`
	}
	if json.Unmarshal(raw, &check) == nil && check.EncryptedContent != "" {
		send(Event{Type: EventDelta, Reasoning: json.RawMessage(raw)})
	}
}

func (st *codexStream) stopReason(readErr error, ctx context.Context) string {
	if st.err != "" {
		return st.err
	}
	if st.settled || st.finish != "" || ctx.Err() != nil {
		return ""
	}
	if readErr != nil {
		return fmt.Sprintf("the stream broke before the endpoint finished: %v", readErr)
	}
	return "the endpoint closed the stream before the answer was complete"
}

func (st *codexStream) speed() Speed {
	if st.first.IsZero() {
		return Speed{}
	}
	speed := Speed{Source: "measured"}
	speed.PrefillTokS = rate(st.usage.PromptTokens-st.usage.CacheReadTokens, ms(st.first.Sub(st.start)))
	speed.DecodeTokS = rate(st.usage.CompletionTokens, ms(time.Since(st.first)))
	return speed
}
