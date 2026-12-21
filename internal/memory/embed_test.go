package memory

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// fakeEmbedder is the deterministic embedder of a test: explicit vectors for
// the texts a test names, one shared vector for the rest.
type fakeEmbedder struct {
	vectors map[string][]float32
	common  []float32
	fail    bool
}

func (f *fakeEmbedder) Model() string { return "fake" }

func (f *fakeEmbedder) Embed(ctx context.Context, texts []string) ([][]float32, error) {
	if f.fail {
		return nil, errors.New("endpoint is down")
	}

	out := make([][]float32, 0, len(texts))
	for _, text := range texts {
		if vector, ok := f.vectors[text]; ok {
			out = append(out, vector)

			continue
		}
		out = append(out, f.common)
	}

	return out, nil
}

// embeddingsServer is an OpenAI-compatible endpoint of a test: it answers with
// the vectors of the texts it read, and it records the input of every call.
type embeddingsServer struct {
	requests [][]string
	fail     bool
}

func (s *embeddingsServer) handle(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Input []string `json:"input"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)

		return
	}
	s.requests = append(s.requests, body.Input)

	if s.fail {
		http.Error(w, "embedding failed", http.StatusInternalServerError)

		return
	}

	data := make([]embedData, 0, len(body.Input))
	for i, text := range body.Input {
		data = append(data, embedData{Index: i, Embedding: vectorOf(text)})
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(embedResponse{Data: data})
}

// vectorOf is a deterministic 4-dimensional vector of one text: the character
// codes spread over the dimensions.
func vectorOf(text string) []float32 {
	vector := make([]float32, 4)
	for i := 0; i < len(text); i++ {
		vector[i%4] += float32(text[i]%13+1) / 100
	}

	return vector
}

func TestHTTPEmbedderKeepsTheOrderOfTheInput(t *testing.T) {
	server := &embeddingsServer{}
	endpoint := httptest.NewServer(http.HandlerFunc(server.handle))
	defer endpoint.Close()

	embedder, err := NewHTTPEmbedder(EmbeddingsConfig{
		Endpoint: endpoint.URL,
		Model:    "bge-m3",
		Batch:    2,
		Timeout:  time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPEmbedder() error = %v", err)
	}

	texts := []string{"миграции", "кеш Redis", "стеммер"}
	got, err := embedder.Embed(context.Background(), texts)
	if err != nil {
		t.Fatalf("Embed() error = %v", err)
	}
	if len(got) != len(texts) {
		t.Fatalf("Embed() returned %d vectors, want %d", len(got), len(texts))
	}
	for i, text := range texts {
		if !sameVector(got[i], vectorOf(text)) {
			t.Fatalf("Embed()[%d] does not match the vector of %q", i, text)
		}
	}
	if len(server.requests) != 2 {
		t.Fatalf("the endpoint saw %d requests, want one per batch of two", len(server.requests))
	}
}

func TestHTTPEmbedderReportsABrokenEndpoint(t *testing.T) {
	server := &embeddingsServer{fail: true}
	endpoint := httptest.NewServer(http.HandlerFunc(server.handle))
	defer endpoint.Close()

	embedder, err := NewHTTPEmbedder(EmbeddingsConfig{
		Endpoint: endpoint.URL,
		Model:    "bge-m3",
		Timeout:  time.Second,
	})
	if err != nil {
		t.Fatalf("NewHTTPEmbedder() error = %v", err)
	}

	if _, err := embedder.Embed(context.Background(), []string{"миграции"}); err == nil {
		t.Fatal("Embed() error = nil, want the endpoint failure")
	}
}

func TestNewHTTPEmbedderRefusesAnIncompleteConfig(t *testing.T) {
	if _, err := NewHTTPEmbedder(EmbeddingsConfig{Model: "bge-m3"}); err == nil {
		t.Fatal("NewHTTPEmbedder() error = nil, want the endpoint named")
	}
	if _, err := NewHTTPEmbedder(EmbeddingsConfig{Endpoint: "http://127.0.0.1:8001"}); err == nil {
		t.Fatal("NewHTTPEmbedder() error = nil, want the model named")
	}
}

// hybridService is a memory of a test with a semantic half the test controls.
func hybridService(t *testing.T, embedder Embedder) (*Service, *FTSIndex) {
	t.Helper()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# проект\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	cfg := DefaultConfig()
	store := NewFileStore(filepath.Join(root, cfg.Root))
	index, err := NewIndex(filepath.Join(root, cfg.Root))
	if err != nil {
		t.Fatalf("NewIndex() error = %v", err)
	}
	t.Cleanup(func() { _ = index.Close() })

	service := NewService(cfg, store, index, NewGate(cfg.Gate, root), obs.NewCounters(), root)
	t.Cleanup(func() { _ = service.Close() })

	if embedder != nil {
		if err := service.SetEmbedder(embedder); err != nil {
			t.Fatalf("SetEmbedder() error = %v", err)
		}
	}

	return service, index
}

func TestHybridSearchFindsARecordByAnotherWord(t *testing.T) {
	service, _ := hybridService(t, &fakeEmbedder{
		common: []float32{0.01, 0.01, 0.01, 0.01},
		vectors: map[string][]float32{
			"Применённые миграции не редактируем\nМиграции, уже накатанные на окружения, неизменяемы.\nНа окружениях они уже применены, правка расходится с реальной схемой.\nАгент создаёт новую миграцию вместо правки старой.": {0.9, 0.1, 0, 0},
			"Кеш Редиса и его время жизни\nЗаписи кеша истекают.\nАгент проверяет TTL.": {0, 0.9, 0.1, 0},
		},
	})

	migrations := goodProposal()
	if _, violations, err := service.Remember(context.Background(), migrations); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}
	cache := Proposal{
		Type:    TypeGotcha,
		Key:     "redis-ttl",
		Title:   "Кеш Редиса и его время жизни",
		Claim:   "Записи кеша истекают.",
		Impact:  "Агент проверяет TTL.",
		Sources: []Source{{Path: "README.md"}},
		Origin:  OriginUser,
	}
	if _, violations, err := service.Remember(context.Background(), cache); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	// A query that shares no word with the migrations record still finds it:
	// the vectors carry the meaning the words do not.
	hits, err := service.Search(context.Background(), "переезд базы данных на новую версию схемы", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(hits) == 0 || hits[0].Record.ID != migrations.ID() {
		t.Fatalf("Search() = %+v, want the migrations record first", hits)
	}
}

func TestHybridSearchFallsBackToTermsWhenTheEndpointIsDown(t *testing.T) {
	service, _ := hybridService(t, &fakeEmbedder{fail: true})

	notes := goodProposal()
	if _, violations, err := service.Remember(context.Background(), notes); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	hits, err := service.Search(context.Background(), "миграции", Filter{})
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if len(hits) != 1 || hits[0].Record.ID != notes.ID() {
		t.Fatalf("Search() = %+v, want the record by its terms", hits)
	}
}

func TestReindexFillsTheVectorsAndAModelChangeDropsThem(t *testing.T) {
	service, index := hybridService(t, &fakeEmbedder{common: []float32{0.5, 0, 0, 0}})

	notes := goodProposal()
	if _, violations, err := service.Remember(context.Background(), notes); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}
	if err := service.Reindex(context.Background()); err != nil {
		t.Fatalf("Reindex() error = %v", err)
	}

	vectors, err := index.vectorsFor(context.Background(), string(TierNotes), string(StatusActive), Type(""))
	if err != nil {
		t.Fatalf("vectorsFor() error = %v", err)
	}
	if _, ok := vectors[notes.ID()]; !ok {
		t.Fatalf("the reindex left no vector for %s", notes.ID())
	}

	// Another model makes the stored set noise: it is dropped, not served.
	if err := service.SetEmbedder(modelEmbedder{Embedder: &fakeEmbedder{common: []float32{0, 0.5, 0, 0}}, model: "other"}); err != nil {
		t.Fatalf("SetEmbedder() error = %v", err)
	}

	vectors, err = index.vectorsFor(context.Background(), string(TierNotes), string(StatusActive), Type(""))
	if err != nil {
		t.Fatalf("vectorsFor() error = %v", err)
	}
	if len(vectors) != 0 {
		t.Fatalf("the index kept %d vectors of another model, want none", len(vectors))
	}
}

func TestFuseRRFMergesTwoChannels(t *testing.T) {
	tests := []struct {
		name     string
		first    []rankedID
		second   []rankedID
		limit    int
		wantHead string
		wantSize int
	}{
		{
			name:     "both channels agree",
			first:    []rankedID{{id: "a"}, {id: "b"}},
			second:   []rankedID{{id: "a"}, {id: "c"}},
			limit:    3,
			wantHead: "a",
			wantSize: 3,
		},
		{
			name:     "one channel loves what the other never saw",
			first:    []rankedID{{id: "z"}},
			second:   []rankedID{{id: "a"}, {id: "b"}},
			limit:    3,
			wantHead: "a",
			wantSize: 3,
		},
		{
			name:     "the limit cuts the tail",
			first:    []rankedID{{id: "a"}, {id: "b"}, {id: "c"}},
			second:   []rankedID{{id: "d"}, {id: "e"}, {id: "f"}},
			limit:    2,
			wantHead: "a",
			wantSize: 2,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fused := fuseRRF(test.first, test.second, test.limit)
			if len(fused) != test.wantSize {
				t.Fatalf("fuseRRF() returned %d records, want %d", len(fused), test.wantSize)
			}
			if fused[0].id != test.wantHead {
				t.Fatalf("fuseRRF() = %+v, want %q first", fused, test.wantHead)
			}
			// The scores descend: the head outranks the tail, ties are broken
			// by the identifier.
			for i := 1; i < len(fused); i++ {
				if fused[i-1].score < fused[i].score {
					t.Fatalf("fuseRRF() is not in descending score order: %+v", fused)
				}
			}
		})
	}
}

func TestCosineAndVectorRoundtrip(t *testing.T) {
	vector := []float32{0.5, -0.25, 0.125, 0}
	decoded := decodeVector(encodeVector(vector))
	if !sameVector(decoded, vector) {
		t.Fatalf("decode(encode(v)) = %v, want %v", decoded, vector)
	}

	same := []float32{1, 1, 0, 0}
	opposite := []float32{-1, -1, 0, 0}
	if cosine(same, same) < 0.999 {
		t.Fatalf("cosine(same, same) = %f, want 1", cosine(same, same))
	}
	if cosine(same, opposite) > -0.999 {
		t.Fatalf("cosine(same, opposite) = %f, want -1", cosine(same, opposite))
	}
	if cosine(same, []float32{1, 0}) != 0 {
		t.Fatal("vectors of different dimensions are not comparable, want 0")
	}
}

func sameVector(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// modelEmbedder renames an embedder, so a test can pin the drop of a set made
// by another model.
type modelEmbedder struct {
	Embedder
	model string
}

func (m modelEmbedder) Model() string { return m.model }

func TestHTTPEmbedderRefusesMisnumberedVectors(t *testing.T) {
	answer := `{"data":[{"object":"embedding","index":1,"embedding":[1,0,0,0]},{"object":"embedding","index":1,"embedding":[0,1,0,0]}]}`
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(answer))
	}))
	defer endpoint.Close()

	embedder, err := NewHTTPEmbedder(EmbeddingsConfig{Endpoint: endpoint.URL, Model: "bge-m3", Timeout: time.Second})
	if err != nil {
		t.Fatalf("NewHTTPEmbedder() error = %v", err)
	}
	if _, err := embedder.Embed(context.Background(), []string{"a", "b"}); err == nil {
		t.Fatal("Embed() error = nil, want the duplicate number refused")
	}
}
