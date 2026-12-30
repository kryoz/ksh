package tools_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/web"
)

// fakeWeb is a WebSource with canned search hits and fetch text.
type fakeWeb struct {
	results    []web.Result
	searchErr  error
	configured bool
	page       web.FetchResponse
	fetchErr   error
	queries    []string
	urls       []string
}

// Search implements tools.WebSource.
func (f *fakeWeb) Search(_ context.Context, query string, maxResults int) ([]web.Result, error) {
	f.queries = append(f.queries, query)
	if f.searchErr != nil {
		return nil, f.searchErr
	}
	if maxResults > 0 && len(f.results) > maxResults {
		return f.results[:maxResults], nil
	}

	return f.results, nil
}

// Fetch implements tools.WebSource.
func (f *fakeWeb) Fetch(_ context.Context, url string, _ bool) (web.FetchResponse, error) {
	f.urls = append(f.urls, url)
	if f.fetchErr != nil {
		return web.FetchResponse{}, f.fetchErr
	}

	return f.page, nil
}

// Configured implements tools.WebSource.
func (f *fakeWeb) Configured() bool { return f.configured }

// MaxResults implements tools.WebSource.
func (f *fakeWeb) MaxResults() int { return 2 }

// FetchBounds implements tools.WebSource.
func (f *fakeWeb) FetchBounds() (int, int) { return 2000, 50 << 10 }

func TestWebSearchFormatsHits(t *testing.T) {
	t.Parallel()

	source := &fakeWeb{configured: true, results: []web.Result{
		{Title: "First hit", URL: "https://example.test/a", Snippet: "alpha"},
		{Title: "Second hit", URL: "https://example.test/b", Snippet: "beta"},
	}}

	result, err := tools.NewWebSearch(source).Execute(context.Background(),
		json.RawMessage(`{"query":"ksh harness","max_results":1}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("result = %+v, want a successful search", result)
	}
	for _, want := range []string{"1. First hit", "https://example.test/a", "alpha"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("content = %q, want %q", result.Content, want)
		}
	}
	if strings.Contains(result.Content, "Second hit") {
		t.Fatalf("content = %q, want max_results respected", result.Content)
	}
	if len(source.queries) != 1 || source.queries[0] != "ksh harness" {
		t.Fatalf("queries = %v, want the query passed through", source.queries)
	}
}

func TestWebSearchRefusesWhenUnconfigured(t *testing.T) {
	t.Parallel()

	result, err := tools.NewWebSearch(&fakeWeb{}).Execute(context.Background(),
		json.RawMessage(`{"query":"anything"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "not configured") {
		t.Fatalf("result = %+v, want the setup hint", result)
	}
}

func TestWebSearchRequiresQuery(t *testing.T) {
	t.Parallel()

	result, err := tools.NewWebSearch(&fakeWeb{configured: true}).Execute(context.Background(),
		json.RawMessage(`{}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "query") {
		t.Fatalf("result = %+v, want the refusal to name the missing field", result)
	}
}

func TestWebSearchReportsBackendFailure(t *testing.T) {
	t.Parallel()

	source := &fakeWeb{configured: true, searchErr: errors.New("SearXNG search API error (403)")}

	result, err := tools.NewWebSearch(source).Execute(context.Background(),
		json.RawMessage(`{"query":"x"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "403") {
		t.Fatalf("result = %+v, want the backend status surfaced", result)
	}
}

func TestWebFetchReturnsPageText(t *testing.T) {
	t.Parallel()

	source := &fakeWeb{page: web.FetchResponse{
		Title: "Doc", ContentType: "text/html", Text: "body text", TotalLines: 3, TotalBytes: 120,
	}}

	result, err := tools.NewWebFetch(source).Execute(context.Background(),
		json.RawMessage(`{"url":"https://example.test/doc"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	for _, want := range []string{"Doc", "body text", "https://example.test/doc"} {
		if !strings.Contains(result.Content, want) {
			t.Fatalf("content = %q, want %q", result.Content, want)
		}
	}
}

func TestWebFetchTruncatesAndSpills(t *testing.T) {
	t.Parallel()

	long := strings.Repeat("line\n", 3000)
	source := &fakeWeb{page: web.FetchResponse{Text: long, TotalLines: 3001, TotalBytes: len(long)}}

	result, err := tools.NewWebFetch(source).Execute(context.Background(),
		json.RawMessage(`{"url":"https://example.test/big"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(result.Content, "[truncated:") {
		t.Fatalf("content = %q, want the truncation notice", result.Content)
	}
	if !strings.Contains(result.Content, "full content saved to") {
		t.Fatalf("content = %q, want the spillover path", result.Content)
	}
}

func TestWebFetchReportsFailure(t *testing.T) {
	t.Parallel()

	source := &fakeWeb{fetchErr: errors.New("refusing to fetch private/loopback address: 127.0.0.1")}

	result, err := tools.NewWebFetch(source).Execute(context.Background(),
		json.RawMessage(`{"url":"http://127.0.0.1/x"}`), nil)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "private") {
		t.Fatalf("result = %+v, want the guard refusal reported", result)
	}
}
