package rtk

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// Patterns shared with the truncation technique: a line that matches one of
// them says what the file is built from.
var (
	importPattern = regexp.MustCompile(`^(use\s+|import\s+|from\s+|require\(|#include)`)
	// signaturePattern names a declaration. The `(` of Go's receiver form is
	// included: `func (r *T) M()` is how Go spells a method signature.
	signaturePattern = regexp.MustCompile(`^(pub\s+)?(async\s+)?(fn|def|function|func|class|struct|enum|trait|type)\s+[\w(]`)
	constPattern     = regexp.MustCompile(`^(const|static|let|pub\s+const|pub\s+static)\s+`)
)

// docCommentPrefix is the line-comment form that carries a contract rather
// than decoration, per language. Rust doc comments survive every filter.
const docCommentPrefix = "///"

// filterSource applies a comment-stripping level to read output.
func filterSource(text, level, path string) string {
	switch level {
	case FilterMinimal:
		return collapseBlankLines(strings.Join(keepCodeLines(text, path), "\n"))
	case FilterAggressive:
		return collapseBlankLines(strings.Join(aggressiveOutline(text, path), "\n"))
	default:
		return text
	}
}

// keepCodeLines drops block and line comments, keeping doc comments and
// Python docstrings: those state what a declaration promises.
func keepCodeLines(text, path string) []string {
	language := detectLanguage(path)
	lines := linesOf(text)
	out := make([]string, 0, len(lines))
	state := newCommentState(language)

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		consumed := state.consume(trimmed)
		if consumed == inComment {
			continue
		}
		if consumed == isDocstring {
			out = append(out, line)

			continue
		}
		if isLineComment(trimmed, language) && !strings.HasPrefix(trimmed, docCommentPrefix) {
			continue
		}
		out = append(out, line)
	}

	return out
}

// aggressiveOutline keeps imports, constants and signatures and replaces what
// is between them with a marker, so a file reads as an outline.
func aggressiveOutline(text, path string) []string {
	language := detectLanguage(path)
	lines := linesOf(text)
	out := make([]string, 0, len(lines)/2)
	state := newCommentState(language)
	marker := "    // ... implementation"

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if state.consume(trimmed) != codeLine {
			continue
		}
		keep := trimmed == "" || importPattern.MatchString(trimmed) ||
			constPattern.MatchString(trimmed) || signaturePattern.MatchString(trimmed) ||
			trimmed == "}" || trimmed == "};" || trimmed == ")"

		switch {
		case keep:
			out = append(out, line)
		case len(out) == 0 || out[len(out)-1] != marker:
			out = append(out, marker)
		}
	}

	return out
}

// commentKind is what a line is, from the point of view of a comment filter.
type commentKind int

const (
	codeLine commentKind = iota
	inComment
	isDocstring
)

// commentState tracks whether a scan sits inside a block comment.
type commentState struct {
	language string
	inBlock  bool
}

func newCommentState(language string) *commentState {
	return &commentState{language: language}
}

func (s *commentState) consume(trimmed string) commentKind {
	if s.inBlock {
		s.inBlock = !strings.Contains(trimmed, blockClose(s.language))

		return inComment
	}
	if open := blockOpen(s.language); open != "" && strings.HasPrefix(trimmed, open) {
		s.inBlock = !strings.Contains(trimmed[len(open):], blockClose(s.language))

		return inComment
	}
	if s.language == "python" && strings.HasPrefix(trimmed, `"""`) {
		if trimmed == `"""` || !strings.HasSuffix(trimmed[3:], `"""`) {
			return isDocstring
		}

		return codeLine
	}

	return codeLine
}

func isLineComment(trimmed, language string) bool {
	if language == "python" {
		return strings.HasPrefix(trimmed, "#")
	}

	return strings.HasPrefix(trimmed, "//")
}

func blockOpen(language string) string {
	if language == "python" {
		return ""
	}

	return "/*"
}

func blockClose(language string) string {
	if language == "python" {
		return ""
	}

	return "*/"
}

// collapseBlankLines folds runs of blank lines into one.
func collapseBlankLines(text string) string {
	lines := linesOf(text)
	out := make([]string, 0, len(lines))
	blank := false

	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			if blank {
				continue
			}
			blank = true
			out = append(out, "")

			continue
		}
		blank = false
		out = append(out, line)
	}

	return strings.Join(out, "\n")
}

func detectLanguage(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".ts", ".tsx", ".js", ".jsx", ".mjs":
		return "typescript"
	case ".py", ".pyw":
		return "python"
	case ".rs":
		return "rust"
	case ".go":
		return "go"
	case ".java":
		return "java"
	case ".c", ".h":
		return "c"
	case ".cpp", ".hpp", ".cc":
		return "cpp"
	default:
		return "unknown"
	}
}

func itoa(value int) string {
	return strconv.Itoa(value)
}
