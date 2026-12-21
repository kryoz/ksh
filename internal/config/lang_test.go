package config_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestLoadPrimaryLang(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		global  string
		project string
		absent  bool
		want    string
		wantErr bool
	}{
		{name: "nothing set names no language"},
		{name: "the global value is read", global: `{"primaryProjectLang":"go"}`, want: "go"},
		{name: "the project value wins", global: `{"primaryProjectLang":"go"}`,
			project: `{"primaryProjectLang":"php"}`, want: "php"},
		{name: "an empty project value keeps the global one", global: `{"primaryProjectLang":"go"}`,
			project: `{"primaryProjectLang":"  "}`, want: "go"},
		{name: "a missing file is skipped", global: `{"primaryProjectLang":"c"}`, absent: true, want: "c"},
		{name: "a broken file is reported", project: `{"primaryProjectLang": `, wantErr: true},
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
			paths := []string{global, project}
			if tc.absent {
				paths = append(paths, filepath.Join(dir, "missing.json"))
			}

			got, err := config.LoadPrimaryLang(paths...)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("LoadPrimaryLang() error = nil, want a parse failure")
				}

				return
			}
			if err != nil {
				t.Fatalf("LoadPrimaryLang() error = %v", err)
			}
			if got != tc.want {
				t.Fatalf("LoadPrimaryLang() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWritePrimaryLang(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		existing string
		language string
		gone     bool
		wantErr  bool
	}{
		{name: "a new file is created", language: "go"},
		{name: "an existing file keeps its other keys",
			existing: `{"editor":{"command":"nano"},"rtk":{"enabled":false}}`, language: "php"},
		{name: "an existing key is replaced", existing: `{"primaryProjectLang":"go"}`, language: "c"},
		{name: "an empty name removes the key and keeps the rest",
			existing: `{"primaryProjectLang":"go","editor":{"command":"nano"}}`, language: "", gone: true},
		{name: "a name with a path is refused", language: "../etc/passwd", wantErr: true},
		{name: "a name with a space is refused", language: "go 1.27", wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			path := filepath.Join(dir, "config.json")
			if tc.existing != "" {
				write(t, dir, "config.json", tc.existing)
			}

			err := config.WritePrimaryLang(path, tc.language)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("WritePrimaryLang() error = nil, want a refusal")
				}

				return
			}
			if err != nil {
				t.Fatalf("WritePrimaryLang() error = %v", err)
			}

			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("ReadFile() error = %v", err)
			}
			var fields map[string]any
			if err := json.Unmarshal(data, &fields); err != nil {
				t.Fatalf("the written file is not JSON: %v", err)
			}
			if value, has := fields[config.PrimaryLangKey]; tc.gone {
				if has {
					t.Fatalf("%s = %v, want the key removed: %s", config.PrimaryLangKey, value, data)
				}
			} else if !has || value != tc.language {
				t.Fatalf("%s = %v, want %q", config.PrimaryLangKey, value, tc.language)
			}
			for _, key := range []string{"editor", "rtk"} {
				if tc.existing != "" && strings.Contains(tc.existing, key) && fields[key] == nil {
					t.Fatalf("key %q was lost by the write: %s", key, data)
				}
			}
		})
	}
}

// TestWritePrimaryLangKeepsTheFileOnAFailure pins the atomic write: a refused
// language name leaves the config file exactly as it was.
func TestWritePrimaryLangKeepsTheFileOnAFailure(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	write(t, dir, "config.json", `{"editor":{"command":"nano"}}`)
	path := filepath.Join(dir, "config.json")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if err := config.WritePrimaryLang(path, "go; rm -rf /"); err == nil {
		t.Fatal("WritePrimaryLang() error = nil, want a refusal")
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(before) != string(after) {
		t.Fatalf("the file changed on a refused write:\n%s", after)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir() error = %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("the directory holds %d files, want only config.json", len(entries))
	}
}
