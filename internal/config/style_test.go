package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestLoadPromptStyle(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		global  string
		project string
		want    string
		wantErr bool
	}{
		{name: "nothing set is the restrained default"},
		{name: "the global value is read", global: `{"promptStyle":"creative"}`, want: "creative"},
		{name: "the project value wins", global: `{"promptStyle":"creative"}`,
			project: `{"promptStyle":"restrained"}`, want: "restrained"},
		{name: "an unknown value degrades to the default", project: `{"promptStyle":"bold"}`},
		{name: "an empty project value keeps the global one", global: `{"promptStyle":"creative"}`,
			project: `{"promptStyle":"  "}`, want: "creative"},
		{name: "a broken file is reported", project: `{"promptStyle": `, wantErr: true},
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

			got, err := config.LoadPromptStyle(global, project)
			if tc.wantErr {
				if err == nil {
					t.Fatal("LoadPromptStyle() error = nil, want a parse failure")
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadPromptStyle() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("LoadPromptStyle() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWritePromptStyle(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		before  string
		style   string
		want    string
		gone    bool
		wantErr bool
	}{
		{name: "creative is stored", before: `{"primaryProjectLang":"go"}`, style: "creative",
			want: `"promptStyle": "creative"`},
		{name: "restrained removes the key", before: `{"promptStyle":"creative"}`, style: "restrained", gone: true},
		{name: "an empty style removes the key", before: `{"promptStyle":"creative"}`, style: "", gone: true},
		{name: "other keys survive", before: `{"reasoningEffort":"high"}`, style: "creative",
			want: `"reasoningEffort": "high"`},
		{name: "an unknown style is refused", style: "bold", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if tc.before != "" {
				if err := os.WriteFile(path, []byte(tc.before), 0o600); err != nil {
					t.Fatalf("WriteFile() error = %v", err)
				}
			}

			err := config.WritePromptStyle(path, tc.style)
			if tc.wantErr {
				if err == nil {
					t.Fatal("WritePromptStyle() error = nil, want a refusal")
				}
				return
			}
			if err != nil {
				t.Fatalf("WritePromptStyle() error = %v", err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			if tc.gone && strings.Contains(string(data), `"promptStyle"`) {
				t.Fatalf("config = %s, want the promptStyle key removed", data)
			}
			if tc.want != "" && !strings.Contains(string(data), tc.want) {
				t.Fatalf("config = %s, want it to carry %q", data, tc.want)
			}
		})
	}
}
