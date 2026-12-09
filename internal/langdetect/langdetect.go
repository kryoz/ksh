// Package langdetect determines the primary programming language of a project
// from the source files it holds. The count is by bytes, not by files: one
// generated bundle must not outvote the code of the project.
package langdetect

import (
	"context"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"
)

// Bounds of one scan. A repository larger than these is ranked on what the
// scan reached, and the report says so.
const (
	maxFiles      = 20000
	maxDepth      = 12
	maxFileBytes  = 1 << 20
	maxRankedLang = 8
)

// skipDirs are directories whose files are not the code of the project:
// dependencies, build output, caches. Hidden directories are skipped by rule,
// which covers .git, .venv, .idea and the harness's own .ksh.
var skipDirs = map[string]bool{
	"node_modules": true, "vendor": true, "dist": true, "build": true,
	"target": true, "out": true, "bin": true, "obj": true, "deps": true,
	"coverage": true, "__pycache__": true, ".gradle": true, "Pods": true,
	"generated": true,
}

// extensions maps a file extension to the language it is written in.
var extensions = map[string]string{
	".go": "go", ".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp",
	".hpp": "cpp", ".hh": "cpp", ".hxx": "cpp", ".m": "objc", ".mm": "objc",
	".py": "python", ".pyi": "python", ".php": "php", ".java": "java",
	".kt": "kotlin", ".kts": "kotlin", ".js": "javascript", ".jsx": "javascript",
	".mjs": "javascript", ".cjs": "javascript", ".ts": "typescript", ".tsx": "typescript",
	".rs": "rust", ".rb": "ruby", ".cs": "csharp", ".swift": "swift",
	".lua": "lua", ".scala": "scala", ".pl": "perl", ".pm": "perl",
	".ex": "elixir", ".exs": "elixir", ".hs": "haskell", ".dart": "dart",
	".sql": "sql", ".html": "html", ".css": "css", ".scss": "css", ".sass": "css",
	".vue": "vue", ".svelte": "svelte", ".r": "r", ".jl": "julia",
	".sh": "shell", ".bash": "shell", ".zsh": "shell", ".fish": "shell",
	".ps1": "shell", ".bat": "shell",
}

// Language is one language of a ranking, with what the scan counted for it.
type Language struct {
	Name  string  `json:"name"`
	Files int     `json:"files"`
	Bytes int64   `json:"bytes"`
	Share float64 `json:"share"`
}

// Report is the outcome of one scan. An empty Language means the scan found no
// source files it recognizes.
type Report struct {
	Language  string     `json:"language"`
	Sources   int        `json:"sources"`
	Scanned   int        `json:"scanned"`
	Skipped   int        `json:"skipped"`
	Truncated bool       `json:"truncated"`
	Ranking   []Language `json:"ranking"`
}

// counts accumulates one language during the walk.
type counts struct {
	files int
	bytes int64
}

// Detect walks root and returns the language that owns the most source bytes.
func Detect(ctx context.Context, root string) (Report, error) {
	totals := map[string]*counts{}
	scanned, skipped, truncated := 0, 0, false

	rootDepth := strings.Count(filepath.Clean(root), string(filepath.Separator))
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return ctxErr
		}
		if err != nil {
			return err
		}
		if path != root && skipPath(path, entry, rootDepth) {
			skipped++
			if entry.IsDir() {
				return fs.SkipDir
			}

			return nil
		}
		if entry.IsDir() {
			return nil
		}
		if scanned >= maxFiles {
			truncated = true

			return filepath.SkipAll
		}

		info, statErr := entry.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			skipped++

			return nil
		}
		language := languageOf(entry.Name())
		if language == "" {
			return nil
		}
		if info.Size() > maxFileBytes {
			skipped++

			return nil
		}

		total := totals[language]
		if total == nil {
			total = &counts{}
			totals[language] = total
		}
		total.files++
		total.bytes += info.Size()
		scanned++

		return nil
	})
	if err != nil {
		return Report{}, fmt.Errorf("scanning %s for source files: %w", root, err)
	}

	return rank(totals, scanned, skipped, truncated), nil
}

// skipPath reports whether a path is out of scope: a hidden or dependency
// directory, or a file below the depth bound.
func skipPath(path string, entry fs.DirEntry, rootDepth int) bool {
	name := entry.Name()
	if entry.IsDir() {
		depth := strings.Count(filepath.Clean(path), string(filepath.Separator)) - rootDepth

		return depth >= maxDepth || name[0] == '.' || skipDirs[name]
	}

	return name[0] == '.'
}

// languageOf names the language of a file, "" for a file that is not source.
func languageOf(name string) string {
	extension := strings.ToLower(filepath.Ext(strings.ToLower(name)))
	if extension == "" {
		return ""
	}

	return extensions[extension]
}

// rank turns the totals into a report: the biggest owner of source bytes first.
func rank(totals map[string]*counts, scanned, skipped int, truncated bool) Report {
	var total int64
	for _, count := range totals {
		total += count.bytes
	}

	ranking := make([]Language, 0, len(totals))
	for name, count := range totals {
		share := 0.0
		if total > 0 {
			share = float64(count.bytes) / float64(total)
		}
		ranking = append(ranking, Language{Name: name, Files: count.files, Bytes: count.bytes, Share: share})
	}
	sort.Slice(ranking, func(i, j int) bool {
		if ranking[i].Bytes != ranking[j].Bytes {
			return ranking[i].Bytes > ranking[j].Bytes
		}

		return ranking[i].Name < ranking[j].Name
	})
	if len(ranking) > maxRankedLang {
		ranking = ranking[:maxRankedLang]
	}

	report := Report{Scanned: scanned, Skipped: skipped, Truncated: truncated, Ranking: ranking}
	if len(ranking) > 0 {
		report.Language = ranking[0].Name
	}
	for _, count := range totals {
		report.Sources += count.files
	}

	return report
}
