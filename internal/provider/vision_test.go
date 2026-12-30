package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

func TestVisionWireEncoding(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		vision  bool
		message provider.Message
		// wantParts is the content array the user message must carry, as
		// rendered JSON; an empty string means content stays a plain string.
		wantContent string
		wantExtra   bool
	}{
		{
			name:        "text message keeps the plain string content",
			vision:      true,
			message:     provider.Message{Role: provider.RoleUser, Content: "hi"},
			wantContent: `"hi"`,
		},
		{
			name:   "vision model gets a text part and a data URL",
			vision: true,
			message: provider.Message{
				Role:    provider.RoleUser,
				Content: "look",
				Images:  []provider.Image{{MIME: "image/png", DataB64: "aGk=", Filename: "a.png"}},
			},
			// The decoded body is a map, so marshalling it back sorts the keys.
			wantContent: `[{"text":"look","type":"text"},{"image_url":{"url":"data:image/png;base64,aGk="},"type":"image_url"}]`,
		},
		{
			name: "text-only model gets the placeholder and no bytes",
			message: provider.Message{
				Role:    provider.RoleUser,
				Content: "look",
				Images:  []provider.Image{{MIME: "image/png", DataB64: "aGk="}},
			},
			wantContent: fmt.Sprintf(`"look\n%s"`, provider.NonVisionImagePlaceholder),
		},
		{
			name: "tool result text-only collapses to the placeholder alone",
			message: provider.Message{
				Role:    provider.RoleTool,
				Content: "Attached image a.png",
				Images:  []provider.Image{{MIME: "image/png", DataB64: "aGk="}},
			},
			wantContent: fmt.Sprintf(`"Attached image a.png\n%s"`, provider.NonVisionImagePlaceholder),
		},
		{
			name:   "tool result on a vision model is followed by a user image message",
			vision: true,
			message: provider.Message{
				Role:       provider.RoleTool,
				ToolCallID: "call_1",
				Name:       "read",
				Content:    "Attached image a.png",
				Images:     []provider.Image{{MIME: "image/png", DataB64: "aGk="}},
			},
			wantContent: `"Attached image a.png"`,
			wantExtra:   true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := postMessages(t, tt.vision, tt.message)
			first, ok := got[0].(map[string]any)
			if !ok {
				t.Fatalf("message[0] = %v, want an object", got[0])
			}
			raw, err := json.Marshal(first["content"])
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			if string(raw) != tt.wantContent {
				t.Fatalf("content = %s, want %s", raw, tt.wantContent)
			}

			wantMessages := 1
			if tt.wantExtra {
				wantMessages = 2
			}
			if len(got) != wantMessages {
				t.Fatalf("messages = %d, want %d", len(got), wantMessages)
			}
			if !tt.wantExtra {
				return
			}

			second, _ := got[1].(map[string]any)
			if second["role"] != "user" {
				t.Fatalf("message[1].role = %v, want user", second["role"])
			}
			parts, ok := second["content"].([]any)
			if !ok || len(parts) != 1 {
				t.Fatalf("message[1].content = %v, want one image part", second["content"])
			}
			part, _ := parts[0].(map[string]any)
			if part["type"] != "image_url" {
				t.Fatalf("part = %v, want image_url", part)
			}
		})
	}
}

// TestVisionToolImagesLeaveAfterTheToolBlock pins the wire order a parallel
// tool batch needs: every tool call of the previous turn must be answered by a
// contiguous block of tool messages, so the image of the first result leaves
// after the last tool message, not between them.
func TestVisionToolImagesLeaveAfterTheToolBlock(t *testing.T) {
	t.Parallel()

	messages := postMessageList(t, true, []provider.Message{
		{
			Role:       provider.RoleTool,
			ToolCallID: "c1",
			Name:       "read",
			Content:    "first",
			Images:     []provider.Image{{MIME: "image/png", DataB64: "aGk="}},
		},
		{Role: provider.RoleTool, ToolCallID: "c2", Name: "read", Content: "second"},
		{Role: provider.RoleAssistant, Content: "both read"},
	})

	roles := make([]string, 0, len(messages))
	for _, raw := range messages {
		msg, _ := raw.(map[string]any)
		role, _ := msg["role"].(string)
		roles = append(roles, role)
	}
	want := []string{"tool", "tool", "user", "assistant"}
	if strings.Join(roles, ",") != strings.Join(want, ",") {
		t.Fatalf("roles = %v, want %v", roles, want)
	}

	last, _ := messages[2].(map[string]any)
	parts, ok := last["content"].([]any)
	if !ok || len(parts) != 1 {
		t.Fatalf("image message content = %v, want one image part", last["content"])
	}
}

// postMessageList sends a conversation to a stub endpoint and returns the
// messages array the provider built.
func postMessageList(t *testing.T, vision bool, history []provider.Message) []any {
	t.Helper()

	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Fatalf("Decode() error = %v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(srv.Close)

	p := provider.NewOpenAI("openai")
	_, err := p.Stream(context.Background(), provider.Request{
		Model:    provider.Model{ID: "m", BaseURL: srv.URL, Vision: vision},
		Messages: history,
	})
	if err != nil {
		t.Fatalf("Stream() error = %v", err)
	}

	messages, ok := got["messages"].([]any)
	if !ok {
		t.Fatalf("messages = %v, want an array", got["messages"])
	}

	return messages
}

// postMessages sends one message to a stub endpoint and returns the messages
// array the provider built.
func postMessages(t *testing.T, vision bool, msg provider.Message) []any {
	t.Helper()

	return postMessageList(t, vision, []provider.Message{msg})
}
