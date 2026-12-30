package core_test

import (
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// TestAgentReportsEndpointSpeed pins the reading of one turn: the agent asks the
// endpoint for its rates and carries them in speed_report and in the state.
func TestAgentReportsEndpointSpeed(t *testing.T) {
	t.Parallel()

	var reads atomic.Int32
	agent, _ := newSpeedAgent(t, func(context.Context, provider.Model) (provider.Speed, error) {
		reads.Add(1)
		return provider.Speed{PrefillTokS: 1800, DecodeTokS: 41.5, Source: "live"}, nil
	})

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	if !strings.Contains(eventTypes(events), protocol.EventSpeedReport) {
		t.Fatalf("event types = %s, want a speed report", eventTypes(events))
	}
	if reads.Load() == 0 {
		t.Fatal("the endpoint was never asked for its rates")
	}

	state := agent.State()
	if state.Speed.PrefillTokS != 1800 || state.Speed.DecodeTokS != 41.5 {
		t.Fatalf("state speed = %+v, want the rates the endpoint reported", state.Speed)
	}
}

// TestAgentSpeedReadingWithoutNumbers pins a metrics endpoint that answers with
// no rates: the agent keeps the state clean and says nothing in words, so the
// client shows no numbers instead of a stalled engine.
func TestAgentSpeedReadingWithoutNumbers(t *testing.T) {
	t.Parallel()

	agent, _ := newSpeedAgent(t, func(context.Context, provider.Model) (provider.Speed, error) {
		return provider.Speed{Reason: "the engine has read no tokens yet"}, nil
	})

	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	collect(t, agent, protocol.EventAgentSettled)

	if state := agent.State(); state.Speed.PrefillTokS != 0 || state.Speed.DecodeTokS != 0 {
		t.Fatalf("state speed = %+v, want no rates", state.Speed)
	}
}

// TestAgentSpeedProbeNotWired pins the offline answer: a provider type with no
// speed endpoint is never asked, and no report is emitted.
func TestAgentSpeedProbeNotWired(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")

	agent, _ := newSpeedAgentWithModel(t, dir, "fake", nil)
	if err := agent.Prompt(context.Background(), "hi"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	events := collect(t, agent, protocol.EventAgentSettled)

	if strings.Contains(eventTypes(events), protocol.EventSpeedReport) {
		t.Fatalf("event types = %s, want no speed report for the fake provider", eventTypes(events))
	}
}

// newSpeedAgent wires an agent on a strata model, whose provider type has a
// speed endpoint, over the fake backend that streams the scripted turn.
func newSpeedAgent(t *testing.T, probe core.SpeedProbe) (*core.Agent, *session.Session) {
	t.Helper()

	dir := t.TempDir()
	writeFile(t, dir, "SYSTEM.md", "project system prompt")

	return newSpeedAgentWithModel(t, dir, "strata", probe)
}

// newSpeedAgentWithModel is the wiring of the two speed tests: the model names
// the provider type the probe is asked about, the backend stays the fake.
func newSpeedAgentWithModel(t *testing.T, dir, providerID string, probe core.SpeedProbe) (*core.Agent, *session.Session) {
	t.Helper()

	sess, err := session.New(filepath.Join(dir, "project.db"), session.KindMain)
	if err != nil {
		t.Fatalf("session.Open() error = %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })

	model := provider.Model{ID: "test-model", Provider: providerID, ContextWindow: 4096, MaxOutput: 256}
	compiler := prompt.New(prompt.Options{
		ProjectDir:   dir,
		ContextFiles: []string{},
		Model:        model,
	})
	anchors := anchor.NewRegistry()
	registry := tools.NewRegistry(tools.NewRead(dir, anchors))

	agent := core.New(core.Config{
		Model:    model,
		Provider: provider.NewFake(provider.TextTurn("hello", provider.Usage{PromptTokens: 10, CompletionTokens: 2})),
		Session:  sess,
		Tools:    registry,
		Compiler: compiler,
		Speed:    probe,
	})

	return agent, sess
}
