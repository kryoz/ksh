package transport

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

// TestGetMessagesReturnsPageArtifacts guards the replayable blocks stored beside
// the history: only the artifacts anchored to the messages of the requested
// window reach the client, and other custom entries never leak as artifacts.
func TestGetMessagesReturnsPageArtifacts(t *testing.T) {
	t.Parallel()

	sess, err := session.New(filepath.Join(t.TempDir(), "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = sess.Close() }()

	first, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "hello"})
	if err != nil {
		t.Fatalf("AppendMessage() first: %v", err)
	}
	second, err := sess.AppendMessage(provider.Message{Role: provider.RoleAssistant, Content: "answer"})
	if err != nil {
		t.Fatalf("AppendMessage() second: %v", err)
	}
	third, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "again"})
	if err != nil {
		t.Fatalf("AppendMessage() third: %v", err)
	}
	// A todo snapshot is an EntryCustom too, but not an artifact.
	if _, err := sess.Append(session.EntryCustom, json.RawMessage(`{"kind":"todo"}`)); err != nil {
		t.Fatalf("Append() todo: %v", err)
	}
	advisor := json.RawMessage(`{"severity":"nit","note":"check the test","delivered":"tail"}`)
	if _, err := sess.AppendArtifact(protocol.ArtifactAdvisor, first.ID, advisor); err != nil {
		t.Fatalf("AppendArtifact() advisor: %v", err)
	}
	activity := json.RawMessage(`{"call_id":"c1","stream":"{\"kind\":\"head\",\"role\":\"research\"}\n"}`)
	if _, err := sess.AppendArtifact(protocol.ArtifactActivity, second.ID, activity); err != nil {
		t.Fatalf("AppendArtifact() activity: %v", err)
	}

	d := NewDispatcher(Deps{Agent: core.New(core.Config{Session: sess})})
	ask := func(params string) protocol.MessagesPage {
		t.Helper()
		data, code, msg := d.Dispatch(context.Background(), protocol.Command{
			Type:   protocol.CmdGetMessages,
			Params: json.RawMessage(params),
		}, nil)
		if code != "" {
			t.Fatalf("Dispatch() = %s: %s", code, msg)
		}
		page, ok := data.(protocol.MessagesPage)
		if !ok {
			t.Fatalf("data type = %T, want MessagesPage", data)
		}
		return page
	}

	whole := ask(`{}`)
	if len(whole.Messages) != 3 || whole.Total != 3 {
		t.Fatalf("whole page = %d messages of %d, want 3 of 3", len(whole.Messages), whole.Total)
	}
	if len(whole.Artifacts) != 2 {
		t.Fatalf("whole page artifacts = %+v, want 2", whole.Artifacts)
	}
	if got := whole.Artifacts[0]; got.Kind != protocol.ArtifactAdvisor || got.After != first.ID || string(got.Data) != string(advisor) || got.TS == nil {
		t.Fatalf("advisor artifact = %+v", got)
	}
	if got := whole.Artifacts[1]; got.Kind != protocol.ArtifactActivity || got.After != second.ID || string(got.Data) != string(activity) || got.TS == nil {
		t.Fatalf("activity artifact = %+v", got)
	}

	// A page that starts at the second message drops the first message's note.
	tail := ask(`{"offset":1,"limit":2}`)
	if len(tail.Messages) != 2 || tail.Messages[0].EntryID != second.ID {
		t.Fatalf("tail messages = %+v, want second and third", tail.Messages)
	}
	if len(tail.Artifacts) != 1 || tail.Artifacts[0].Kind != protocol.ArtifactActivity || tail.Artifacts[0].After != second.ID {
		t.Fatalf("tail artifacts = %+v, want the activity anchored to the second message", tail.Artifacts)
	}

	// The last message alone carries no artifact.
	last := ask(`{"offset":2,"limit":1}`)
	if len(last.Artifacts) != 0 || last.Messages[0].EntryID != third.ID {
		t.Fatalf("last page = %+v, want the third message with no artifacts", last)
	}
}
