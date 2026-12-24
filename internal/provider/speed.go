package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// speedProbeTimeout bounds one metrics read. A local engine answers /metrics in
// milliseconds; a slow endpoint means it has no rates to give.
const speedProbeTimeout = 2 * time.Second

// speedMetricsBytes caps the metrics body a speed read takes. A Prometheus body
// carries histogram buckets by the hundred, and the four samples the read needs
// can sit behind them, so the cap is well above the one the prefix probe uses.
const speedMetricsBytes = 1 << 20

// Speed is what an endpoint says about its own throughput. A zero rate means
// the endpoint did not report it, and Reason says why: a status line that shows
// nothing must not read as a stalled engine.
type Speed struct {
	// PrefillTokS is how fast the engine reads prompt tokens.
	PrefillTokS float64 `json:"prefill_tok_s"`
	// DecodeTokS is how fast it writes tokens.
	DecodeTokS float64 `json:"decode_tok_s"`
	// Source names what the numbers came from: "live" for the running request,
	// "gauges" for the last finished one, "totals" for the server lifetime,
	// "measured" for the timing of the stream ksh itself took.
	Source string `json:"source,omitempty"`
	// Reason explains a reading that produced no numbers.
	Reason string `json:"reason,omitempty"`
}

// SupportsSpeed reports whether the provider type of a model has a speed
// endpoint ksh knows how to read. It keeps a client from polling an endpoint
// that has nothing to answer.
func SupportsSpeed(model Model) bool {
	switch model.Provider {
	case "strata", "gufo", "llama.cpp", "vllm":
		return true
	default:
		return false
	}
}

// ProbeSpeed reads the prefill and decode rates the endpoint of a model reports.
// A network failure is an answer, not an error: the caller gets a reason in
// words, and the last reading a client holds stays on screen.
func ProbeSpeed(ctx context.Context, model Model) (Speed, error) {
	if !SupportsSpeed(model) {
		return Speed{Reason: fmt.Sprintf("provider %q has no speed endpoint ksh reads", model.Provider)}, nil
	}
	if strings.TrimSpace(model.BaseURL) == "" {
		return Speed{Reason: "the model has no endpoint to read"}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, speedProbeTimeout)
	defer cancel()

	client := &http.Client{Transport: http.DefaultTransport}
	var lastErr string
	for _, endpoint := range metricsEndpoints(model) {
		body, problem := fetchMetrics(ctx, client, endpoint, model.APIKey, speedMetricsBytes)
		if problem != "" {
			lastErr = problem
			continue
		}

		var speed Speed
		switch model.Provider {
		case "strata":
			speed, problem = speedFromJSON(body)
		case "vllm":
			speed, problem = speedFromVLLM(body, model.ID)
		default:
			speed, problem = speedFromPrometheus(body)
		}
		if problem != "" {
			return Speed{Reason: problem}, nil
		}

		return speed, nil
	}

	return Speed{Reason: lastErr}, nil
}

// fetchMetrics reads one metrics body up to limit bytes, answering with a reason
// in words instead of an error: a probe that found nothing is a fact about the
// endpoint, not a failure of the request.
func fetchMetrics(ctx context.Context, client *http.Client, endpoint, apiKey string, limit int64) (string, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", fmt.Sprintf("building the metrics request: %v", err)
	}
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}

	resp, err := client.Do(req)
	if err != nil {
		return "", "the metrics endpoint did not answer"
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Sprintf("the metrics endpoint returned %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return "", "reading the metrics body"
	}

	return string(body), ""
}

