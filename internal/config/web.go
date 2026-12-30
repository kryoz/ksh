package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/web"
)

// WebFile is the on-disk shape of the web section of config.json. Durations are
// milliseconds, matching the other sections.
type WebFile struct {
	Enabled       *bool  `json:"enabled"`
	Provider      string `json:"provider"`
	BaseURL       string `json:"baseURL"`
	APIKey        string `json:"apiKey"`
	MaxResults    int    `json:"maxResults"`
	TimeoutMs     int    `json:"timeoutMs"`
	MaxFetchLines int    `json:"maxFetchLines"`
	MaxFetchBytes int    `json:"maxFetchBytes"`
}

// WebSection is the shape of a config file, narrowed to the web section.
type WebSection struct {
	Web WebFile `json:"web"`
}

// LoadWebSection reads the section of one config file.
func LoadWebSection(path string) (WebFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return WebFile{}, nil
	}
	if err != nil {
		return WebFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section WebSection
	if err := json.Unmarshal(data, &section); err != nil {
		return WebFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Web, nil
}

// LoadWeb merges the web sections of the config files in order, over the
// built-in defaults, then applies the environment overrides. An environment
// variable wins over the files so an operator can pin a backend without editing
// configuration.
func LoadWeb(paths ...string) (web.Config, error) {
	merged := web.DefaultConfig()

	for _, path := range paths {
		file, err := LoadWebSection(path)
		if err != nil {
			return merged, err
		}

		merged = mergeWeb(merged, file)
	}

	return applyWebEnv(merged), nil
}

// mergeWeb applies one file's section over the configuration built so far.
func mergeWeb(into web.Config, file WebFile) web.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Provider != "" {
		into.Provider = file.Provider
	}
	if file.BaseURL != "" {
		into.BaseURL = expandConfigValue(file.BaseURL)
	}
	if file.APIKey != "" {
		into.APIKey = expandConfigValue(file.APIKey)
	}
	if file.MaxResults > 0 {
		into.MaxResults = file.MaxResults
	}
	if file.TimeoutMs > 0 {
		into.Timeout = duration(file.TimeoutMs, into.Timeout)
	}
	if file.MaxFetchLines > 0 {
		into.MaxFetchLines = file.MaxFetchLines
	}
	if file.MaxFetchBytes > 0 {
		into.MaxFetchBytes = file.MaxFetchBytes
	}

	return into
}

// applyWebEnv overlays the documented environment overrides.
func applyWebEnv(into web.Config) web.Config {
	if provider := strings.TrimSpace(os.Getenv(web.EnvProvider)); provider != "" {
		into.Provider = provider
	}
	if base := strings.TrimSpace(os.Getenv(web.EnvSearxngURL)); base != "" {
		into.BaseURL = base
	}
	if key := strings.TrimSpace(os.Getenv(web.EnvSearxngKey)); key != "" {
		into.APIKey = key
	}

	return into
}
