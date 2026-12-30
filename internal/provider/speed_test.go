package provider_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

// TestProbeSpeedStrata pins the Strata reading: the running request's rates come
// from the live section, and the lifetime totals carry them after the engine
// goes idle.
func TestProbeSpeedStrata(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		wantPrefill float64
		wantDecode  float64
		wantSource  string
		wantReason  string
	}{
		{
			name:        "a reading request",
			body:        `{"live":{"tok_s":41.2,"prefill_tok_s_mean":1800.5},"totals":{"prompt_tokens":10,"output_tokens":1}}`,
			wantPrefill: 1800.5,
			wantDecode:  41.2,
			wantSource:  "live",
		},
		{
			name:        "idle engine answers from the totals",
			body:        `{"live":{"tok_s":null,"prefill_tok_s_mean":null},"totals":{"prompt_tokens":1000,"reused":200,"prompt_ms":400,"output_tokens":100,"decode_ms":5000}}`,
			wantPrefill: 2000,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name:        "a cached prompt leaves no read rate",
			body:        `{"live":{"tok_s":12.5},"totals":{"prompt_tokens":900,"reused":900,"prompt_ms":0,"output_tokens":50,"decode_ms":4000}}`,
			wantPrefill: 0,
			wantDecode:  12.5,
			wantSource:  "live",
		},
		{
			name:       "an engine that has done nothing",
			body:       `{"live":{"tok_s":null},"totals":{"prompt_tokens":0,"reused":0,"prompt_ms":0,"output_tokens":0,"decode_ms":0}}`,
			wantReason: "no tokens",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := metricsServer(t, tc.body)
			got, err := provider.ProbeSpeed(context.Background(), provider.Model{
				ID: "m", Provider: "strata", BaseURL: srv.URL + "/v1",
			})
			if err != nil {
				t.Fatalf("ProbeSpeed() error = %v", err)
			}
			if got.PrefillTokS != tc.wantPrefill {
				t.Fatalf("PrefillTokS = %v, want %v", got.PrefillTokS, tc.wantPrefill)
			}
			if got.DecodeTokS != tc.wantDecode {
				t.Fatalf("DecodeTokS = %v, want %v", got.DecodeTokS, tc.wantDecode)
			}
			if got.Source != tc.wantSource {
				t.Fatalf("Source = %q, want %q", got.Source, tc.wantSource)
			}
			if tc.wantReason != "" && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestProbeSpeedGufo pins the gufo and llama.cpp reading: the llama-server
// gauges carry the last finished request, and the counters answer when no
// request has finished.
func TestProbeSpeedGufo(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		wantPrefill float64
		wantDecode  float64
		wantSource  string
		wantReason  string
	}{
		{
			name: "gauges of the last request",
			body: "# HELP llamacpp:prompt_tokens_seconds Prompt speed\n" +
				"# TYPE llamacpp:prompt_tokens_seconds gauge\n" +
				"llamacpp:prompt_tokens_seconds 1450.5\n" +
				"llamacpp:predicted_tokens_seconds 38.25\n" +
				"llamacpp:prompt_tokens_total 4000\n",
			wantPrefill: 1450.5,
			wantDecode:  38.25,
			wantSource:  "gauges",
		},
		{
			name: "counters answer while the gauges are zero",
			body: "llamacpp:prompt_tokens_seconds 0\n" +
				"llamacpp:predicted_tokens_seconds 0\n" +
				"llamacpp:prompt_tokens_total 900\n" +
				"llamacpp:prompt_seconds_total 0.6\n" +
				"llamacpp:tokens_predicted_total 60\n" +
				"llamacpp:tokens_predicted_seconds_total 3\n",
			wantPrefill: 1500,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name:       "a server that has served nothing",
			body:       "llamacpp:prompt_tokens_total 0\nllamacpp:tokens_predicted_total 0\n",
			wantReason: "no tokens",
		},
		{
			// The speed gauges sit behind a body of histogram buckets that is
			// longer than the prefix probe's cap: a read that stopped early
			// would report no rates at all.
			name: "gauges behind a body of buckets",
			body: strings.Repeat("gufo_inter_token_latency_seconds_bucket{le=\"0.1\"} 3\n", 4000) +
				"llamacpp:prompt_tokens_seconds 700\nllamacpp:predicted_tokens_seconds 25\n",
			wantPrefill: 700,
			wantDecode:  25,
			wantSource:  "gauges",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := metricsServer(t, tc.body)
			got, err := provider.ProbeSpeed(context.Background(), provider.Model{
				ID: "m", Provider: "gufo", BaseURL: srv.URL,
			})
			if err != nil {
				t.Fatalf("ProbeSpeed() error = %v", err)
			}
			if got.PrefillTokS != tc.wantPrefill {
				t.Fatalf("PrefillTokS = %v, want %v", got.PrefillTokS, tc.wantPrefill)
			}
			if got.DecodeTokS != tc.wantDecode {
				t.Fatalf("DecodeTokS = %v, want %v", got.DecodeTokS, tc.wantDecode)
			}
			if got.Source != tc.wantSource {
				t.Fatalf("Source = %q, want %q", got.Source, tc.wantSource)
			}
			if tc.wantReason != "" && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestProbeSpeedEndpointDiscovery pins the base URL shape: the engines serve
// metrics at the server root, so a base URL ending in /v1 is tried at both the
// API root and the server root.
func TestProbeSpeedEndpointDiscovery(t *testing.T) {
	t.Parallel()

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/metrics" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer secret" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = fmt.Fprint(w, `{"live":{"tok_s":30,"prefill_tok_s_mean":900}}`)
	}))
	t.Cleanup(srv.Close)

	got, err := provider.ProbeSpeed(context.Background(), provider.Model{
		ID: "m", Provider: "strata", BaseURL: srv.URL + "/v1", APIKey: "secret",
	})
	if err != nil {
		t.Fatalf("ProbeSpeed() error = %v", err)
	}
	if got.DecodeTokS != 30 {
		t.Fatalf("DecodeTokS = %v, want the rate read from the server root", got.DecodeTokS)
	}
	if strings.Join(paths, ",") != "/v1/metrics,/metrics" {
		t.Fatalf("paths = %q, want the API root tried before the server root", paths)
	}
}

// TestProbeSpeedUnanswered pins the answers a probe speaks in words: a provider
// type with no endpoint, a model with no endpoint, and an endpoint that does
// not answer. None of them is an error.
func TestProbeSpeedUnanswered(t *testing.T) {
	t.Parallel()

	dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	tests := []struct {
		name       string
		model      provider.Model
		wantReason string
	}{
		{name: "fake provider", model: provider.Model{Provider: "fake"}, wantReason: "no speed endpoint"},
		{name: "unlisted provider", model: provider.Model{Provider: "qwen"}, wantReason: "no speed endpoint"},
		{name: "no endpoint", model: provider.Model{Provider: "strata"}, wantReason: "no endpoint"},
		{name: "endpoint is gone", model: provider.Model{Provider: "gufo", BaseURL: deadURL}, wantReason: "did not answer"},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got, err := provider.ProbeSpeed(context.Background(), tc.model)
			if err != nil {
				t.Fatalf("ProbeSpeed() error = %v", err)
			}
			if got.PrefillTokS != 0 || got.DecodeTokS != 0 {
				t.Fatalf("ProbeSpeed() = %+v, want no rates", got)
			}
			if !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestProbeSpeedVLLM pins the vLLM reading: durations are seconds, the
// prefill numerator counts only KV tokens computed (prompt_tokens_total
// includes prefix-cache hits), and _created lines are not mistaken for
// samples of the histogram.
func TestProbeSpeedVLLM(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		body        string
		wantPrefill float64
		wantDecode  float64
		wantSource  string
		wantReason  string
	}{
		{
			name: "histogram sums and counters, cache hits excluded",
			body: "# HELP vllm:request_prefill_time_seconds Histogram of prefill time.\n" +
				"# TYPE vllm:request_prefill_time_seconds histogram\n" +
				"vllm:request_prefill_time_seconds_bucket{engine=\"0\",le=\"0.3\",model_name=\"m\"} 2.0\n" +
				"vllm:request_prefill_time_seconds_count{engine=\"0\",model_name=\"m\"} 2.0\n" +
				"vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"m\"} 4.0\n" +
				"vllm:request_prefill_time_seconds_created{engine=\"0\",model_name=\"m\"} 1.7981039390785158e+09\n" +
				"vllm:request_prefill_kv_computed_tokens_sum{engine=\"0\",model_name=\"m\"} 2000.0\n" +
				"vllm:prompt_tokens_total{engine=\"0\",model_name=\"m\"} 100000.0\n" +
				"vllm:prompt_tokens_by_source_total{engine=\"0\",model_name=\"m\",source=\"local_compute\"} 2000.0\n" +
				"vllm:prompt_tokens_by_source_total{engine=\"0\",model_name=\"m\",source=\"local_cache_hit\"} 98000.0\n" +
				"vllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 100.0\n" +
				"vllm:request_decode_time_seconds_sum{engine=\"0\",model_name=\"m\"} 5.0\n",
			wantPrefill: 500,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name: "kv computed missing falls back to local_compute",
			body: "vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n" +
				"vllm:prompt_tokens_by_source_total{engine=\"0\",model_name=\"m\",source=\"local_compute\"} 1500.0\n" +
				"vllm:prompt_tokens_by_source_total{engine=\"0\",model_name=\"m\",source=\"local_cache_hit\"} 9000.0\n" +
				"vllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 50.0\n" +
				"vllm:request_decode_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.5\n",
			wantPrefill: 750,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name: "decode time missing falls back to inter-token latency",
			body: "vllm:request_prefill_kv_computed_tokens_sum{engine=\"0\",model_name=\"m\"} 1000.0\n" +
				"vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n" +
				"vllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 10.0\n" +
				"vllm:inter_token_latency_seconds_count{engine=\"0\",model_name=\"m\"} 40.0\n" +
				"vllm:inter_token_latency_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n",
			wantPrefill: 500,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name: "series of another model are ignored",
			body: "vllm:request_prefill_kv_computed_tokens_sum{engine=\"0\",model_name=\"m\"} 1000.0\n" +
				"vllm:request_prefill_kv_computed_tokens_sum{engine=\"0\",model_name=\"other\"} 9000.0\n" +
				"vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n" +
				"vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"other\"} 9.0\n" +
				"vllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 40.0\n" +
				"vllm:generation_tokens_total{engine=\"0\",model_name=\"other\"} 900.0\n" +
				"vllm:request_decode_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n" +
				"vllm:request_decode_time_seconds_sum{engine=\"0\",model_name=\"other\"} 9.0\n",
			wantPrefill: 500,
			wantDecode:  20,
			wantSource:  "totals",
		},
		{
			name:       "an engine that has served nothing",
			body:       "vllm:prompt_tokens_total{engine=\"0\",model_name=\"m\"} 0.0\nvllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 0.0\n",
			wantReason: "no tokens",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			srv := metricsServer(t, tc.body)
			got, err := provider.ProbeSpeed(context.Background(), provider.Model{
				ID: "m", Provider: "vllm", BaseURL: srv.URL + "/v1",
			})
			if err != nil {
				t.Fatalf("ProbeSpeed() error = %v", err)
			}
			if got.PrefillTokS != tc.wantPrefill {
				t.Fatalf("PrefillTokS = %v, want %v", got.PrefillTokS, tc.wantPrefill)
			}
			if got.DecodeTokS != tc.wantDecode {
				t.Fatalf("DecodeTokS = %v, want %v", got.DecodeTokS, tc.wantDecode)
			}
			if got.Source != tc.wantSource {
				t.Fatalf("Source = %q, want %q", got.Source, tc.wantSource)
			}
			if tc.wantReason != "" && !strings.Contains(got.Reason, tc.wantReason) {
				t.Fatalf("Reason = %q, want it to mention %q", got.Reason, tc.wantReason)
			}
		})
	}
}

// TestProbeSpeedVLLMMetricsPath pins the vLLM metrics address: the server
// serves them at the root only, and /v1/metrics answers 404, so a probe for
// a base URL ending in /v1 asks the root directly and never the API root.
func TestProbeSpeedVLLMMetricsPath(t *testing.T) {
	t.Parallel()

	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/metrics" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprint(w, "vllm:request_prefill_kv_computed_tokens_sum{engine=\"0\",model_name=\"m\"} 1000.0\n"+
			"vllm:request_prefill_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n"+
			"vllm:generation_tokens_total{engine=\"0\",model_name=\"m\"} 40.0\n"+
			"vllm:request_decode_time_seconds_sum{engine=\"0\",model_name=\"m\"} 2.0\n")
	}))
	t.Cleanup(srv.Close)

	got, err := provider.ProbeSpeed(context.Background(), provider.Model{
		ID: "m", Provider: "vllm", BaseURL: srv.URL + "/v1",
	})
	if err != nil {
		t.Fatalf("ProbeSpeed() error = %v", err)
	}
	if got.PrefillTokS != 500 || got.DecodeTokS != 20 {
		t.Fatalf("ProbeSpeed() = %+v, want 500/20 from the root /metrics", got)
	}
	if strings.Join(paths, ",") != "/metrics" {
		t.Fatalf("paths = %q, want only /metrics", paths)
	}
}

// TestSupportsSpeed pins which provider types have a speed endpoint: the status
// line polls only those.
func TestSupportsSpeed(t *testing.T) {
	t.Parallel()

	tests := []struct {
		provider string
		want     bool
	}{
		{provider: "strata", want: true},
		{provider: "gufo", want: true},
		{provider: "llama.cpp", want: true},
		{provider: "qwen", want: false},
		{provider: "vllm", want: true},
		{provider: "ollama", want: false},
		{provider: "openai", want: false},
		{provider: "fake", want: false},
		{provider: "", want: false},
	}

	for _, tc := range tests {
		if got := provider.SupportsSpeed(provider.Model{Provider: tc.provider}); got != tc.want {
			t.Fatalf("SupportsSpeed(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

// metricsServer answers every path with one body.
func metricsServer(t *testing.T, body string) *httptest.Server {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/metrics" && r.URL.Path != "/v1/metrics" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(srv.Close)

	return srv
}
