package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func write(t *testing.T, dir, name, content string) {
	t.Helper()

	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

func TestLoadCatalog(t *testing.T) {
	// t.Setenv forbids t.Parallel.

	dir := t.TempDir()
	t.Setenv("KSH_TEST_KEY", "secret-from-env")

	write(t, dir, "models-global.json", `{"default":"qwen-flash","models":[
		{"id":"qwen-flash","provider":"qwen","baseURL":"https://example.test/v1","apiKey":"$KSH_TEST_KEY","contextWindow":262144,"maxOutput":4096,"cacheFormat":"qwen"},
		{"id":"local","provider":"llama.cpp","baseURL":"http://127.0.0.1:8080/v1","contextWindow":8192}
	]}`)
	write(t, dir, "models-project.json", `{"models":[
		{"id":"qwen-flash","provider":"qwen","baseURL":"https://override.test/v1","apiKeyEnv":"KSH_TEST_KEY","contextWindow":131072,"isDefault":true}
	]}`)

	catalog, err := config.LoadCatalog(
		filepath.Join(dir, "models-global.json"),
		filepath.Join(dir, "models-project.json"),
	)
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}

	model, ok := catalog.Get("qwen-flash")
	if !ok {
		t.Fatal("Get(qwen-flash) not found")
	}
	if model.BaseURL != "https://override.test/v1" || model.ContextWindow != 131072 {
		t.Fatalf("project override not applied: %+v", model)
	}
	if model.APIKey != "secret-from-env" {
		t.Fatalf("APIKey = %q, want the expanded environment value", model.APIKey)
	}

	local, ok := catalog.Get("local")
	if !ok {
		t.Fatal("Get(local) not found")
	}
	if local.APIKey != "" {
		t.Fatalf("APIKey = %q, want empty", local.APIKey)
	}

	if got := catalog.DefaultID(); got != "qwen-flash" {
		t.Fatalf("DefaultID() = %q", got)
	}
	if len(catalog.List()) != 2 {
		t.Fatalf("List() = %d models, want 2", len(catalog.List()))
	}
}

func TestLoadCatalogRefusesUnknownKey(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	// The leading space in the key is the bug: the field reads as empty and
	// the request later fails with an empty endpoint.
	write(t, dir, "models.json", `{"models":[{"id":"m","provider":"qwen"," baseURL":"http://ai:8000/v1"}]}`)

	_, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
	if err == nil {
		t.Fatal("LoadCatalog() error = nil, want the misspelled key refused")
	}
	if !strings.Contains(err.Error(), "baseURL") {
		t.Fatalf("LoadCatalog() error = %v, want it to name the known key", err)
	}
}

func TestLoadCatalogRefusesUnknownDefault(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write(t, dir, "models.json", `{"default":"qwen-flash","models":[{"id":"qwen-flash-next","provider":"qwen","baseURL":"http://ai:8000/v1"}]}`)

	_, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
	if err == nil {
		t.Fatal("LoadCatalog() error = nil, want the unknown default refused")
	}
	if !strings.Contains(err.Error(), "qwen-flash") {
		t.Fatalf("LoadCatalog() error = %v, want it to name the default id", err)
	}
}

func TestLoadCatalogMissingFiles(t *testing.T) {
	t.Parallel()

	catalog, err := config.LoadCatalog(filepath.Join(t.TempDir(), "absent.json"))
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}
	if _, ok := catalog.Default(); ok {
		t.Fatal("Default() found in an empty catalog")
	}
}

func TestLoadCatalogRejectsBrokenJSON(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write(t, dir, "models.json", "{not json")

	if _, err := config.LoadCatalog(filepath.Join(dir, "models.json")); err == nil {
		t.Fatal("LoadCatalog() expected error for broken JSON")
	}
}

// TestWriteDefaultModel pins the default key of a catalog file: the write replaces
// that one key, keeps the model entries and every other key of the file, and the
// result loads back as the default the command stored.
func TestWriteDefaultModel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		file  string
		id    string
		want  string
		keep  string
		fails bool
	}{
		{name: "the default replaces the old one",
			file: `{"default":"old","models":[{"id":"old","provider":"qwen"},{"id":"new","provider":"qwen"}]}`,
			id:   "new", want: "new", keep: `"models"`},
		{name: "a file without a default gains one",
			file: `{"models":[{"id":"only","provider":"qwen"}]}`,
			id:   "only", want: "only", keep: `"models"`},
		{name: "an empty id is refused",
			file:  `{"models":[{"id":"only","provider":"qwen"}]}`,
			id:    "  ",
			fails: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "models.json")
			if test.file != "" {
				write(t, dir, "models.json", test.file)
			}

			err := config.WriteDefaultModel(path, test.id)
			if test.fails {
				if err == nil {
					t.Fatal("WriteDefaultModel() error = nil, want a refusal")
				}
				return
			}
			if err != nil {
				t.Fatalf("WriteDefaultModel() error = %v", err)
			}

			catalog, err := config.LoadCatalog(path)
			if err != nil {
				t.Fatalf("LoadCatalog() error = %v", err)
			}
			if got := catalog.DefaultID(); got != test.want {
				t.Fatalf("DefaultID() = %q, want %q", got, test.want)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			if test.keep != "" && !strings.Contains(string(data), test.keep) {
				t.Fatalf("the file is %s, want it to keep %s", data, test.keep)
			}
		})
	}
}
