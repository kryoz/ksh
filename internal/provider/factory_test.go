package provider_test

import (
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

// TestForResolvesDeepSeek pins the provider name a catalog entry may declare for
// a DeepSeek endpoint: the factory refuses a name it does not know, and the
// refusal would land at the first request instead of at the config.
func TestForResolvesDeepSeek(t *testing.T) {
	t.Parallel()

	got, err := provider.For(provider.Model{ID: "deepseek-flash", Provider: "deepseek"})
	if err != nil {
		t.Fatalf("For() error = %v", err)
	}
	if _, ok := got.(*provider.OpenAI); !ok {
		t.Fatalf("For() = %T, want the OpenAI transport", got)
	}

	if _, err := provider.For(provider.Model{ID: "m", Provider: "nope"}); err == nil {
		t.Fatal("For() error = nil, want an unknown provider refused")
	}
}
