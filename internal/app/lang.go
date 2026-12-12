package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/langdetect"
	"github.com/kryoz/ksh/internal/prompt"
)

// DetectLang answers the /detect-lang command: it scans the project for source
// files, stores the language that owns the most of them in the project config,
// and reports the evidence. The report is pre-rendered text, so every client
// shows the same lines without knowing the shape of a scan.
func (a *App) DetectLang(ctx context.Context) (json.RawMessage, error) {
	proj := a.current()
	report, err := langdetect.Detect(ctx, proj.root)
	if err != nil {
		return nil, err
	}
	if report.Language == "" {
		return nil, fmt.Errorf("no source files of a known language under %s", proj.root)
	}

	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WritePrimaryLang(path, report.Language); err != nil {
		return nil, err
	}
	_, profiled := prompt.LangPrompt(report.Language)

	raw, err := json.Marshal(map[string]any{
		"language": report.Language,
		"config":   path,
		"profile":  profiled,
		"text":     renderLangReport(report, path, profiled),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the language report: %w", err)
	}

	return raw, nil
}

// renderLangReport turns a scan into the lines the client prints.
func renderLangReport(report langdetect.Report, configPath string, profiled bool) string {
	var out strings.Builder
	out.WriteString("primary language: " + report.Language)
	if len(report.Ranking) > 0 {
		fmt.Fprintf(&out, " (%.1f%% of the source bytes)", report.Ranking[0].Share*100)
	}
	fmt.Fprintf(&out, "\n%d source files scanned, %d skipped", report.Sources, report.Skipped)
	if report.Truncated {
		out.WriteString(" (the scan hit its bound: ranked on what it reached)")
	}
	out.WriteString("\n")

	for _, language := range report.Ranking {
		fmt.Fprintf(&out, "  %-12s %5d files  %8s  %5.1f%%\n",
			language.Name, language.Files, humanBytes(language.Bytes), language.Share*100)
	}

	fmt.Fprintf(&out, "saved to %s: %s = %q\n", configPath, config.PrimaryLangKey, report.Language)
	if profiled {
		out.WriteString("a built-in system prompt exists for it: it joins the request in every new session")
	} else {
		out.WriteString("no built-in system prompt for it: the request keeps the authored prompt only")
	}
	out.WriteString("\nThe running session keeps its prompt: the value is read when a session starts.")

	return out.String()
}

// humanBytes shortens a byte count to the size a report line can carry.
func humanBytes(bytes int64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case bytes < kb:
		return fmt.Sprintf("%d B", bytes)
	case bytes < mb:
		return fmt.Sprintf("%.1f KB", float64(bytes)/kb)
	case bytes < gb:
		return fmt.Sprintf("%.1f MB", float64(bytes)/mb)
	}

	return fmt.Sprintf("%.1f GB", float64(bytes)/gb)
}
