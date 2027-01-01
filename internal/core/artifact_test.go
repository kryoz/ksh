package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/tools"
)

type activityTool struct{}

func (activityTool) Name() string        { return "research" }
func (activityTool) Description() string { return "run a child investigation" }
func (activityTool) Schema() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (activityTool) Execute(_ context.Context, _ json.RawMessage, emit func(chunk string)) (tools.Result, error) {
	lines := []protocol.ChildActivity{
		{Kind: protocol.ActivityHead, Role: "research", Mode: "shared"},
		{Kind: protocol.ActivityText, Text: "the child answered"},
	}
	for _, line := range lines {
		data, err := json.Marshal(line)
		if err != nil {
			return tools.Result{}, err
		}
		emit(string(data) + "\n")
	}
	return tools.Result{Content: "report"}, nil
}

// TestAgentRecordsChildActivity guards the reload path of a child run: the
// activity stream emitted by the tool is stored as an artifact anchored to the
// assistant message that asked for the call, without entering Messages.
func TestAgentRecordsChildActivity(t *testing.T) {
	t.Parallel()

	call := provider.ToolCall{ID: "c1", Name: "research", Args: json.RawMessage(`{"goal":"find it"}`)}
	agent, sess := wireAgent(t, t.TempDir(), provider.NewFake(
		provider.ToolTurn("running", call, provider.Usage{PromptTokens: 20, CompletionTokens: 3}),
		provider.TextTurn("done", provider.Usage{PromptTokens: 30, CompletionTokens: 4}),
	), nil, nil, activityTool{})

	if err := agent.Prompt(context.Background(), "look into it"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	arts := sess.Artifacts()
	if len(arts) != 1 {
		t.Fatalf("Artifacts() = %+v, want one activity artifact", arts)
	}
	msgs := sess.Messages()
	if len(msgs) != 4 {
		t.Fatalf("Messages() = %d, want 4", len(msgs))
	}
	art := arts[0]
	if art.Kind != protocol.ArtifactActivity || art.After != msgs[1].EntryID {
		t.Fatalf("artifact = %+v, want activity anchored to the assistant message %q", art, msgs[1].EntryID)
	}
	var payload protocol.ActivityArtifactData
	if err := json.Unmarshal(art.Data, &payload); err != nil {
		t.Fatalf("decoding artifact data: %v", err)
	}
	if payload.CallID != "c1" || !strings.Contains(payload.Stream, `"kind":"head"`) ||
		!strings.Contains(payload.Stream, "the child answered") {
		t.Fatalf("activity payload = %+v", payload)
	}
}
