package config_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/web"
)

func TestLoadWebMergesLayersAndEnv(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	project := t.TempDir()
	t.Setenv("KSH_TEST_TOKEN", "bearer-from-env")

	write(t, global, "config.json", `{"web":{"maxResults":3,"timeoutMs":5000,
		"baseURL":"http://search.global"}}`)
	write(t, project, "config.json", `{"web":{"maxResults":7,"apiKey":"$KSH_TEST_TOKEN",
		"maxFetchLines":100,"maxFetchBytes":4096}}`)

	loaded, err := config.LoadWeb(
		filepath.Join(global, "config.json"),
		filepath.Join(project, "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadWeb() error = %v", err)
	}
	if !loaded.Enabled {
		t.Fatal("Enabled = false, want the default kept")
	}
	if loaded.Provider != web.ProviderSearxng {
		t.Fatalf("Provider = %q, want the built-in default", loaded.Provider)
	}
	if loaded.MaxResults != 7 {
		t.Fatalf("MaxResults = %d, want the project value", loaded.MaxResults)
	}
	if loaded.BaseURL != "http://search.global" {
		t.Fatalf("BaseURL = %q, want the global value kept", loaded.BaseURL)
	}
	if loaded.APIKey != "bearer-from-env" {
		t.Fatalf("APIKey = %q, want the expanded environment reference", loaded.APIKey)
	}
	if loaded.Timeout != 5*time.Second {
		t.Fatalf("Timeout = %v, want the global bound", loaded.Timeout)
	}
	if loaded.MaxFetchLines != 100 || loaded.MaxFetchBytes != 4096 {
		t.Fatalf("fetch bounds = %+v, want the project values", loaded)
	}
}

func TestLoadWebEnvironmentWins(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"web":{"baseURL":"http://from-file"}}`)
	t.Setenv(web.EnvSearxngURL, "http://from-env")
	t.Setenv(web.EnvSearxngKey, "env-key")

	loaded, err := config.LoadWeb(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadWeb() error = %v", err)
	}
	if loaded.BaseURL != "http://from-env" {
		t.Fatalf("BaseURL = %q, want the environment override", loaded.BaseURL)
	}
	if loaded.APIKey != "env-key" {
		t.Fatalf("APIKey = %q, want the environment override", loaded.APIKey)
	}
}

func TestLoadWebDisabledByProject(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"web":{"enabled":false}}`)

	loaded, err := config.LoadWeb(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadWeb() error = %v", err)
	}
	if loaded.Enabled {
		t.Fatal("Enabled = true, want the feature switched off")
	}
}

func TestLoadWebAbsentEverywhere(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	loaded, err := config.LoadWeb(filepath.Join(t.TempDir(), "missing.json"))
	if err != nil {
		t.Fatalf("LoadWeb() error = %v", err)
	}
	if !loaded.Enabled || loaded.Provider != web.ProviderSearxng || loaded.MaxResults != web.DefaultMaxResults {
		t.Fatalf("LoadWeb() = %+v, want the built-in defaults", loaded)
	}
	if loaded.BaseURL != "" {
		t.Fatalf("BaseURL = %q, want no backend configured out of the box", loaded.BaseURL)
	}
}
