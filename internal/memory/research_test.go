package memory

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const researchGoodAnswer = `{"proposals":[{"type":"pointer","key":"cache-layer",` +
	`"title":"Слой кеша","claim":"Кеш хранится в отдельном пакете проекта.",` +
	`"why":"Там задан срок жизни записей.","impact":"Агент ищет настройки срока жизни в этом пакете.",` +
	`"sources":["README.md"]}]}`

const researchTwoAnswers = `{"proposals":[{"type":"pointer","key":"cache-layer",` +
	`"title":"Слой кеша","claim":"Кеш хранится в отдельном пакете проекта.",` +
	`"why":"Там задан срок жизни записей.","impact":"Агент ищет настройки срока жизни в этом пакете.",` +
	`"sources":["README.md"]},{"type":"decision","key":"second",` +
	`"title":"Вторая","claim":"Вторая запись.","why":"Причина.",` +
	`"impact":"Агент читает вторую."}]}`

// TestOnResearchCapturesIntoTheInbox
// the report reaches the small model, the Gate checks the Russian proposal,
// one record lands in the inbox even in direct mode, and a Gate refusal leaves
// the inbox empty.
func TestOnResearchCapturesIntoTheInbox(t *testing.T) {
	tests := []struct {
		name       string
		answer     string
		modelErr   error
		goal       string
		scope      string
		report     string
		noLLM      bool
		directMode bool
		wantCalls  int
		wantIDs    []string
		wantErr    bool
		wantPrompt []string
	}{
		{
			name:       "one accepted proposal waits in the inbox",
			answer:     researchGoodAnswer,
			goal:       "Where does the cache live?",
			scope:      "internal/cache",
			report:     "FINDINGS\n  The cache lives in internal/cache.",
			directMode: true,
			wantCalls:  1,
			wantIDs:    []string{"pointer-cache-layer"},
			wantPrompt: []string{"Where does the cache live?", "internal/cache", "The cache lives in internal/cache."},
		},
		{
			name:      "a gate refusal writes nothing",
			answer:    `{"proposals":[{"type":"decision","key":"english","title":"Cache","claim":"The cache lives in internal/cache.","why":"It is there.","impact":"Agents read it."}]}`,
			goal:      "Where does the cache live?",
			report:    "FINDINGS\n  The cache lives in internal/cache.",
			wantCalls: 1,
		},
		{
			name:      "only one proposal is captured per research run",
			answer:    researchTwoAnswers,
			goal:      "Where does the cache live?",
			report:    "FINDINGS\n  The cache lives in internal/cache.",
			wantCalls: 1,
			wantIDs:   []string{"pointer-cache-layer"},
		},
		{
			name:     "a model failure leaves the inbox empty",
			modelErr: errors.New("модель недоступна"),
			goal:     "Where does the cache live?",
			report:   "FINDINGS\n  The cache lives in internal/cache.",
			wantErr:  true,
		},
		{
			name:   "an empty report spends no model call",
			goal:   "Where does the cache live?",
			report: "   ",
		},
		{
			name:   "no model spends no model call",
			goal:   "Where does the cache live?",
			report: "FINDINGS\n  The cache lives in internal/cache.",
			noLLM:  true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service, _ := reviewService(t)
			if tc.directMode {
				service.cfg.Write.Mode = WriteDirect
			}

			var stub *fakeLLM
			if !tc.noLLM {
				stub = &fakeLLM{answers: []string{tc.answer}, err: tc.modelErr}
			}
			var llm LLM
			if stub != nil {
				llm = stub
			}
			err := service.OnResearch(context.Background(), llm, tc.goal, tc.scope, tc.report)
			if (err != nil) != tc.wantErr {
				t.Fatalf("OnResearch() error = %v, wantErr = %v", err, tc.wantErr)
			}
			calls := 0
			if stub != nil {
				calls = len(stub.prompts)
			}
			if calls != tc.wantCalls {
				t.Fatalf("model calls = %d, want %d", calls, tc.wantCalls)
			}
			if stub != nil && len(tc.wantPrompt) > 0 {
				for _, fragment := range tc.wantPrompt {
					if !strings.Contains(stub.prompts[0], fragment) {
						t.Fatalf("capture prompt = %q, want it to contain %q", stub.prompts[0], fragment)
					}
				}
			}

			inbox, err := service.Inbox(context.Background())
			if err != nil {
				t.Fatalf("Inbox() error = %v", err)
			}
			got := make([]string, 0, len(inbox))
			for _, item := range inbox {
				got = append(got, item.Record.ID)
			}
			if strings.Join(got, ",") != strings.Join(tc.wantIDs, ",") {
				t.Fatalf("Inbox() = %v, want %v", got, tc.wantIDs)
			}
		})
	}
}
