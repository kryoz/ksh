package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestLoadReasoningEffort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		global  string
		project string
		want    string
		wantErr bool
	}{
		{name: "nothing set asks for no effort"},
		{name: "the global value is read", global: `{"reasoningEffort":"high"}`, want: "high"},
		{name: "the project value wins", global: `{"reasoningEffort":"high"}`,
			project: `{"reasoningEffort":"low"}`, want: "low"},
		{name: "an empty project value keeps the global one", global: `{"reasoningEffort":"high"}`,
			project: `{"reasoningEffort":"  "}`, want: "high"},
		{name: "a broken file is reported", project: `{"reasoningEffort": `, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			global, project := filepath.Join(dir, "global.json"), filepath.Join(dir, "project.json")
			if tc.global != "" {
				write(t, dir, "global.json", tc.global)
			}
			if tc.project != "" {
				write(t, dir, "project.json", tc.project)
			}

			got, err := config.LoadReasoningEffort(global, project)
			if tc.wantErr {
				if err == nil {
					t.Fatal("LoadReasoningEffort() error = nil, want a parse failure")
				}

				return
			}
			if err != nil {
				t.Fatalf("LoadReasoningEffort() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("LoadReasoningEffort() = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestCatalogEffort pins the model catalog side of the reasoning effort: a known
// effort reaches the model, an unknown one stops the catalog from loading.
func TestCatalogEffort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		entry   string
		want    string
		wantErr bool
	}{
		{name: "a known effort is read", entry: `{"id":"m","provider":"fake","reasoningEffort":"high"}`, want: "high"},
		{name: "no key asks for no effort", entry: `{"id":"m","provider":"fake"}`},
		{name: "an unknown effort is refused",
			entry: `{"id":"m","provider":"fake","reasoningEffort":"ultra"}`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "models.json")
			write(t, dir, "models.json", `{"models":[`+tc.entry+`]}`)

			catalog, err := config.LoadCatalog(path)
			if tc.wantErr {
				if err == nil {
					t.Fatal("LoadCatalog() error = nil, want a refusal")
				}
				if !strings.Contains(err.Error(), "reasoningEffort") {
					t.Fatalf("the error does not name the key: %v", err)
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
			if model.ReasoningEffort != tc.want {
				t.Fatalf("ReasoningEffort = %q, want %q", model.ReasoningEffort, tc.want)
			}
		})
	}
}

func TestWriteReasoningEffort(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		before  string
		effort  string
		want    string
		gone    bool
		wantErr bool
	}{
		{name: "a missing file is created", effort: "high", want: `"reasoningEffort": "high"`},
		{name: "the key joins a file that has other keys",
			before: `{"primaryProjectLang":"go"}`, effort: "low", want: `"primaryProjectLang": "go"`},
		{name: "the key replaces the value it finds",
			before: `{"reasoningEffort":"high"}`, effort: "low", want: `"reasoningEffort": "low"`},
		{name: "an empty effort removes the key and keeps the rest",
			before: `{"reasoningEffort":"high","primaryProjectLang":"go"}`, effort: "",
			want: `"primaryProjectLang": "go"`, gone: true},
		{name: "a name the harness does not know is refused", effort: "ultra", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if tc.before != "" {
				write(t, dir, "config.json", tc.before)
			}

			err := config.WriteReasoningEffort(path, tc.effort)
			if tc.wantErr {
				if err == nil {
					t.Fatal("WriteReasoningEffort() error = nil, want a refusal")
				}

				return
			}
			if err != nil {
				t.Fatalf("WriteReasoningEffort() error = %v", err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			if !strings.Contains(string(data), tc.want) {
				t.Fatalf("the file is %s, want it to carry %s", data, tc.want)
			}
			if tc.gone && strings.Contains(string(data), config.ReasoningEffortKey) {
				t.Fatalf("the effort key is still in %s", data)
			}
			var keys map[string]json.RawMessage
			if err := json.Unmarshal(data, &keys); err != nil {
				t.Fatalf("the file is not JSON: %v", err)
			}
			_, has := keys[config.ReasoningEffortKey]
			if has == tc.gone {
				t.Fatalf("the effort key is present = %v, want %v: %s", has, !tc.gone, data)
			}
		})
	}
}
