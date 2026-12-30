package lsp

import (
	"fmt"
	"strconv"
	"strings"
)

// Render formats diagnostics for the model. The wording is part of the
// contract: an empty report is a finished check that found nothing, a missing
// report is a file nobody checked, and the model must not read the second as
// the first.
//
// fresh tells whether the report belongs to the document version the check
// synced; a stale report is labelled as such instead of being hidden.
func Render(path string, report *FileDiagnostics, fresh bool, maxPerFile int) string {
	if report == nil {
		return fmt.Sprintf("%s: no language server report for this file; it has not been checked.", path)
	}

	head := fmt.Sprintf("%s: %d", path, len(report.Items))
	switch {
	case len(report.Items) == 0:
		head += " diagnostics: clean"
	case fresh:
		head += " diagnostics"
	default:
		head += " diagnostics from the previous check, the file changed since"
	}

	if len(report.Items) == 0 {
		return head
	}

	if maxPerFile <= 0 || maxPerFile > len(report.Items) {
		maxPerFile = len(report.Items)
	}

	lines := make([]string, 0, maxPerFile+1)
	for _, item := range report.Items[:maxPerFile] {
		lines = append(lines, formatDiagnostic(item))
	}
	if rest := len(report.Items) - maxPerFile; rest > 0 {
		lines = append(lines, fmt.Sprintf("%d more", rest))
	}

	return head + ":\n" + strings.Join(lines, "\n")
}

// formatDiagnostic renders one problem as "severity [source:code] line:col
// message", the shape a model scans fastest.
func formatDiagnostic(item Diagnostic) string {
	var out strings.Builder

	out.WriteString(item.SeverityName())
	out.WriteString(" [")
	source := item.Source
	if source == "" {
		source = "lsp"
	}
	out.WriteString(source)
	if code := item.CodeString(); code != "" {
		out.WriteString(":")
		out.WriteString(code)
	}
	out.WriteString("] ")

	// LSP counts lines and columns from zero; the model addresses lines from
	// one, and the harness anchors rows, so the report speaks one-based.
	out.WriteString(strconv.Itoa(item.Range.Start.Line + 1))
	out.WriteString(":")
	out.WriteString(strconv.Itoa(item.Range.Start.Character + 1))
	out.WriteString(" ")
	out.WriteString(oneLine(item.Message))

	return out.String()
}

// oneLine flattens a diagnostic message: servers send multi-line text with
// tabs, and the report is one line per problem.
func oneLine(message string) string {
	message = strings.ReplaceAll(message, "\r\n", " ")
	message = strings.ReplaceAll(message, "\n", " ")
	message = strings.ReplaceAll(message, "\t", " ")
	message = strings.Join(strings.Fields(message), " ")
	const limit = 400
	if len(message) > limit {
		message = message[:limit] + "..."
	}

	return message
}
