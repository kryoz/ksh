package prompt

import (
	"embed"
	"io/fs"
	"sort"
	"strings"
)

// Style names the change style of a project: restrained keeps the smallest
// correct change, creative builds the solution that solves the task well.
// An empty style is restrained, the default of every project.
const (
	StyleRestrained = "restrained"
	StyleCreative   = "creative"
)

// stylePrompts holds the built-in style layers, one Markdown file per style.
// They are compiled in, not read from disk: a style must be the same text in
// every project, and it is selected by name, not authored.

//go:embed styles/*.md
var stylePrompts embed.FS

// StylePrompt returns the built-in style layer of a style. An empty or
// unknown style resolves to restrained, so a compiler never carries a style
// the harness does not know.
func StylePrompt(style string) string {
	text, err := stylePrompts.ReadFile("styles/" + styleID(style) + ".md")
	if err != nil {
		return ""
	}

	return string(text)
}

// styleID resolves a style name to the layer it carries: an empty or unknown
// name is restrained, the default of every project.
func styleID(style string) string {
	id := normalizeStyle(style)
	if id == "" || !ValidStyle(id) {
		return StyleRestrained
	}

	return id
}

// Styles lists the style names the harness has a built-in layer for, sorted,
// so a client can name them.
func Styles() []string {
	names := make([]string, 0, 2)
	err := fs.WalkDir(stylePrompts, "styles", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".md") {
			return err
		}
		names = append(names, strings.TrimSuffix(entry.Name(), ".md"))

		return nil
	})
	if err != nil {
		return nil
	}
	sort.Strings(names)

	return names
}

// ValidStyle reports whether a name is one of the built-in styles. An empty
// name is the restrained default, not a style of its own.
func ValidStyle(style string) bool {
	id := normalizeStyle(style)
	if id == "" {
		return true
	}
	for _, name := range Styles() {
		if name == id {
			return true
		}
	}

	return false
}

// normalizeStyle resolves a style name to the lowercase form the layers are
// keyed by. An empty name stays empty: the caller decides the default.
func normalizeStyle(style string) string {
	return strings.ToLower(strings.TrimSpace(style))
}
