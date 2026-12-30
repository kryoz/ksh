package core_test

import (
	"context"
	"encoding/json"
	"fmt"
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

// reminderStub is the reminder voice of the tests: it hands out the notes a
// scripted run is expected to see and remembers what the loop reported.
type reminderStub struct {
	mid        string
	completion string
	observed   []string
}

func (s *reminderStub) ResetCycle() {}

func (s *reminderStub) Observe(name string, mutated bool, _ string) {
	s.observed = append(s.observed, fmt.Sprintf("%s:%t", name, mutated))
}

func (s *reminderStub) MidRun() string { return s.mid }

// Completion speaks once: a voice that never runs out would keep the loop alive.
func (s *reminderStub) Completion(string) string {
	note := s.completion
	s.completion = ""

	return note
}

// TestAgentTailRidesTheRequest pins the volatile layer: the tail note reaches
// the model as the trailing message and never enters the session file.
func TestAgentTailRidesTheRequest(t *testing.T) {
	t.Parallel()

	note := "3 todo items still open"
	agent, sess, fake := wireReminders(t, []([]provider.Event){
		provider.TextTurn("working", provider.Usage{}),
	}, nil, func() string { return note })

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(calls))
	}
	last := calls[0].Messages[len(calls[0].Messages)-1]
	if last.Role != provider.RoleUser || last.Content != note {
		t.Fatalf("last provider message = %+v, want the tail note", last)
	}
	for _, msg := range sess.Messages() {
		if strings.Contains(msg.Content, note) {
			t.Fatalf("session recorded the tail note: %+v", sess.Messages())
		}
	}
}

// TestAgentCompletionNoteContinuesTheRun pins the callback: a run that stops
// with open work is asked again, with the note in the tail of the new request.
func TestAgentCompletionNoteContinuesTheRun(t *testing.T) {
	t.Parallel()

	note := "<system-reminder>\nYou stopped with 2 open todo items\n</system-reminder>"
	agent, sess, fake := wireReminders(t, []([]provider.Event){
		provider.TextTurn("all done", provider.Usage{}),
		provider.TextTurn("marked done", provider.Usage{}),
	}, &reminderStub{completion: note}, nil)

	if err := agent.Prompt(context.Background(), "work"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want the run called back once", len(calls))
	}
	last := calls[1].Messages[len(calls[1].Messages)-1]
	if last.Role != provider.RoleUser || last.Content != note {
		t.Fatalf("last provider message = %+v, want the completion note", last)
	}
	for _, msg := range sess.Messages() {
		if strings.Contains(msg.Content, "system-reminder") {
			t.Fatalf("session recorded the reminder: %+v", sess.Messages())
		}
	}
}

// TestAgentReportsToolResultsToTheReminders pins what the voice is fed: the
// loop reports every finished call, and a call that changed a file is a
// mutation.
func TestAgentReportsToolResultsToTheReminders(t *testing.T) {
	t.Parallel()

	call := provider.ToolCall{ID: "c1", Name: "read", Args: json.RawMessage(`{"path":"a.txt"}`)}
	stub := &reminderStub{}
	agent, _, _ := wireReminders(t, []([]provider.Event){
		provider.ToolTurn("reading", call, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	}, stub, nil)

	if err := agent.Prompt(context.Background(), "read a.txt"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	if len(stub.observed) != 1 || stub.observed[0] != "read:false" {
		t.Fatalf("observed = %v, want the read reported as no mutation", stub.observed)
	}
}

// wireReminders is wireAgent with the reminder wiring a test needs.
func wireReminders(
	t *testing.T,
	turns []([]provider.Event),
	reminders core.Reminders,
	tail func() string,
) (*core.Agent, *session.Session, *provider.Fake) {
	t.Helper()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	fake := provider.NewFake(turns...)
	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	anchors := anchor.NewRegistry()

	agent := core.New(core.Config{
		Model:     model,
		Provider:  fake,
		Session:   sess,
		Tools:     tools.NewRegistry(tools.NewRead(dir, anchors)),
		Compiler:  prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model}),
		Reminders: reminders,
		Tail:      tail,
	})

	return agent, sess, fake
}
