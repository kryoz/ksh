// Command gen assembles the web page from the parts in src: the page ships to the
// browser as one embedded file, so the parts are concatenated, not fetched.
//
// No framework and no bundler: the parts are the browser's own CSS and JavaScript,
// in the order the page needs them.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// head is the page shell: the doctype, the head, the style and script tags around
// the parts they hold.
const head = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>ksh</title>
<link rel="icon" id="favicon" href="data:image/svg+xml,%3Csvg%20xmlns='http://www.w3.org/2000/svg'%20viewBox='0%200%2016%2016'%3E%3Ccircle%20cx='8'%20cy='8'%20r='7'%20fill='%238b94a3'/%3E%3C/svg%3E">
<style>
`

// parts are the shell of the page: the sheet, the script that reads the theme
// before the sheet paints, and the markup of the body.
var parts = []string{"sheet.css", "pre-theme.js", "body.html"}

// script is the page program, in the order it runs: one script tag, so the parts
// share one scope and a section is only a file of its own.
var script = []string{
	"core.js",
	"state.js",
	"markdown.js",
	"stream.js",
	"chips.js",
	"forming.js",
	"modal.js",
	"todo.js",
	"replay.js",
	"subagent.js",
	"status.js",
	"memory.js",
	"skills.js",
	"changes.js",
	"permission.js",
	"inspector.js",
	"header.js",
	"input.js",
	"mention.js",
	"history.js",
	"projects.js",
	"menu.js",
	"settings.js",
	"split.js",
	"theme.js",
	"wire.js",
	"events.js",
	"tasks.js",
	"taskwidget.js",
}

// main writes the page: go run ./static/gen from internal/httpsrv, or go run . from
// this directory for the defaults.
func main() {
	src, out := "src", "index.html"
	if len(os.Args) > 1 {
		src = os.Args[1]
	}
	if len(os.Args) > 2 {
		out = os.Args[2]
	}

	page, err := assemble(src)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.WriteFile(out, page, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "writing %s: %v\n", out, err)
		os.Exit(1)
	}
}

// assemble builds the page from the parts of dir. A part that is missing or empty
// is an error: a page shipped without a section breaks in the browser, which is
// the one place it cannot be seen.
func assemble(dir string) ([]byte, error) {
	read := func(name string) (string, error) {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			return "", fmt.Errorf("reading part %s: %w", name, err)
		}
		text := string(data)
		if strings.TrimSpace(text) == "" {
			return "", fmt.Errorf("part %s is empty", name)
		}
		if !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return text, nil
	}

	var page strings.Builder
	page.WriteString(head)
	sheet, err := read(parts[0])
	if err != nil {
		return nil, err
	}
	page.WriteString(sheet)
	page.WriteString("</style>\n<script>\n")
	pre, err := read(parts[1])
	if err != nil {
		return nil, err
	}
	page.WriteString(pre)
	page.WriteString("</script>\n</head>\n<body>\n")
	body, err := read(parts[2])
	if err != nil {
		return nil, err
	}
	page.WriteString(body)
	page.WriteString("<script>\n")

	// The script parts are one program, so a blank line separates them and nothing
	// else: the page reads as it did before the split.
	for i, name := range script {
		if i > 0 {
			page.WriteString("\n")
		}
		part, err := read(name)
		if err != nil {
			return nil, err
		}
		page.WriteString(part)
	}

	page.WriteString("</script>\n</body>\n</html>\n")
	return []byte(page.String()), nil
}
