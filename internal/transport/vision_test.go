package transport_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

// pngBase64 is a payload whose magic bytes say PNG, the pair the transport
// validates before a prompt message is accepted.
var pngBase64 = base64.StdEncoding.EncodeToString([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n'})

func TestServePromptWithImages(t *testing.T) {
	t.Parallel()

	clientIn, records, sessions := startServer(t, []([]provider.Event){
		provider.TextTurn("seen", provider.Usage{}),
	})

	params, err := json.Marshal(protocol.PromptParams{
		Message: "what is in the picture",
		Images: []protocol.ImagePayload{{
			MIME:     "image/png",
			DataB64:  pngBase64,
			Filename: "shot.png",
		}},
	})
	if err != nil {
		t.Fatalf("Marshal() error = %v", err)
	}
	send(t, clientIn, `{"id":"1","type":"prompt","params":`+string(params)+`}`)

	settled := false
	for ev := range records {
		if ev.Event != nil && ev.Event.Type == protocol.EventAgentSettled {
			settled = true
			break
		}
	}
	if !settled {
		t.Fatal("no agent_settled event")
	}

	messages := sessions.agent.Messages()
	if len(messages) == 0 {
		t.Fatal("no messages in the session")
	}
	user := messages[0]
	if user.Role != provider.RoleUser || len(user.Images) != 1 {
		t.Fatalf("first message = %+v, want a user message with one image", user)
	}
	if user.Images[0].Filename != "shot.png" || user.Images[0].MIME != "image/png" {
		t.Fatalf("image = %+v, want the attachment the client sent", user.Images[0])
	}
}

func TestServePromptRejectsBadImage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		image protocol.ImagePayload
	}{
		{
			name:  "payload is not base64",
			image: protocol.ImagePayload{MIME: "image/png", DataB64: "not base64!!"},
		},
		{
			name:  "payload is not an image",
			image: protocol.ImagePayload{MIME: "image/png", DataB64: base64.StdEncoding.EncodeToString([]byte("plain text"))},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			clientIn, records, _ := startServer(t, nil)
			params, err := json.Marshal(protocol.PromptParams{
				Message: "hi",
				Images:  []protocol.ImagePayload{tt.image},
			})
			if err != nil {
				t.Fatalf("Marshal() error = %v", err)
			}
			send(t, clientIn, `{"id":"1","type":"prompt","params":`+string(params)+`}`)

			for ev := range records {
				if ev.Response == nil || ev.Response.ID != "1" {
					continue
				}
				if ev.Response.Success || ev.Response.Error == nil || ev.Response.Error.Code != "bad_params" {
					t.Fatalf("response = %+v, want a bad_params failure", ev.Response)
				}
				if !strings.Contains(ev.Response.Error.Message, "image") {
					t.Fatalf("error = %q, want it to name the image", ev.Response.Error.Message)
				}

				return
			}
			t.Fatal("no response for the prompt command")
		})
	}
}
