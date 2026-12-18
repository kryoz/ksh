package app

import (
	"context"
	"fmt"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/provider"
)

// smallLLM is the memory.LLM over one provider model: the small model the
// consolidator and the compaction capture run on. It is a single completion
// per call, so it reads the stream of one request and not the agent loop.
type smallLLM struct {
	provider provider.Provider
	model    provider.Model
}

// newSmallLLM resolves a model of the catalog into an LLM for the memory. An
// unknown identifier is a configuration error the caller reports once.
func newSmallLLM(catalog *config.Catalog, modelID string) (memory.LLM, error) {
	model, known := catalog.Get(modelID)
	if !known {
		return nil, fmt.Errorf("memory: модель консолидатора %q не найдена в каталоге моделей", modelID)
	}

	return llmForModel(model)
}

// llmForModel is the memory.LLM over one model the session runs on: the capture
// of a compaction speaks with the voice of the conversation, not with the model
// the project names as its small one.
func llmForModel(model provider.Model) (memory.LLM, error) {
	backend, err := provider.For(model)
	if err != nil {
		return nil, fmt.Errorf("memory: модель %q: %w", model.ID, err)
	}

	return smallLLM{provider: backend, model: model}, nil
}

// Complete implements memory.LLM. It sends one request with no tools and
// counts the usage the endpoint reports.
func (l smallLLM) Complete(ctx context.Context, system, user string) (memory.Completion, error) {
	events, err := l.provider.Stream(ctx, provider.Request{
		Model:     l.model,
		System:    system,
		Messages:  []provider.Message{{Role: provider.RoleUser, Content: user}},
		MaxTokens: l.model.MaxOutput,
	})
	if err != nil {
		return memory.Completion{}, fmt.Errorf("memory: small model call: %w", err)
	}

	out := memory.Completion{}
	for event := range events {
		switch event.Type {
		case provider.EventDelta:
			out.Text += event.Text
		case provider.EventUsage:
			out.TokensIn += event.Usage.PromptTokens
			out.TokensOut += event.Usage.CompletionTokens
		case provider.EventDone:
			if event.Error != "" {
				return memory.Completion{}, fmt.Errorf("memory: small model call: %s", event.Error)
			}
		}
	}
	if out.Text == "" {
		return memory.Completion{}, fmt.Errorf("memory: small model call returned no text")
	}

	return out, nil
}
