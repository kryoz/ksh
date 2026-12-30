package provider_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

// TestPrefixFieldInBody pins the request body shape: the pin field is there when
// the caller asks for a boundary and absent when it does not.
func TestPrefixFieldInBody(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		prefixMessages int
		want           bool
	}{
		{name: "boundary asked for", prefixMessages: 1, want: true},
		{name: "no boundary", prefixMessages: 0, want: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var got map[string]any
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
					t.Fatalf("Decode() error = %v", err)
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = fmt.Fprint(w, sseBody(`{"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`))
			}))
			defer srv.Close()

			p := provider.NewOpenAI("openai")
			_, err := p.Stream(context.Background(), provider.Request{
				Model:          provider.Model{ID: "m", BaseURL: srv.URL},
				System:         "shared prefix",
				Messages:       []provider.Message{{Role: provider.RoleUser, Content: "hi"}},
				PrefixMessages: tc.prefixMessages,
			})
			if err != nil {
				t.Fatalf("Stream() error = %v", err)
			}

			field, present := got["strata_prefix"]
			if !tc.want {
				if present {
					t.Fatalf("strata_prefix = %v, want the field absent", field)
				}

				return
			}
			pin, ok := field.(map[string]any)
			if !ok {
				t.Fatalf("strata_prefix = %T, want an object", field)
			}
			if pin["messages"] != float64(tc.prefixMessages) {
				t.Fatalf("strata_prefix.messages = %v, want %d", pin["messages"], tc.prefixMessages)
			}
		})
	}
}

// TestProbePrefixSupport pins the capability check: the answer the engine
// advertises, and the words a refusal speaks.
func TestProbePrefixSupport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		status      int
		body        string
		wantSupport bool
		wantChunk   int
		wantReason  string
	}{
		{
			name:        "engine advertises the key as a string",
			body:        `{"engine":{"shared_prefix":"1","chunk":"512"}}`,
			wantSupport: true,
			wantChunk:   512,
		},
		{
			name:        "engine advertises the key as a number",
			body:        `{"engine":{"shared_prefix":1,"chunk":256}}`,
			wantSupport: true,
			wantChunk:   256,
		},
		{
			name:       "engine does not advertise it",
			body:       `{"engine":{"chunk":512}}`,
			wantReason: "shared_prefix",
		},
		{
			name:       "no engine section",
			body:       `{"uptime":3}`,
			wantReason: "shared_prefix",
		},
		{
			name:       "prometheus text body has no engine section",
			body:       "# HELP vllm:prompt_tokens_total Number of prefill tokens processed.\n# TYPE vllm:prompt_tokens_total counter\nvllm:prompt_tokens_total{engine=\"0\",model_name=\"m\"} 100.0\n",
			wantReason: "shared_prefix",
		},
		{
			name:       "endpoint answers with an error",
			status:     http.StatusNotFound,
			body:       `nope`,
			wantReason: "404",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			status := tc.status
			if status == 0 {
				status = http.StatusOK
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/metrics" {
					t.Fatalf("path = %q, want /metrics", r.URL.Path)
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()

			got, err := provider.ProbePrefixSupport(context.Background(), provider.Model{
				ID: "m", Provider: "openai", BaseURL: srv.URL,
			})
			if err != nil {
				t.Fatalf("ProbePrefixSupport() error = %v", err)
			}
			if got.Supported != tc.wantSupport {
				t.Fatalf("Supported = %v, want %v", got.Supported, tc.wantSupport)
			}
			if got.Chunk != tc.wantChunk {
				t.Fatalf("Chunk = %d, want %d", got.Chunk, tc.wantChunk)
			}
			if !tc.wantSupport && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
			if tc.wantSupport && got.Reason != "" {
				t.Fatalf("Reason = %q, want it empty on a confirmed pin", got.Reason)
			}
		})
	}
}

// TestProbePrefixSupportNoEndpoint pins the offline answers: a fake provider and
// a model with no endpoint are answered in words, not with a request.
func TestProbePrefixSupportNoEndpoint(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		model      provider.Model
		wantReason string
	}{
		{name: "fake provider", model: provider.Model{Provider: "fake"}, wantReason: "fake"},
		{name: "no endpoint", model: provider.Model{Provider: "openai"}, wantReason: "endpoint"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := provider.ProbePrefixSupport(context.Background(), tc.model)
			if err != nil {
				t.Fatalf("ProbePrefixSupport() error = %v", err)
			}
			if got.Supported {
				t.Fatal("Supported = true, want no pin without an endpoint")
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestProbePrefixSupportUnreachable pins the network failure: it is an answer,
// not an error, so the request goes through with the reason spelled out.
func TestProbePrefixSupportUnreachable(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close()

	got, err := provider.ProbePrefixSupport(context.Background(), provider.Model{
		ID: "m", Provider: "openai", BaseURL: url,
	})
	if err != nil {
		t.Fatalf("ProbePrefixSupport() error = %v", err)
	}
	if got.Supported || got.Reason == "" {
		t.Fatalf("ProbePrefixSupport() = %+v, want an unsupported answer with a reason", got)
	}
}
