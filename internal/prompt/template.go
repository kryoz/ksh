package prompt

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// maxIncludeDepth bounds nested {{ include }} expansion.
const maxIncludeDepth = 3

// Vars holds the template variables of a session.
type Vars struct {
	values map[string]string
}

// NewVars returns Vars seeded with the given map.
func NewVars(initial map[string]string) *Vars {
	values := make(map[string]string, len(initial))
	for key, value := range initial {
		values[key] = value
	}
	return &Vars{values: values}
}

// Get returns a variable value.
func (v *Vars) Get(key string) (string, bool) {
	value, ok := v.values[key]
	return value, ok
}

// sessionVars is the whole variable set of a session: the project as an
// absolute path and the session clock. The stamp is taken once together with
// the environment layer, so a template in a prompt slot cannot move the byte
// prefix the provider caches.
func sessionVars(root string, stamp time.Time) *Vars {
	local := stamp.In(time.Local)

	return NewVars(map[string]string{
		"cwd":      root,
		"date":     local.Format("2006-01-02"),
		"time":     local.Format("15:04:05"),
		"datetime": local.Format("2006-01-02 15:04:05"),
	})
}

// TemplateError reports a variable that cannot be resolved.
type TemplateError struct {
	Path string
	Slot string
	Var  string
	Line int
}

// Error implements error.
func (e *TemplateError) Error() string {
	return fmt.Sprintf("%s (slot %s) line %d: unknown template variable %q", e.Path, e.Slot, e.Line, e.Var)
}

// render expands {{ var }} and {{ include path }} in a prompt file.
// Triple braces {{{ var }}} emit the literal double-brace form.
func render(text string, vars *Vars, lenient bool, slot, path, baseDir string, depth int) (string, error) {
	var out strings.Builder
	rest := text
	for {
		open := strings.Index(rest, "{{")
		if open < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		out.WriteString(rest[:open])
		rest = rest[open:]

		if strings.HasPrefix(rest, "{{{") {
			end := strings.Index(rest, "}}}")
			if end < 0 {
				out.WriteString(rest)
				return out.String(), nil
			}
			out.WriteString("{{" + rest[3:end] + "}}")
			rest = rest[end+3:]
			continue
		}

		end := strings.Index(rest, "}}")
		if end < 0 {
			out.WriteString(rest)
			return out.String(), nil
		}
		expr := strings.TrimSpace(rest[2:end])
		rest = rest[end+2:]

		value, err := expand(expr, vars, lenient, slot, path, baseDir, depth, out.Len())
		if err != nil {
			return "", err
		}
		out.WriteString(value)
	}
}

func expand(expr string, vars *Vars, lenient bool, slot, path, baseDir string, depth int, offset int) (string, error) {
	if name, ok := strings.CutPrefix(expr, "include "); ok {
		return includeText(strings.TrimSpace(name), vars, lenient, slot, path, baseDir, depth)
	}

	value, found := vars.Get(expr)
	if found {
		return value, nil
	}
	if lenient {
		return "{{ " + expr + " }}", nil
	}
	return "", &TemplateError{Path: path, Slot: slot, Var: expr, Line: lineNumberAt(path, offset)}
}

func includeText(rel string, vars *Vars, lenient bool, slot, path, baseDir string, depth int) (string, error) {
	if depth >= maxIncludeDepth {
		return "", fmt.Errorf("%s: include %q exceeds depth %d", path, rel, maxIncludeDepth)
	}
	target, err := filepath.Abs(filepath.Join(baseDir, rel))
	if err != nil {
		return "", fmt.Errorf("resolving include %q: %w", rel, err)
	}
	data, err := os.ReadFile(target)
	if err != nil {
		return "", fmt.Errorf("reading include %q: %w", target, err)
	}
	return render(string(data), vars, lenient, slot, target, filepath.Dir(target), depth+1)
}

// lineNumberAt maps a byte offset in rendered output to a source line. The
// offset is approximate by design: templates are small and the message names
// the variable, which is what the inspector shows.
func lineNumberAt(path string, offset int) int {
	data, err := os.ReadFile(path)
	if err != nil {
		return 1
	}
	limit := offset
	if limit > len(data) {
		limit = len(data)
	}
	return 1 + strings.Count(string(data[:limit]), "\n")
}
