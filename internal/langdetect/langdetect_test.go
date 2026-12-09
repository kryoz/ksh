package langdetect_test

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/langdetect"
)

// writeTree lays out a project: name to content, with directories created on
// the way.
func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()

	root := t.TempDir()
	for path, content := range files {
		full := filepath.Join(root, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s) error = %v", path, err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatalf("WriteFile(%s) error = %v", path, err)
		}
	}

	return root
}

func TestDetect(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		files       map[string]string
		want        string
		wantRank    []string
		wantSources int
	}{
		{
			name:  "the language with the most bytes wins",
			files: map[string]string{"main.go": strings.Repeat("x", 2000), "run.sh": "echo hi"},
			want:  "go",
			wantRank: []string{
				"go 1 files",
				"shell 1 files",
			},
			wantSources: 2,
		},
		{
			name: "dependency directories are out of scope",
			files: map[string]string{
				"main.go":                    strings.Repeat("x", 200),
				"node_modules/pkg/big.js":    strings.Repeat("y", 5000),
				"vendor/github.com/x/big.py": strings.Repeat("y", 5000),
			},
			want:     "go",
			wantRank: []string{"go 1 files"},
		},
		{
			name: "hidden directories are out of scope",
			files: map[string]string{
				".venv/lib/big.py": strings.Repeat("y", 5000),
				"index.php":        strings.Repeat("x", 200),
			},
			want:     "php",
			wantRank: []string{"php 1 files"},
		},
		{
			name:  "a repository without source has no language",
			files: map[string]string{"README.md": "docs", "LICENSE": "mit"},
			want:  "",
		},
		{
			name: "build and deployment files are not source",
			files: map[string]string{
				"Makefile":      "all:\n",
				"Dockerfile":    "FROM alpine\n",
				"ci/deploy.yml": "jobs: []\n",
			},
			want: "",
		},
		{
			name:     "a generated bundle over the bound is skipped",
			files:    map[string]string{"dist-free/app.min.ts": strings.Repeat("y", 1<<20+1), "main.go": "package main"},
			want:     "go",
			wantRank: []string{"go 1 files"},
		},
		{
			name:     "extensions match case-insensitively",
			files:    map[string]string{"Main.GO": strings.Repeat("x", 50), "notes.txt": "text"},
			want:     "go",
			wantRank: []string{"go 1 files"},
		},
		{
			name: "kotlin and java are separate languages",
			files: map[string]string{
				"app/Main.kt":  strings.Repeat("x", 100),
				"app/Old.java": strings.Repeat("x", 300),
			},
			want:     "java",
			wantRank: []string{"java 1 files", "kotlin 1 files"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			root := writeTree(t, tc.files)
			report, err := langdetect.Detect(context.Background(), root)
			if err != nil {
				t.Fatalf("Detect() error = %v", err)
			}
			if report.Language != tc.want {
				t.Fatalf("Detect() language = %q, want %q (ranking %+v)", report.Language, tc.want, report.Ranking)
			}
			if tc.wantSources != 0 && report.Sources != tc.wantSources {
				t.Fatalf("Detect() sources = %d, want %d", report.Sources, tc.wantSources)
			}

			got := make([]string, 0, len(report.Ranking))
			for _, language := range report.Ranking {
				got = append(got, language.Name+" "+strconv.Itoa(language.Files)+" files")
			}
			if strings.Join(got, ", ") != strings.Join(tc.wantRank, ", ") {
				t.Fatalf("Detect() ranking = %v, want %v", got, tc.wantRank)
			}
		})
	}
}

func TestDetectSharesRanking(t *testing.T) {
	t.Parallel()

	root := writeTree(t, map[string]string{
		"main.go": strings.Repeat("x", 750),
		"tool.py": strings.Repeat("x", 250),
	})

	report, err := langdetect.Detect(context.Background(), root)
	if err != nil {
		t.Fatalf("Detect() error = %v", err)
	}
	if len(report.Ranking) != 2 {
		t.Fatalf("ranking = %+v, want two languages", report.Ranking)
	}
	if got := report.Ranking[0].Share; got < 0.74 || got > 0.76 {
		t.Fatalf("top share = %v, want 0.75", got)
	}
	if report.Ranking[1].Name != "python" {
		t.Fatalf("second language = %q, want python", report.Ranking[1].Name)
	}
}

func TestDetectRejectsCancelledContext(t *testing.T) {
	t.Parallel()

	root := writeTree(t, map[string]string{"main.go": "package main"})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := langdetect.Detect(ctx, root); err == nil {
		t.Fatal("Detect() error = nil, want the cancellation reported")
	}
}
