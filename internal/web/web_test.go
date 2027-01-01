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

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func textResponse(status int, contentType, body, location string) *http.Response {
	header := http.Header{"Content-Type": []string{contentType}}
	if location != "" {
		header.Set("Location", location)
	}

	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestFetchGuardsResponsesAndRedirects(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		raw       bool
		roundTrip roundTripFunc
		wantErr   string
		wantText  string
		wantTitle string
	}{
		{
			name: "a redirect to a private address is refused",
			roundTrip: func(r *http.Request) (*http.Response, error) {
				if r.URL.Path == "/page" {
					return textResponse(http.StatusFound, "", "", "http://127.0.0.1/secret"), nil
				}

				return textResponse(http.StatusOK, "text/plain", "secret", ""), nil
			},
			wantErr: "redirect to a private/loopback address: 127.0.0.1",
		},
		{
			name: "a redirect chain is bounded",
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return textResponse(http.StatusFound, "", "", "https://example.com/loop"), nil
			},
			wantErr: "too many redirects",
		},
		{
			name: "a non-2xx answer is an error",
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return textResponse(http.StatusNotFound, "text/plain", "missing", ""), nil
			},
			wantErr: "HTTP 404",
		},
		{
			name: "a binary content type is refused",
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return textResponse(http.StatusOK, "image/png", "PNG", ""), nil
			},
			wantErr: "unsupported content type",
		},
		{
			name: "html is converted to text",
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return textResponse(http.StatusOK, "text/html; charset=utf-8", "<title>Hi</title><p>body</p>", ""), nil
			},
			wantText:  "body",
			wantTitle: "Hi",
		},
		{
			name: "raw keeps the markup and skips the title",
			raw:  true,
			roundTrip: func(r *http.Request) (*http.Response, error) {
				return textResponse(http.StatusOK, "text/html; charset=utf-8", "<title>Hi</title><p>body</p>", ""), nil
			},
			wantText: "<p>body</p>",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			service := &Service{client: &http.Client{Transport: tc.roundTrip}}
			got, err := service.Fetch(context.Background(), "https://example.com/page", tc.raw)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Fetch() error = %v, want %q", err, tc.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("Fetch() error = %v", err)
			}
			if !strings.Contains(got.Text, tc.wantText) {
				t.Fatalf("Text = %q, want %q", got.Text, tc.wantText)
			}
			if got.Title != tc.wantTitle {
				t.Fatalf("Title = %q, want %q", got.Title, tc.wantTitle)
			}
		})
	}
}
