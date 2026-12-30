package web

import "time"

// Provider names known to the harness. One search backend is active at a time.
const (
	ProviderSearxng = "searxng"
	DefaultProvider = ProviderSearxng
)

// DefaultSearxngURL is where a local SearXNG instance usually listens. The
// bare default is a hint, not a configuration: a self-hosted backend counts as
// configured only when the user set a URL, so an untouched setting never
// advertises a search tool that cannot work.
const DefaultSearxngURL = "http://localhost:8080"

// Environment overrides. They win over the config file, so an operator can pin
// a backend without editing it.
const (
	EnvProvider   = "WEB_SEARCH_PROVIDER"
	EnvSearxngURL = "SEARXNG_URL"
	EnvSearxngKey = "SEARXNG_API_KEY"
)

// DefaultMaxResults is the number of search results a call returns when the
// request does not ask for a specific count.
const DefaultMaxResults = 5

// Config is the web section of the harness configuration, with the environment
// overrides already applied.
type Config struct {
	// Enabled gates the whole feature.
	Enabled bool
	// Provider selects the active search backend.
	Provider string
	// BaseURL is the self-hosted backend's address. Empty means "use the
	// built-in default", which does not count as configured.
	BaseURL string
	// APIKey is the optional Bearer token for instances behind an auth proxy.
	APIKey string
	// MaxResults is the default number of search results a call returns.
	MaxResults int
	// Timeout bounds one HTTP request to a search endpoint or a fetched page.
	Timeout time.Duration
	// MaxFetchLines and MaxFetchBytes bound the text a fetch returns; the
	// overflow is spilled to a file.
	MaxFetchLines int
	MaxFetchBytes int
}

// DefaultConfig returns the configuration an unconfigured harness runs with:
// the feature is on, no backend is configured.
func DefaultConfig() Config {
	return Config{
		Enabled:       true,
		Provider:      DefaultProvider,
		MaxResults:    DefaultMaxResults,
		Timeout:       20 * time.Second,
		MaxFetchLines: 2000,
		MaxFetchBytes: 50 << 10,
	}
}

// withDefaults fills the zero fields of a partial configuration.
func (c Config) withDefaults() Config {
	defaults := DefaultConfig()

	if c.Provider == "" {
		c.Provider = defaults.Provider
	}
	if c.MaxResults <= 0 {
		c.MaxResults = defaults.MaxResults
	}
	if c.Timeout <= 0 {
		c.Timeout = defaults.Timeout
	}
	if c.MaxFetchLines <= 0 {
		c.MaxFetchLines = defaults.MaxFetchLines
	}
	if c.MaxFetchBytes <= 0 {
		c.MaxFetchBytes = defaults.MaxFetchBytes
	}

	return c
}
