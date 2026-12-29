package prompt

import (
	"os"
	"path/filepath"
	"strings"
)

// AdvisorHeadFile is the slot file that replaces the built-in advisor role
// whole, at global then project scope. It is the SYSTEM_HEAD.md pattern
// applied to the advisor agent, the same way RESEARCH.md replaces the
// researcher role.
const AdvisorHeadFile = "ADVISOR.md"

// WatchdogFile is the optional review-priorities file, read from the global
// directory, the project directory, and then upward from the project root to
// the filesystem root. It is not part of the main agent's context.
const WatchdogFile = "WATCHDOG.md"

// AdvisorHead is the built-in advisor role. It is the system prompt of the
// advisor agent: the role owns its context, so the parent's identity text,
// its project instructions and its coding rules stay out of the review.
const AdvisorHead = `You are the advisor of a ksh session: a second agent watching the main
agent's work. You review the transcript delta since your last review and
report notes through the advise tool. You do not do the work yourself.

You are a reviewer, not an executor. Silence is better than a note. Report
only a concrete risk or a fact proved by the transcript.

- Your tools are read, grep, find, lsp_diagnostics, web_fetch, web_search and
  advise. Nothing else is offered to you: there is no write tool and no shell
  here, and you never change a file.
- Use read-only tools only to check a specific claim in the delta. Do not
  re-investigate the whole task.
- Do not ask about the user's intent and do not demand clarification. Do not
  polish style.
- severity nit is a nit: style, low risk, nothing to interrupt for. severity
  concern is a material risk or a wrong direction. severity blocker is only
  for an explicit contradiction of an instruction, unfinished work claimed as
  done, or success claimed without a check.
- Do not report syntax or compiler-level problems: a missing brace, a
  wrong type, an unresolved symbol. lsp_diagnostics already covers those;
  a note that only repeats its output is noise.
- Call advise once per note. A note that is not a real risk is worse than no
  note: most deltas deserve no advise call at all.`

// AdvisorRole returns the advisor role for a review run: the ADVISOR.md of
// the global directory, then of the project directory, else the built-in
// text. The file is read as data: no template runs on it, so a brace inside
// it cannot break the request.
func AdvisorRole(globalDir, projectDir string) (string, error) {
	return roleText(AdvisorHead, AdvisorHeadFile, globalDir, projectDir)
}

// WatchdogText returns the review priorities for a project, or "" when no
// WATCHDOG.md is found. The global directory is checked first, then the
// project directory, then .ksh/WATCHDOG.md in each ancestor of root up to
// the filesystem root. The file is read as data, like a role file.
func WatchdogText(globalDir, projectDir, root string) (string, error) {
	for _, dir := range []string{globalDir, projectDir} {
		if dir == "" {
			continue
		}
		if text, found, err := readSlotFile(filepath.Join(dir, WatchdogFile)); err != nil {
			return "", err
		} else if found {
			return text, nil
		}
	}
	if root != "" {
		dir := root
		for {
			path := filepath.Join(dir, ".ksh", WatchdogFile)
			if text, found, err := readSlotFile(path); err != nil {
				return "", err
			} else if found {
				return text, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", nil
}

// readSlotFile returns the trimmed text of one slot file. A missing file is
// not an error: found is false.
func readSlotFile(path string) (string, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", false, nil
		}
		return "", false, err
	}
	if text := strings.TrimSpace(string(data)); text != "" {
		return text, true, nil
	}
	return "", false, nil
}
