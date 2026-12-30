package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestCheckURLRefusesPrivateTargets(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		url   string
		refus bool
	}{
		{name: "public page", url: "https://example.com/x", refus: false},
		{name: "loopback host", url: "http://localhost:8080/admin", refus: true},
		{name: "loopback ip", url: "http://127.0.0.1/x", refus: true},
		{name: "metadata address", url: "http://169.254.169.254/latest", refus: true},
		{name: "private range", url: "http://10.0.0.5/x", refus: true},
		{name: "file scheme", url: "file:///etc/passwd", refus: true},
		{name: "no host", url: "http:///x", refus: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := CheckURL(tc.url)
			if tc.refus && err == nil {
				t.Fatalf("CheckURL(%q) accepted a target the fetch tool must refuse", tc.url)
			}
			if !tc.refus && err != nil {
				t.Fatalf("CheckURL(%q) error = %v, want it accepted", tc.url, err)
			}
		})
	}
}

func TestFetchStripsHTML(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html><head><title>Page title</title><style>p{}</style></head>" +
			"<body><script>secret()</script><p>first paragraph</p><div>second block</div></body></html>"))
	}))
	defer server.Close()

	// The fetch guard refuses loopback, so the page is read through the
	// transport directly: this test is about the tag stripper.
	response, err := server.Client().Get(server.URL)
	if err != nil {
		t.Fatalf("GET error = %v", err)
	}
	defer func() { _ = response.Body.Close() }()

	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("reading the body: %v", err)
	}

	page := FetchResponse{Title: ExtractTitle(string(body)), Text: HTMLToText(string(body))}
	if page.Title != "Page title" {
		t.Fatalf("Title = %q, want the page title", page.Title)
	}
	for _, want := range []string{"first paragraph", "second block"} {
		if !strings.Contains(page.Text, want) {
			t.Fatalf("text = %q, want %q", page.Text, want)
		}
	}
	for _, unwanted := range []string{"secret()", "p{}", "<p>", "<div>"} {
		if strings.Contains(page.Text, unwanted) {
			t.Fatalf("text = %q, want %q stripped", page.Text, unwanted)
		}
	}
}

func TestFetchRefusesPrivateAddress(t *testing.T) {
	t.Parallel()

	service := NewService(DefaultConfig())
	if _, err := service.Fetch(context.Background(), "http://127.0.0.1:1/x", false); err == nil {
		t.Fatal("Fetch() error = nil, want the loopback target refused")
	}
}

func TestSearchBuildsGuardedRequest(t *testing.T) {
	t.Parallel()

	var gotPath, gotQuery, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotQuery = r.URL.Path, r.URL.Query().Get("q")
		gotAuth = r.Header.Get("Authorization")
		_, _ = w.Write([]byte(`{"results":[{"title":"Hit","url":"https://example.test/a","content":"snippet"}]}`))
	}))
	defer server.Close()

	service := NewService(Config{
		Provider:   ProviderSearxng,
		BaseURL:    server.URL,
		APIKey:     "token",
		MaxResults: 5,
		Timeout:    5 * time.Second,
	})

	results, err := service.Search(context.Background(), "ksh harness", 0)
	if err != nil {
		t.Fatalf("Search() error = %v", err)
	}
	if gotPath != "/search" || gotQuery != "ksh harness" {
		t.Fatalf("request = %s q=%q, want the JSON API and the query", gotPath, gotQuery)
	}
	if gotAuth != "Bearer token" {
		t.Fatalf("Authorization = %q, want the bearer token", gotAuth)
	}
	if len(results) != 1 || results[0].Title != "Hit" || results[0].Snippet != "snippet" {
		t.Fatalf("results = %+v, want the normalized hit", results)
	}
}

func TestConfiguredNeedsAnExplicitURL(t *testing.T) {
	t.Parallel()

	if NewService(DefaultConfig()).Configured() {
		t.Fatal("Configured() = true, want false until the user sets a URL")
	}
	if !NewService(Config{Provider: ProviderSearxng, BaseURL: "http://search.internal"}).Configured() {
		t.Fatal("Configured() = false, want true once a URL is set")
	}
}

func TestSearcherRefusesUnknownProvider(t *testing.T) {
	t.Parallel()

	_, err := NewService(Config{Provider: "google"}).Searcher()
	if err == nil || !strings.Contains(err.Error(), "google") {
		t.Fatalf("Searcher() error = %v, want the unknown provider named", err)
	}
}
