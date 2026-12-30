package provider

import "fmt"

// For returns the provider implementation for a model. OpenAI-compatible
// endpoints cover DashScope (qwen), llama.cpp server and vLLM.
func For(model Model) (Provider, error) {
	switch model.Provider {
	case "fake":
		return NewFake(TextTurn("", Usage{})), nil
	case "openai-codex":
		return NewCodex(model.Provider), nil
	case "", "openai", "openai-compatible", "openai-responses", "qwen", "deepseek", "zai", "llama.cpp", "vllm", "ollama", "strata", "gufo":
		return NewOpenAI(model.Provider), nil
	default:
		return nil, fmt.Errorf("unknown provider %q for model %q", model.Provider, model.ID)
	}
}
