package web

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// SearXNG search API knobs (https://docs.searxng.org/dev/search_api.html).
const (
	searxngSearchPath  = "/search"
	searxngFormatJSON  = "json"
	searxngSafeSearch  = "0"
	searxngPageResults = 20
)

// maxProviderBodyBytes bounds one vendor response body.
const maxProviderBodyBytes = 4 << 20

// Result is one search hit, normalized across backends.
type Result struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// Searcher is one search backend. SearXNG is the only implementation today;
// a hosted provider lands as a second one without touching the tools.
type Searcher interface {
	// Name identifies the backend in reports and error messages.
	Name() string
	// Search runs one query and returns at most maxResults hits.
	Search(ctx context.Context, query string, maxResults int) ([]Result, error)
}

// Service is the web layer of one harness run: the active search backend plus
// the plain HTTP reader, sharing one bounded HTTP client.
type Service struct {
	cfg    Config
	client *http.Client
}

// NewService returns the web layer for a resolved configuration.
func NewService(cfg Config) *Service {
	cfg = cfg.withDefaults()

	return &Service{
		cfg: cfg,
		client: &http.Client{
			Timeout:   cfg.Timeout,
			Transport: http.DefaultTransport,
		},
	}
}

// Config returns the resolved configuration the service runs with.
func (s *Service) Config() Config {
	return s.cfg
}

// Configured reports whether the active search backend can serve a query
// without further setup. A self-hosted backend is configured only when the
// user set a base URL: the built-in default is a hint, not a setting.
func (s *Service) Configured() bool {
	switch s.cfg.Provider {
	case ProviderSearxng:
		return strings.TrimSpace(s.cfg.BaseURL) != ""
	default:
		return false
	}
}

// ProviderNames returns the backend names the harness knows.
func ProviderNames() []string {
	return []string{ProviderSearxng}
}

// Searcher returns the active search backend, refusing an unknown name the
// way the reference extension does: the caller sees the valid set.
func (s *Service) Searcher() (Searcher, error) {
	switch s.cfg.Provider {
	case ProviderSearxng:
		return &searxng{cfg: s.cfg, client: s.client}, nil
	default:
		return nil, fmt.Errorf("unknown web_search provider %q: valid providers: %s",
			s.cfg.Provider, strings.Join(ProviderNames(), ", "))
	}
}

// MaxResults is the configured default number of search hits.
func (s *Service) MaxResults() int {
	return s.cfg.MaxResults
}

// FetchBounds are the reading bounds of one fetch: the line and byte caps the
// text is cut to before it reaches the model.
func (s *Service) FetchBounds() (lines, bytes int) {
	return s.cfg.MaxFetchLines, s.cfg.MaxFetchBytes
}

// Search runs one query against the active backend.
func (s *Service) Search(ctx context.Context, query string, maxResults int) ([]Result, error) {
	searcher, err := s.Searcher()
	if err != nil {
		return nil, err
	}

	return searcher.Search(ctx, query, maxResults)
}

// searxng talks to a self-hosted SearXNG instance over its JSON API.
type searxng struct {
	cfg    Config
	client *http.Client
}

// searxngRawResult is one hit of the SearXNG JSON response.
type searxngRawResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Content string `json:"content"`
}

// searxngRawResponse is the envelope of the SearXNG JSON API.
type searxngRawResponse struct {
	Results []searxngRawResult `json:"results"`
}

// Name implements Searcher.
func (p *searxng) Name() string {
	return ProviderSearxng
}

// Search implements Searcher. SearXNG exposes only page pagination, not a
// count, so one page is requested and the result is cut client-side.
func (p *searxng) Search(ctx context.Context, query string, maxResults int) ([]Result, error) {
	base := strings.TrimRight(strings.TrimSpace(p.cfg.BaseURL), "/")
	if base == "" {
		return nil, fmt.Errorf("SearXNG is not configured: set SEARXNG_URL or the web.baseURL of %s (default %s)",
			"config.json", DefaultSearxngURL)
	}
	// The provider endpoint is the user's own configuration: a self-hosted
	// instance on localhost is normal, so the model-facing guard does not
	// apply here. The fetch tool keeps it.
	parsed, err := url.Parse(base)
	if err != nil || !strings.HasPrefix(parsed.Scheme, "http") || parsed.Host == "" {
		return nil, fmt.Errorf("invalid SearXNG base URL %q: expected an absolute http(s) URL", base)
	}
	if maxResults <= 0 {
		maxResults = p.cfg.MaxResults
	}

	endpoint := p.searchURL(base, query)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("building search request: %w", err)
	}
	request.Header.Set("Accept", "application/json")
	if key := strings.TrimSpace(p.cfg.APIKey); key != "" {
		request.Header.Set("Authorization", "Bearer "+key)
	}

	response, err := p.client.Do(request)
	if err != nil {
		return nil, fmt.Errorf("calling SearXNG at %s: %w", base, err)
	}
	defer func() { _ = response.Body.Close() }()

	if response.StatusCode < 200 || response.StatusCode > 299 {
		body, _ := io.ReadAll(io.LimitReader(response.Body, 4<<10))
		return nil, fmt.Errorf("SearXNG search API error (%d)%s: %s",
			response.StatusCode, searxngStatusHint(response.StatusCode), strings.TrimSpace(string(body)))
	}

	var raw searxngRawResponse
	if err := json.NewDecoder(io.LimitReader(response.Body, maxProviderBodyBytes)).Decode(&raw); err != nil {
		return nil, fmt.Errorf("decoding SearXNG response: %w", err)
	}

	return searxngResults(raw.Results, maxResults), nil
}

// searchURL builds one JSON API request for the query.
func (p *searxng) searchURL(base, query string) string {
	endpoint := base + searxngSearchPath
	params := url.Values{
		"q":          []string{query},
		"format":     []string{searxngFormatJSON},
		"safesearch": []string{searxngSafeSearch},
	}

	return endpoint + "?" + params.Encode()
}

// searxngResults normalizes raw hits, cutting them to the requested count.
func searxngResults(raw []searxngRawResult, maxResults int) []Result {
	if maxResults > 0 && len(raw) > maxResults {
		raw = raw[:maxResults]
	}

	out := make([]Result, 0, len(raw))
	for _, item := range raw {
		out = append(out, Result{Title: item.Title, URL: item.URL, Snippet: item.Content})
	}

	return out
}

// searxngStatusHint names the actionable fix for the two statuses that are
// almost always a setup mistake: 401 is a rejected proxy token, 403 means the
// instance has JSON output disabled.
func searxngStatusHint(status int) string {
	switch status {
	case http.StatusUnauthorized:
		return " (the instance's reverse proxy rejected the Bearer token; check SEARXNG_API_KEY or web.apiKey)"
	case http.StatusForbidden:
		return " (the instance may have JSON output disabled; enable 'json' under 'search.formats' in its settings.yml)"
	default:
		return ""
	}
}