// metricsEndpoints are the URLs a metrics body is served at, in the order a
// probe should try them. A base URL ending in /v1 is the OpenAI API root, while
// the engines serve metrics at the server root, so both are candidates. vLLM
// serves metrics only at the server root: /v1/metrics answers 404, so the
// probe goes straight to the root and never wastes a request on the API root.
func metricsEndpoints(model Model) []string {
	base := strings.TrimRight(strings.TrimSpace(model.BaseURL), "/")
	if model.Provider == "vllm" {
		if root, trimmed := strings.CutSuffix(base, "/v1"); trimmed {
			return []string{root + "/metrics"}
		}
		return []string{base + "/metrics"}
	}
	candidates := []string{base + "/metrics"}
	if root, trimmed := strings.CutSuffix(base, "/v1"); trimmed {
		candidates = append(candidates, root+"/metrics")
	}
	return candidates
}

// speedFromJSON reads the rates of a Strata server: the running request first,
// then the lifetime totals, which keep the last request's numbers on screen
// after the engine goes idle.
func speedFromJSON(body string) (Speed, string) {
	var doc struct {
		Live struct {
			TokS            *float64 `json:"tok_s"`
			PrefillTokSMean *float64 `json:"prefill_tok_s_mean"`
		} `json:"live"`
		Totals struct {
			PromptTokens int     `json:"prompt_tokens"`
			Reused       int     `json:"reused"`
			PromptMS     float64 `json:"prompt_ms"`
			OutputTokens int     `json:"output_tokens"`
			DecodeMS     float64 `json:"decode_ms"`
		} `json:"totals"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return Speed{}, fmt.Sprintf("parsing the metrics body: %v", err)
	}

	speed := Speed{
		PrefillTokS: positive(doc.Live.PrefillTokSMean),
		DecodeTokS:  positive(doc.Live.TokS),
		Source:      "live",
	}
	if speed.PrefillTokS > 0 && speed.DecodeTokS > 0 {
		return speed, ""
	}

	// A prompt read entirely from the cache costs no read time: the totals rate
	// is the tokens the engine actually read over the time it spent reading.
	read := doc.Totals.PromptTokens - doc.Totals.Reused
	if speed.PrefillTokS == 0 {
		speed.PrefillTokS = rate(read, doc.Totals.PromptMS)
	}
	if speed.DecodeTokS == 0 {
		speed.DecodeTokS = rate(doc.Totals.OutputTokens, doc.Totals.DecodeMS)
	}
	if doc.Live.TokS == nil && doc.Live.PrefillTokSMean == nil {
		speed.Source = "totals"
	}
	if speed.PrefillTokS == 0 && speed.DecodeTokS == 0 {
		return Speed{Reason: "the engine has read no tokens yet"}, ""
	}

	return speed, ""
}

// speedFromPrometheus reads the rates of a gufo or llama.cpp server: the
// llama-server gauges carry the last finished request, and the counters give
// the server lifetime average when no request has finished yet.
func speedFromPrometheus(body string) (Speed, string) {
	samples := prometheusSamples(body)

	speed := Speed{
		PrefillTokS: samples["llamacpp:prompt_tokens_seconds"],
		DecodeTokS:  samples["llamacpp:predicted_tokens_seconds"],
		Source:      "gauges",
	}
	if speed.PrefillTokS > 0 && speed.DecodeTokS > 0 {
		return speed, ""
	}

	if speed.PrefillTokS == 0 {
		speed.PrefillTokS = rateFromSeconds(int(samples["llamacpp:prompt_tokens_total"]),
			samples["llamacpp:prompt_seconds_total"])
	}
	if speed.DecodeTokS == 0 {
		speed.DecodeTokS = rateFromSeconds(int(samples["llamacpp:tokens_predicted_total"]),
			samples["llamacpp:tokens_predicted_seconds_total"])
	}
	if speed.PrefillTokS == 0 && speed.DecodeTokS == 0 {
		return Speed{Reason: "the engine has read no tokens yet"}, ""
	}
	speed.Source = "totals"

	return speed, ""
}

// speedFromVLLM reads the lifetime rates of a vLLM server from its Prometheus
// histograms. All durations are seconds, and the prefill numerator is the KV
// tokens actually computed: prompt_tokens_total also counts prefix-cache hits,
// which cost no prefill time, so dividing by it inflates the rate by the hit
// ratio. Decode divides generation tokens by decode time; the inter-token
// latency histogram is the fallback when decode time is not reported.
func speedFromVLLM(body, modelID string) (Speed, string) {
	prefillTime := prometheusSum(body, "vllm:request_prefill_time_seconds_sum", modelID, "", "")
	decodeTime := prometheusSum(body, "vllm:request_decode_time_seconds_sum", modelID, "", "")
	speed := Speed{
		PrefillTokS: ratio(prometheusSum(body, "vllm:request_prefill_kv_computed_tokens_sum", modelID, "", ""), prefillTime),
		DecodeTokS:  ratio(prometheusSum(body, "vllm:generation_tokens_total", modelID, "", ""), decodeTime),
		Source:      "totals",
	}
	if speed.PrefillTokS == 0 {
		speed.PrefillTokS = ratio(prometheusSum(body, "vllm:prompt_tokens_by_source_total", modelID, "source", "local_compute"), prefillTime)
	}
	if speed.DecodeTokS == 0 {
		speed.DecodeTokS = ratio(prometheusSum(body, "vllm:inter_token_latency_seconds_count", modelID, "", ""), prometheusSum(body, "vllm:inter_token_latency_seconds_sum", modelID, "", ""))
	}
	if speed.PrefillTokS == 0 && speed.DecodeTokS == 0 {
		return Speed{Reason: "the engine has read no tokens yet"}, ""
	}
	return speed, ""
}

// prometheusSum adds every sample of one metric name, optionally only the
// series of one model and one label value. A histogram _sum or _count line
// carries the engine and model labels, and a labeled counter such as
// prompt_tokens_by_source_total is read by its label, so the match is on the
// name and the labels, never on a bare line.
func prometheusSum(body, name, modelID, labelKey, labelValue string) float64 {
	total := 0.0
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		head, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		metric, labels, ok := strings.Cut(head, "{")
		if !ok {
			metric = head
		} else {
			labels = strings.TrimSuffix(labels, "}")
		}
		if metric != name {
			continue
		}
		if modelID != "" && !strings.Contains(labels, `model_name="`+modelID+`"`) {
			continue
		}
		if labelKey != "" && !strings.Contains(labels, labelKey+`="`+labelValue+`"`) {
			continue
		}
		value, _, _ := strings.Cut(strings.TrimSpace(rest), " ")
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err == nil {
			total += number
		}
	}
	return total
}

// ratio is tokens per second from a token count and a duration in seconds.
func ratio(tokens, seconds float64) float64 {
	if tokens <= 0 || seconds <= 0 {
		return 0
	}
	return tokens / seconds
}

// prometheusSamples reads the value of every plain sample line of a Prometheus
// text body. A body carrying labels, histograms or comments is read for its
// name and value only: the probe needs four numbers, not a parser.
func prometheusSamples(body string) map[string]float64 {
	samples := map[string]float64{}
	for _, line := range strings.Split(body, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		value, _, ok := strings.Cut(strings.TrimSpace(rest), " ")
		if !ok {
			value = strings.TrimSpace(rest)
		}
		number, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			continue
		}
		samples[name] = number
	}

	return samples
}

// positive keeps a rate the endpoint reported, dropping a null or a zero: a
// zero is the engine saying it has no rate, not a rate of zero.
func positive(value *float64) float64 {
	if value == nil || *value <= 0 {
		return 0
	}

	return *value
}

// rate is tokens per second from a token count and the milliseconds it took.
func rate(tokens int, milliseconds float64) float64 {
	if tokens <= 0 || milliseconds <= 0 {
		return 0
	}

	return float64(tokens) * 1000 / milliseconds
}

// rateFromSeconds is the same over a duration the endpoint counts in seconds,
// which is how Prometheus exposes its counters.
func rateFromSeconds(tokens int, seconds float64) float64 {
	if tokens <= 0 || seconds <= 0 {
		return 0
	}

	return float64(tokens) / seconds
}
