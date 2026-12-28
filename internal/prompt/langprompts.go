package prompt

import (
	"embed"
	"io/fs"
	"sort"
	"strings"
)

// langPrompts holds the built-in specialized system prompts, one Markdown file
// per specialization: a language or a work domain (sysops and frontend are domains, not languages). They are
// compiled in, not read from disk: a prompt file is configuration, and a
// profile must be the same text in every project.
//
//go:embed langprompts/*.md
var langPrompts embed.FS

// langAliases map the names a project is detected under onto the profile that
// covers them. Kotlin code is the Android profile; golang is the name Go is
// detected under in module files.
var langAliases = map[string]string{
	"golang": "go",
	"kotlin": "android",
}

// LangPrompt returns the built-in system prompt of a language. A language with
// no profile has none, and the caller adds nothing to the request.
func LangPrompt(lang string) (string, bool) {
	id := normalizeLang(lang)
	if id == "" {
		return "", false
	}
	if alias, ok := langAliases[id]; ok {
		id = alias
	}

	text, err := langPrompts.ReadFile("langprompts/" + id + ".md")
	if err != nil {
		return "", false
	}

	return string(text), true
}

// LangProfiles lists the names the harness has a built-in prompt for, sorted,
// so a client can name them.
func LangProfiles() []string {
	names := make([]string, 0, 5)
	err := fs.WalkDir(langPrompts, "langprompts", func(path string, entry fs.DirEntry, err error) error {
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

// normalizeLang resolves a language name to the lowercase form the profiles are
// keyed by. A name carrying a version or a vendor prefix ("Go 1.27") keeps its
// first word.
func normalizeLang(lang string) string {
	name := strings.ToLower(strings.TrimSpace(lang))
	if name == "" {
		return ""
	}
	word, _, _ := strings.Cut(name, " ")

	return strings.Trim(word, ".,;")
}
