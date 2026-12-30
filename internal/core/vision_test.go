package core_test

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// pngBytes is a file whose magic bytes say PNG.
var pngBytes = []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1A, '\n', 'b', 'o', 'd', 'y'}

// TestAgentVisionRun pins the two ends of the vision path: an attached image
// reaches the model on the user message, and an image a tool produced reaches
// it on the tool result, with the client told about the attachment in words.
func TestAgentVisionRun(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "shot.png", string(pngBytes))

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"shot.png"}`)}
	agent, sess, fake := newVisionAgent(t, dir, []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{}),
		provider.TextTurn("a cat", provider.Usage{}),
	})

	err := agent.PromptImages(context.Background(), "what is this",
		[]provider.Image{{MIME: "image/png", DataB64: "aGk=", Filename: "in.png"}})
	if err != nil {
		t.Fatalf("PromptImages() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	var refs string
	for _, ev := range events {
		if ev.Type != protocol.EventToolEnd {
			continue
		}
		var data protocol.ToolEndData
		if json.Unmarshal(ev.Data, &data) != nil {
			t.Fatalf("Unmarshal() tool_end data failed")
		}
		if len(data.Images) != 1 {
			t.Fatalf("tool_end images = %v, want one attachment", data.Images)
		}
		refs = data.Images[0].Filename
	}
	if refs != "shot.png" {
		t.Fatalf("attachment name = %q, want shot.png", refs)
	}

	messages := sess.Messages()
	if len(messages) != 4 {
		t.Fatalf("session messages = %d, want 4: %+v", len(messages), messages)
	}
	if len(messages[0].Images) != 1 || messages[0].Images[0].Filename != "in.png" {
		t.Fatalf("user message = %+v, want the attached image", messages[0])
	}
	if len(messages[2].Images) != 1 || messages[2].Images[0].MIME != "image/png" {
		t.Fatalf("tool message = %+v, want the read attachment", messages[2])
	}

	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	if !calls[1].Model.Vision {
		t.Fatal("second request model = vision off, want it on")
	}
	var attached int
	for _, msg := range calls[1].Messages {
		attached += len(msg.Images)
	}
	if attached != 2 {
		t.Fatalf("images on the second request = %d, want 2", attached)
	}
}

// TestAgentQueuedImagesSurvive pins the queues: a steer and a follow-up that
// carry pixels keep them into the session, where a text-only queue would drop
// them in silence.
func TestAgentQueuedImagesSurvive(t *testing.T) {
	t.Parallel()

	gate := gateTool{entered: make(chan struct{}), release: make(chan struct{})}
	agent, sess, _ := newVisionAgent(t, t.TempDir(), []([]provider.Event){
		provider.ToolTurn("first", provider.ToolCall{ID: "c1", Name: "gate", Args: json.RawMessage(`{}`)}, provider.Usage{}),
		provider.TextTurn("second", provider.Usage{}),
		provider.TextTurn("third", provider.Usage{}),
	}, gate)

	agent.SteerImages("steered", []provider.Image{{MIME: "image/png", DataB64: "aGk=", Filename: "steer.png"}})

	if err := agent.Prompt(context.Background(), "start"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	<-gate.entered
	if !agent.FollowUpImages("followed", []provider.Image{{MIME: "image/png", DataB64: "aGk=", Filename: "follow.png"}}) {
		t.Fatal("FollowUpImages() during a run = refused, want the message queued")
	}
	close(gate.release)
	collect(t, agent, protocol.EventAgentSettled)
	collect(t, agent, protocol.EventAgentSettled)

	attached := map[string]bool{}
	for _, msg := range sess.Messages() {
		if msg.Role != provider.RoleUser {
			continue
		}
		for _, image := range msg.Images {
			attached[image.Filename] = true
		}
	}
	if !attached["steer.png"] || !attached["follow.png"] {
		t.Fatalf("queued attachments = %v, want both images", attached)
	}
}

// TestAgentTextOnlyRunKeepsImagesOutOfTheRequest is the capability half of the
// gate: the same session on a model without vision asks for the same tool call,
// and the tool refuses the image in words, so no pixels enter the request.
func TestAgentTextOnlyRunKeepsImagesOutOfTheRequest(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "shot.png", string(pngBytes))

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"shot.png"}`)}
	agent, sess, fake := newAgentWithFile(t, dir, []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{}),
		provider.TextTurn("cannot see it", provider.Usage{}),
	}, nil)

	if err := agent.Prompt(context.Background(), "what is this"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	toolMsg := sess.Messages()[2]
	if len(toolMsg.Images) != 0 {
		t.Fatalf("tool message images = %v, want none on a text-only model", toolMsg.Images)
	}
	if !strings.Contains(toolMsg.Content, "E_NOT_TEXT") {
		t.Fatalf("tool content = %q, want the refusal the model branches on", toolMsg.Content)
	}

	last := fake.Calls()[1].Messages
	for _, msg := range last {
		if len(msg.Images) != 0 {
			t.Fatalf("message %+v carries images on a text-only model", msg)
		}
	}
}

// newVisionAgent wires an agent whose model declares vision, with a read tool
// that reads the capability from the agent.
func newVisionAgent(t *testing.T, dir string, turns []([]provider.Event), extra ...tools.Tool) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "vision-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256, Vision: true}
	compiler := prompt.New(prompt.Options{
		ProjectDir:   dir,
		ContextFiles: []string{},
		Model:        model,
	})
	anchors := anchor.NewRegistry()
	reader := tools.NewRead(dir, anchors)
	registry := tools.NewRegistry(reader)
	for _, tool := range extra {
		registry.Add(tool)
	}
	fake := provider.NewFake(turns...)

	agent := core.New(core.Config{
		Model:    model,
		Provider: fake,
		Session:  sess,
		Tools:    registry,
		Compiler: compiler,
	})
	reader.WithVision(func() bool { return provider.SupportsVision(agent.Model()) })

	return agent, sess, fake
}
