package config_test

import (
	"fmt"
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
		{"id":"qwen-flash","provider":"qwen","baseURL":"https://example.test/v1","apiKey":"$KSH_TEST_KEY","contextWindow":262144,"maxOutput":4096},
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

func TestLoadCatalogModelName(t *testing.T) {
	tests := []struct {
		name     string
		entry    string
		wantID   string
		wantDisp string
	}{
		{name: "name shown when set", entry: `{"id":"gpt","provider":"openai","name":"ChatGPT"}`,
			wantID: "gpt", wantDisp: "ChatGPT"},
		{name: "id shown when name is empty", entry: `{"id":"gpt","provider":"openai"}`,
			wantID: "gpt", wantDisp: "gpt"},
		{name: "name of only whitespace is treated as absent", entry: `{"id":"gpt","provider":"openai","name":"   "}`,
			wantID: "gpt", wantDisp: "gpt"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			write(t, dir, "models.json", `{"models":[`+test.entry+`]}`)

			catalog, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
			if err != nil {
				t.Fatalf("LoadCatalog() error = %v", err)
			}
			model, ok := catalog.Get(test.wantID)
			if !ok {
				t.Fatalf("Get(%q) not found", test.wantID)
			}
			if got := model.Display(); got != test.wantDisp {
				t.Fatalf("Display() = %q, want %q", got, test.wantDisp)
			}
		})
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

// TestLoadCatalogKeyCommand pins the "!command" key source: the trimmed stdout
// of the command is the key, and a command that fails stops the catalog instead
// of leaving a model with an empty key that fails every request with a 401.
func TestLoadCatalogKeyCommand(t *testing.T) {
	tests := []struct {
		name     string
		apiKey   string
		want     string
		errHas   string
		errHides string
	}{
		{name: "the trimmed stdout of the command is the key",
			apiKey: "!printf 'key-from-command\\n'", want: "key-from-command"},
		{name: "an empty command is refused",
			apiKey: "!   ", errHas: "names no command"},
		{name: "a command that fails stops the catalog and keeps its output out of the error",
			apiKey: "!printf 'secret-key\\n' >&2; exit 3", errHas: "deepseek-flash", errHides: "secret-key"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			write(t, dir, "models.json",
				`{"models":[{"id":"deepseek-flash","provider":"deepseek","baseURL":"https://api.example.test","apiKey":`+
					fmt.Sprintf("%q", test.apiKey)+`} ]}`)

			catalog, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
			if test.errHas != "" {
				if err == nil {
					t.Fatal("LoadCatalog() error = nil, want a refusal")
				}
				if !strings.Contains(err.Error(), test.errHas) {
					t.Fatalf("LoadCatalog() error = %v, want it to name %q", err, test.errHas)
				}
				if test.errHides != "" && strings.Contains(err.Error(), test.errHides) {
					t.Fatalf("LoadCatalog() error = %v, want it to hide %q", err, test.errHides)
				}
				return
			}

			if err != nil {
				t.Fatalf("LoadCatalog() error = %v", err)
			}
			model, ok := catalog.Get("deepseek-flash")
			if !ok {
				t.Fatal("Get(deepseek-flash) not found")
			}
			if model.APIKey != test.want {
				t.Fatalf("APIKey = %q, want %q", model.APIKey, test.want)
			}
		})
	}
}

// TestLoadCatalogThinkingFormat pins the dialect key: it reaches the model, so
// the wire carries the shape the endpoint reads.
func TestLoadCatalogThinkingFormat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write(t, dir, "models.json", `{"models":[
		{"id":"glm-5.4","provider":"zai","baseURL":"https://api.z.ai/api/coding/paas/v4","thinkingFormat":"zai"}
	]}`)

	catalog, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
	if err != nil {
		t.Fatalf("LoadCatalog() error = %v", err)
	}
	model, ok := catalog.Get("glm-5.4")
	if !ok {
		t.Fatal("Get(glm-5.4) not found")
	}
	if model.ThinkingFormat != "zai" {
		t.Fatalf("ThinkingFormat = %q, want %q", model.ThinkingFormat, "zai")
	}
}

// TestLoadCatalogReasoning pins the reasoning switch: true and false reach the
// model as an explicit tri-state, absence leaves it unset for older catalogs,
// and a non-boolean value is refused where the entry was written.
func TestLoadCatalogReasoning(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		field   string
		want    *bool
		wantErr bool
	}{
		{name: "absent leaves reasoning unset", field: ""},
		{name: "true enables", field: `,"reasoning":true`, want: boolPtr(true)},
		{name: "false disables", field: `,"reasoning":false`, want: boolPtr(false)},
		{name: "non-boolean is refused", field: `,"reasoning":"yes"`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			write(t, dir, "models.json", `{"models":[{"id":"m","provider":"openai-compatible","baseURL":"https://example.test/v1"`+tc.field+`}]}`)

			catalog, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
			if tc.wantErr {
				if err == nil {
					t.Fatal("LoadCatalog() error = nil, want a refusal")
				}
				if !strings.Contains(err.Error(), "reasoning") {
					t.Fatalf("LoadCatalog() error = %v, want it to name reasoning", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadCatalog() error = %v", err)
			}
			model, ok := catalog.Get("m")
			if !ok {
				t.Fatal("Get(m) not found")
			}
			if (model.Reasoning == nil) != (tc.want == nil) ||
				(model.Reasoning != nil && *model.Reasoning != *tc.want) {
				t.Fatalf("Reasoning = %v, want %v", model.Reasoning, tc.want)
			}
		})
	}
}

// TestLoadCatalogRefusesUnknownThinkingFormat pins the refusal: a dialect the
// harness does not know sends no dialect field at all, and the model would then
// think at the endpoint's own default without anyone asking for it.
func TestLoadCatalogRefusesUnknownThinkingFormat(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write(t, dir, "models.json", `{"models":[
		{"id":"glm-5.4","provider":"zai","thinkingFormat":"zai-ish"}
	]}`)

	_, err := config.LoadCatalog(filepath.Join(dir, "models.json"))
	if err == nil {
		t.Fatal("LoadCatalog() error = nil, want the unknown dialect refused")
	}
	if !strings.Contains(err.Error(), "thinkingFormat") {
		t.Fatalf("LoadCatalog() error = %v, want it to name the key", err)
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

func boolPtr(v bool) *bool { return &v }
