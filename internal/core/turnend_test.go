package core_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

func TestOnTurnEndCalledAfterTurn(t *testing.T) {
	var got []bool
	agent, _, _ := newAgent(t, []([]provider.Event){
		provider.TextTurn("done", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	}, nil)
	agent.SetTurnEndHook(func(willContinue bool) { got = append(got, willContinue) })
	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)
	if len(got) != 1 || got[0] {
		t.Fatalf("OnTurnEnd calls = %v, want [false] for a final answer", got)
	}
}

func TestInjectTailDeliveredOnNextRequest(t *testing.T) {
	agent, _, fake := newAgent(t, []([]provider.Event){
		provider.TextTurn("first", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
		provider.TextTurn("second", provider.Usage{PromptTokens: 10, CompletionTokens: 2}),
	}, nil)
	agent.InjectTail("advisor nit: check the test")
	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)
	calls := fake.Calls()
	if len(calls) != 1 {
		t.Fatalf("provider calls = %d, want 1", len(calls))
	}
	found := false
	for _, msg := range calls[0].Messages {
		if strings.Contains(msg.Content, "advisor nit") {
			found = true
		}
	}
	if !found {
		t.Fatalf("injected tail not in request: %+v", calls[0].Messages)
	}
	// The note is one-shot: the second prompt must not carry it again.
	if err := agent.Prompt(context.Background(), "again"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)
	calls = fake.Calls()
	if len(calls) != 2 {
		t.Fatalf("provider calls = %d, want 2", len(calls))
	}
	for _, msg := range calls[1].Messages {
		if strings.Contains(msg.Content, "advisor nit") {
			t.Fatal("injected tail delivered twice")
		}
	}
}

func TestAbortedFlag(t *testing.T) {
	agent, _, _ := newAgent(t, []([]provider.Event){
		provider.TextTurn("done", provider.Usage{}),
	}, nil)
	if agent.Aborted() {
		t.Fatal("Aborted() before any run")
	}
	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	agent.Abort()
	if !agent.Aborted() {
		t.Fatal("Aborted() after Abort")
	}
	deadline := time.After(2 * time.Second)
	for agent.Running() {
		select {
		case <-agent.Events():
		case <-deadline:
			t.Fatal("run did not settle after Abort")
		}
	}
	_ = json.RawMessage(nil)
	_ = core.Budget{}
}
