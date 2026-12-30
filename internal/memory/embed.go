package memory

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
)

// Embedder is the semantic half of the search: one call turns texts into
// vectors of one fixed dimension, comparable across the calls of one model.
type Embedder interface {
	Embed(ctx context.Context, texts []string) ([][]float32, error)
	// Model names the model the vectors were made with. Vectors of one model
	// are meaningless against a query of another, so the index keys its
	// vectors on this name and drops them when it changes.
	Model() string
}

// HTTPEmbedder implements Embedder over an OpenAI-compatible
// /v1/embeddings endpoint, the shape a local text-embeddings server speaks.
type HTTPEmbedder struct {
	endpoint string
	model    string
	batch    int
	client   *http.Client
}

// embedRequest is the body one call sends.
type embedRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

// embedResponse is the body one call reads back.
type embedResponse struct {
	Data []embedData `json:"data"`
}

type embedData struct {
	Index     int       `json:"index"`
	Embedding []float32 `json:"embedding"`
}

// NewHTTPEmbedder builds the client of one embeddings endpoint.
func NewHTTPEmbedder(cfg EmbeddingsConfig) (*HTTPEmbedder, error) {
	if cfg.Endpoint == "" {
		return nil, fmt.Errorf("memory: у эмбеддингов не задан endpoint")
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("memory: у эмбеддингов не задана модель")
	}

	batch := cfg.Batch
	if batch <= 0 {
		batch = 32
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 2 * time.Second
	}

	return &HTTPEmbedder{
		endpoint: strings.TrimRight(cfg.Endpoint, "/"),
		model:    cfg.Model,
		batch:    batch,
		client:   &http.Client{Timeout: timeout},
	}, nil
}

// Model implements Embedder.
func (e *HTTPEmbedder) Model() string {
	return e.model
}

// Embed implements Embedder. The texts go to the endpoint in batches and the
// answer keeps the order of the input, whatever order the endpoint numbers
// its data in.
func (e *HTTPEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if len(texts) == 0 {
		return nil, nil
	}

	out := make([][]float32, 0, len(texts))
	for start := 0; start < len(texts); start += e.batch {
		end := start + e.batch
		if end > len(texts) {
			end = len(texts)
		}

		vectors, err := e.embedBatch(ctx, texts[start:end])
		if err != nil {
			return nil, err
		}
		out = append(out, vectors...)
	}

	return out, nil
}

// embedBatch sends one request and reads one answer. The endpoint numbers its
// embeddings, so the answer is sorted back into the order of the input.
func (e *HTTPEmbedder) embedBatch(ctx context.Context, texts []string) ([][]float32, error) {
	body, err := json.Marshal(embedRequest{Model: e.model, Input: texts})
	if err != nil {
		return nil, fmt.Errorf("memory: encoding the embeddings request: %w", err)
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, e.endpoint+"/v1/embeddings", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("memory: building the embeddings request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := e.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("memory: the embeddings endpoint: %w", err)
	}
	defer func() { _ = response.Body.Close() }()

	// A batch of long vectors is megabytes of JSON; the cap is a guard
	// against an endpoint that never stops answering, not a budget.
	raw, err := io.ReadAll(io.LimitReader(response.Body, embedAnswerMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("memory: reading the embeddings answer: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("memory: the embeddings endpoint answered %d: %.200s", response.StatusCode, raw)
	}

	var answer embedResponse
	if err := json.Unmarshal(raw, &answer); err != nil {
		return nil, fmt.Errorf("memory: parsing the embeddings answer: %w", err)
	}
	if len(answer.Data) != len(texts) {
		return nil, fmt.Errorf("memory: the embeddings endpoint returned %d vectors for %d texts",
			len(answer.Data), len(texts))
	}

	// The numbers place every vector; a number outside the batch or used
	// twice would hand one text the vector of another.
	seen := make([]bool, len(texts))
	for _, datum := range answer.Data {
		if datum.Index < 0 || datum.Index >= len(texts) || seen[datum.Index] {
			return nil, fmt.Errorf("memory: the embeddings endpoint numbered a vector %d for %d texts",
				datum.Index, len(texts))
		}
		seen[datum.Index] = true
	}

	sort.Slice(answer.Data, func(i, j int) bool { return answer.Data[i].Index < answer.Data[j].Index })
	out := make([][]float32, 0, len(texts))
	for _, datum := range answer.Data {
		if len(datum.Embedding) == 0 {
			return nil, fmt.Errorf("memory: the embeddings endpoint returned an empty vector")
		}
		out = append(out, datum.Embedding)
	}

	return out, nil
}

// encodeVector packs a vector into the blob the index stores: little-endian
// float32, a format two runs of the same build read back the same.
func encodeVector(vector []float32) []byte {
	blob := make([]byte, 4*len(vector))
	for i, value := range vector {
		binary.LittleEndian.PutUint32(blob[i*4:], math.Float32bits(value))
	}

	return blob
}

// decodeVector unpacks one blob the index stores.
func decodeVector(blob []byte) []float32 {
	vector := make([]float32, len(blob)/4)
	for i := range vector {
		vector[i] = math.Float32frombits(binary.LittleEndian.Uint32(blob[i*4:]))
	}

	return vector
}

// cosine is the similarity of two vectors: 1 for one direction, 0 for
// unrelated, negative for opposite. Two vectors of different dimensions are
// unrelated by definition.
func cosine(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}

	var dot, normA, normB float64
	for i := range a {
		dot += float64(a[i]) * float64(b[i])
		normA += float64(a[i]) * float64(a[i])
		normB += float64(b[i]) * float64(b[i])
	}
	if normA == 0 || normB == 0 {
		return 0
	}

	return dot / math.Sqrt(normA*normB)
}

// embedAnswerMaxBytes bounds one answer of the embeddings endpoint: enough
// for a batch of long vectors, small enough to stop an endpoint that talks
// forever.
const embedAnswerMaxBytes = 64 << 20

// rrfK damps the rank each channel contributes in the fusion: a rank of one
// is worth much more than a rank of two, and the tail of a channel matters
// less than its head. The constant is the one the hybrid-search literature
// defaults to.
const rrfK = 60.0

// rankedID is one candidate of a channel: the record and how strong its claim
// on the answer is.
type rankedID struct {
	id    string
	score float64
}

// fuseRRF merges two ranked channels: a record that both channels agree on
// outranks a record one channel loves alone. The order of the input is the
// rank; a tie is broken by the identifier, so two runs of the same query
// answer the same.
func fuseRRF(first, second []rankedID, limit int) []rankedID {
	scores := make(map[string]float64, len(first)+len(second))
	for rank, item := range first {
		scores[item.id] += 1 / (rrfK + float64(rank+1))
	}
	for rank, item := range second {
		scores[item.id] += 1 / (rrfK + float64(rank+1))
	}

	out := make([]rankedID, 0, len(scores))
	for id, score := range scores {
		out = append(out, rankedID{id: id, score: score})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].score == out[j].score {
			return out[i].id < out[j].id
		}

		return out[i].score > out[j].score
	})
	if len(out) > limit {
		out = out[:limit]
	}

	return out
}
