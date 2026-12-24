package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// prefixProbeTimeout bounds the capability check. A local engine answers
// /metrics in milliseconds; a slow endpoint means it is not there to answer.
const prefixProbeTimeout = 2 * time.Second

// maxMetricsBytes caps the metrics body: the section the probe reads is a few
// hundred bytes, and a server that streams more is not answering the probe.
const maxMetricsBytes = 64 << 10

// PrefixSupport is the answer of one endpoint to the shared-prefix capability
// check. Chunk is the prefill chunk size the engine advertises: a boundary the
// engine rounds down lands on a whole number of chunks.
type PrefixSupport struct {
	Supported bool
	Chunk     int
	// Reason explains a refusal in words. A silent "not supported" reads as a
	// cache hit to the model, which is the failure this type exists to prevent.
	Reason string
}

// ProbePrefixSupport asks the endpoint of a model whether its engine keeps a
// pinned prefix boundary. A network failure is an answer, not an error: the
// caller gets "not supported" with the reason, and the request goes through.
func ProbePrefixSupport(ctx context.Context, model Model) (PrefixSupport, error) {
	if model.Provider == "fake" {
		return PrefixSupport{Reason: "the fake provider has no prefix cache"}, nil
	}
	if strings.TrimSpace(model.BaseURL) == "" {
		return PrefixSupport{Reason: "the model has no endpoint to probe"}, nil
	}

	ctx, cancel := context.WithTimeout(ctx, prefixProbeTimeout)
	defer cancel()

	client := &http.Client{Transport: http.DefaultTransport}
	var lastReason string
	for _, endpoint := range metricsEndpoints(model) {
		body, problem := fetchMetrics(ctx, client, endpoint, model.APIKey, maxMetricsBytes)
		if problem != "" {
			lastReason = problem
			continue
		}

		// A Prometheus text body (vLLM, llama.cpp) never carries the JSON
		// engine section: the check happened, and the engine does not
		// advertise a pin. Reporting it as a parse error would read as a
		// failed check, not as an engine without the capability.
		if !strings.HasPrefix(strings.TrimSpace(body), "{") {
			return PrefixSupport{Reason: "this engine does not advertise shared_prefix=1"}, nil
		}
		engine, err := metricsEngine(body)
		if err != nil {
			return PrefixSupport{}, err
		}
		if !advertisesSharedPrefix(engine) {
			return PrefixSupport{Reason: "this engine does not advertise shared_prefix=1"}, nil
		}

		return PrefixSupport{Supported: true, Chunk: metricInt(engine["chunk"])}, nil
	}

	return PrefixSupport{Reason: lastReason}, nil
}

// metricsEngine decodes the engine section of a metrics body. A body that is
// not the JSON the probe expects is a probe failure, not a "not supported":
// the caller must not report a cache state it never read.
func metricsEngine(body string) (map[string]any, error) {
	var doc struct {
		Engine map[string]any `json:"engine"`
	}
	if err := json.Unmarshal([]byte(body), &doc); err != nil {
		return nil, fmt.Errorf("parsing the metrics body: %w", err)
	}

	return doc.Engine, nil
}

// advertisesSharedPrefix reads the shared_prefix key, which the front sends as
// the string "1" and an engine may send as the number 1.
func advertisesSharedPrefix(engine map[string]any) bool {
	return metricInt(engine["shared_prefix"]) == 1
}

// metricInt reads a metric that arrives as a number or as a decimal string.
func metricInt(value any) int {
	switch typed := value.(type) {
	case float64:
		return int(typed)
	case int:
		return typed
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(typed))
		if err != nil {
			return 0
		}

		return n
	default:
		return 0
	}
}
