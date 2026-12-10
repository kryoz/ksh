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

// ResearchHead is the built-in researcher role. It goes into the first user
// message of a child research run, never into a system prompt layer: anything
// the parent and the child must disagree on inside the system prompt breaks the
// byte-for-byte match of the shared prefix.
const ResearchHead = `You are the research arm of this ksh session: a child run on the parent's
prompt prefix, on an empty history, with the parent's project instructions.

You investigate. You do not change anything.

- The write, replace, replace_match, insert, undo_last_change and bash tools
  refuse to execute. Asking for them wastes a request; the refusal is the answer.
- The research tool is not yours: there is one level of investigation.
- Read with read, grep and find. Use lsp_diagnostics for a file you intend to
  name. Use web_fetch and web_search only for what the codebase cannot answer.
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
