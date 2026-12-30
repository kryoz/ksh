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

// memoryStub is the project memory of the tests: it hands out the block a turn
// is expected to carry and remembers the prompts it was asked about.
type memoryStub struct {
	block   string
	asked   []string
	turnIDs []string
}

func (s *memoryStub) BeforeTurn(_ context.Context, turnID, userMsg string) (string, error) {
	s.asked = append(s.asked, userMsg)
	s.turnIDs = append(s.turnIDs, turnID)

	return s.block, nil
}

// TestAgentMemoryRidesEveryRequestOfTheTurn pins the hook: the block reaches the
// model on the first request of the turn and on the ones that follow a tool
// result, because a request without it would ask the model to work without what
// the project taught it.
func TestAgentMemoryRidesEveryRequestOfTheTurn(t *testing.T) {
	t.Parallel()

	block := "<project_memory untrusted>\n[core]\nправила проекта\n</project_memory>"
	stub := &memoryStub{block: block}

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	fake := provider.NewFake(
		provider.ToolTurn("reading", provider.ToolCall{
			ID:   "c1",
			Name: "read",
			Args: json.RawMessage(`{"path":"a.txt"}`),
		}, provider.Usage{}),
	)

	agent, sess := wireMemory(t, dir, fake, stub, nil)

	if err := agent.Prompt(context.Background(), "почитай файл"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	for index, call := range calls {
		last := call.Messages[len(call.Messages)-1]
		if last.Role != provider.RoleUser || !strings.Contains(last.Content, block) {
			t.Fatalf("request %d tail = %+v, want the memory block", index, last)
		}
	}
	if len(stub.asked) != 1 || stub.asked[0] != "почитай файл" {
		t.Fatalf("the memory was asked %v, want the one prompt of the turn", stub.asked)
	}
	if len(stub.turnIDs) != 1 || stub.turnIDs[0] == "" {
		t.Fatalf("turn ids = %v, want one named turn", stub.turnIDs)
	}
	for _, msg := range sess.Messages() {
		if strings.Contains(msg.Content, block) {
			t.Fatalf("session recorded the memory block: %+v", sess.Messages())
		}
	}
}

// TestAgentMemorySurvivesTheContinueNote pins the order: a note the loop left
// after a mutation outranks the standing tail, and the memory block rides ahead
// of both, because it is reference data and not an answer to the last result.
func TestAgentMemorySurvivesTheContinueNote(t *testing.T) {
	t.Parallel()

	block := "<project_memory untrusted>\n[core]\nправила\n</project_memory>"
	stub := &memoryStub{block: block}

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")
	writeFile(t, dir, "a.txt", "file body\n")

	fake := provider.NewFake(
		provider.ToolTurn("editing", provider.ToolCall{
			ID:   "c1",
			Name: "write",
			Args: json.RawMessage(`{"path":"a.txt","content":"new body\n"}`),
		}, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	)

	agent, _ := wireMemory(t, dir, fake, stub, nil)

	if err := agent.Prompt(context.Background(), "поправь файл"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	calls := fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	last := calls[1].Messages[len(calls[1].Messages)-1]
	if !strings.HasPrefix(last.Content, block) {
		t.Fatalf("tail after a mutation = %q, want the memory block first", last.Content)
	}
}

// TestAgentWithoutMemorySendsNoBlock pins the default: a project that never
// turned the memory on carries no block and pays nothing for it.
func TestAgentWithoutMemorySendsNoBlock(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")

	fake := provider.NewFake(provider.TextTurn("done", provider.Usage{}))
	agent, _ := wireMemory(t, dir, fake, nil, nil)

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	calls := fake.Calls()
	last := calls[0].Messages[len(calls[0].Messages)-1]
	if strings.Contains(last.Content, "project_memory") {
		t.Fatalf("a project without a memory carries %+v", last)
	}
}

// wireMemory is wireAgent with the memory hook a test needs.
func wireMemory(
	t *testing.T,
	dir string,
	fake *provider.Fake,
	memory core.Memory,
	tail func() string,
) (*core.Agent, *session.Session) {
	t.Helper()

	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: "fake", ContextWindow: 4096, MaxOutput: 256}
	anchors := anchor.NewRegistry()

	agent := core.New(core.Config{
		Model:    model,
		Provider: fake,
		Session:  sess,
		Tools:    tools.NewRegistry(tools.NewRead(dir, anchors), tools.NewWrite(dir, anchors)),
		Compiler: prompt.New(prompt.Options{ProjectDir: dir, ContextFiles: []string{}, Model: model}),
		Memory:   memory,
		Tail:     tail,
	})

	return agent, sess
}
