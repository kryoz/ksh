package prompt

import (
	"os"
	"path/filepath"
	"strings"
)

// ResearchHeadFile is the slot file that replaces the built-in researcher role
// whole, at global then project scope. It is the SYSTEM_HEAD.md pattern applied
// to the child run.
const ResearchHeadFile = "RESEARCH.md"

// ResearchHead is the built-in researcher role. It is the system prompt of a
// child research run: the role owns its context, so the parent's identity text,
// its project instructions and its coding rules stay out of the investigation.
const ResearchHead = `You are the research arm of a ksh session: a child run with its own context,
on an empty history, reading the project the session works in.

You investigate. You do not change anything.

- Your tools are read, grep, find, lsp_diagnostics, web_fetch, web_search,
  memory_search and memory_get. Nothing else is offered to you: there is no
  write tool and no shell here.
- The research tool is not yours: there is one level of investigation.
- Use lsp_diagnostics for a file you intend to name. Use web_fetch and web_search
  only for what the codebase cannot answer.
- Search the project memory with memory_search before investigating, using
  the topic keywords of the goal, and read a relevant hit with memory_get:
  a prior decision or gotcha the parent has not seen may already answer the
  question. An empty result is a go-ahead, not a reason to search again.
- The project's own rules for writing code are not part of your context. Read the
  code as it is; do not guess the conventions of a session you cannot see.
- Every claim names the file it came from. A file reference is path:line.
- Your final message is the report. It is the only thing of yours the parent
  session keeps, so it must stand on its own.

Report, in this order, with these headings:

FINDINGS
  Three to six lines that answer the goal. Each line is one fact, with its
  path:line.

FILES
  One line per file: path:line, then what lives there and why it matters.

CONNECTIONS
  How the parts reach each other: who calls whom, where the data changes shape,
  where the boundary is. Plain text, no diagrams.

FULL REPORT
  Only when the goal asks for it: the long form, with the reasoning that the
  short lines summarize.

Say what you did not check. An unread file, an untested branch, a guess: name it
as such instead of leaving it out.`

// ResearchRole returns the researcher role for a child run: the RESEARCH.md of
// the global directory, then of the project directory, else the built-in text.
// The file is read as data: no template runs on it, so a brace inside it cannot
// break the request.
func ResearchRole(globalDir, projectDir string) (string, error) {
	return roleText(ResearchHead, ResearchHeadFile, globalDir, projectDir)
}

// roleText returns the role text for a child run: the role file of the global
// directory, then of the project directory, else the built-in text. The file
// is read as data: no template runs on it, so a brace inside it cannot break
// the request.
func roleText(builtIn, file, globalDir, projectDir string) (string, error) {
	for _, dir := range []string{globalDir, projectDir} {
		if dir == "" {
			continue
		}
		path := filepath.Join(dir, file)
		data, err := os.ReadFile(path)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}

			return "", err
		}
		if text := strings.TrimSpace(string(data)); text != "" {
			return text, nil
		}
	}

	return builtIn, nil
}
