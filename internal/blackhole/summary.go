package blackhole

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// Section headers of a summary, in render order. The header text is the contract
// between the renderer and the merge: a later compaction finds its way back into
// the sections of the previous summary by reading these exact lines.
const (
	headerGoal        = "[Session Goal]"
	headerFiles       = "[Files And Changes]"
	headerCommits     = "[Commits]"
	headerOutstanding = "[Outstanding Context]"
	headerPrefs       = "[User Preferences]"
)

// Caps and clips of the sections. They bound what one compaction can add to the
// context, so a long session costs a fixed size of summary, not a growing one.
const (
	maxGoals       = 10
	maxFiles       = 20
	maxReads       = 10
	maxCommits     = 8
	maxOutstanding = 5
	maxPrefs       = 10
	maxBriefLines  = 120

	goalClip      = 200
	userClip      = 256
	assistantClip = 200
	toolClip      = 150
	argClip       = 60
	commitClip    = 80
)

// recallNote closes a summary. A model that cannot see where the details went
// redoes work instead of searching for it.
const recallNote = "The conversation before this point has been compacted into the summary above. " +
	"Details not captured here - exact code, error messages, file paths - are recoverable with the recall tool. " +
	"Use recall to search the session history. Do not redo work already completed."

var (
	// goalNoise is a bare acknowledgement: it is a reply, never a goal.
	goalNoise = regexp.MustCompile(`(?i)^(ok|okay|yes|no|thanks|thank you|sure|good|great|go on|continue)\b`)
	// scopeChange marks a user turn that moves the work somewhere new.
	scopeChange = regexp.MustCompile(`(?i)\b(also|instead|now we|switch to|rather than|new requirement|one more thing|additionally)\b`)
	// codeish is a line of inserted payload, not a sentence a human wrote.
	codeish = regexp.MustCompile(`^(\s*)(` + "```" + `|#|//|/\*|[<[{|$]|https?://|package |import |func |def |FROM )`)
	// prefMarker marks a user line that states how the work should be done.
	prefMarker = regexp.MustCompile(`(?i)\b(prefer|please|always|never|from now on|don't|do not|stop using|i want you to|in this project)\b`)
	// questionStart marks an informational question, which states no preference.
	questionStart = regexp.MustCompile(`(?i)^(what|when|where|which|who|why|how|can|could|does|do|is|are|should)\b`)
	// gitCommit finds a commit inside a shell command line.
	gitCommit = regexp.MustCompile(`(?:^|[;&|])\s*git\s+commit\b`)
	// commitMessage reads the message of git commit -m.
	commitMessage = regexp.MustCompile(`(?s)-m\s+(?:"([^"]*)"|'([^']*)'|(\S+))`)
)

// fileTouch is one path a tool touched, with the entries that touched it.
type fileTouch struct {
	kind    string
	path    string
	indices []int
}

// sectionOrder is the fixed order the blocks appear in.
var sectionOrder = []string{headerGoal, headerFiles, headerCommits, headerOutstanding, headerPrefs}

// buildSummary renders the deterministic summary of folded: the sections of the
// live window merged over the sections of the previous summary, the brief
// transcript of what was folded, and the note that points at recall.
func buildSummary(folded []Entry, prev string) string {
	current := map[string][]string{
		headerGoal:        extractGoals(folded),
		headerFiles:       extractFiles(folded),
		headerCommits:     extractCommits(folded),
		headerOutstanding: extractOutstanding(folded),
		headerPrefs:       extractPrefs(folded),
	}

	blocks := make([]string, 0, len(sectionOrder))
	for _, header := range sectionOrder {
		lines := mergeLines(sectionLines(prev, header), current[header], capOf(header))
		if len(lines) == 0 {
			continue
		}
		blocks = append(blocks, header+"\n"+strings.Join(prefixAll(lines, "- "), "\n"))
	}
	brief := buildBrief(folded)
	if brief != "" {
		blocks = append(blocks, brief)
	}

	return strings.Join(blocks, "\n\n---\n\n") + "\n\n---\n\n" + recallNote
}

// capOf is the size a section may reach across compactions.
func capOf(header string) int {
	switch header {
	case headerGoal:
		return maxGoals
	case headerFiles:
		return maxFiles
	case headerCommits:
		return maxCommits
	case headerOutstanding:
		return maxOutstanding
	default:
		return maxPrefs
	}
}

// extractGoals takes the first user lines as the goal and later scope changes as
// its amendments. Inserted payload and bare acknowledgements are not goals.
func extractGoals(entries []Entry) []string {
	var out []string
	seenFirst := false
	for _, entry := range entries {
		if entry.Role != provider.RoleUser {
			continue
		}
		if !seenFirst {
			seenFirst = true
			out = append(out, firstGoalLines(entry.Text, 3)...)

			continue
		}
		if !scopeChange.MatchString(clip(entry.Text, goalClip)) {
			continue
		}
		if line := substantiveLine(entry.Text); line != "" {
			out = append(out, "[Scope change] "+clip(line, goalClip))
		}
	}

	return keepTail(dedupLines(out), maxGoals)
}

// extractFiles reports the paths the tools touched, with the entries that
// touched them, so a summary line is a pointer into the stored history.
func extractFiles(entries []Entry) []string {
	var order []fileTouch
	byKey := map[string]int{}
	var reads []string

	for _, entry := range entries {
		for _, call := range entry.Calls {
			kind, ok := fileKinds[call.Name]
			if !ok {
				continue
			}
			path := argString(call.Args, "path")
			if path == "" {
				continue
			}
			if kind == "Read" {
				if !contains(reads, path) {
					reads = append(reads, path)
				}

				continue
			}
			key := kind + "\x00" + path
			at, exists := byKey[key]
			if !exists {
				at = len(order)
				byKey[key] = at
				order = append(order, fileTouch{kind: kind, path: path})
			}
			if len(order[at].indices) < 3 {
				order[at].indices = append(order[at].indices, entry.Index)
			}
		}
	}

	lines := make([]string, 0, len(order))
	for _, kind := range []string{"Created", "Modified"} {
		shown := 0
		for _, item := range order {
			if item.kind != kind {
				continue
			}
			if shown >= maxFiles {
				lines = append(lines, fmt.Sprintf("%s: (+%d more)", kind, countKind(order, kind)-maxFiles))

				break
			}
			lines = append(lines, fmt.Sprintf("%s: %s (%s)", kind, item.path, indexList(item.indices)))
			shown++
		}
	}
	if len(reads) > 0 {
		shown := reads
		more := 0
		if len(reads) > maxReads {
			shown, more = reads[:maxReads], len(reads)-maxReads
		}
		line := "Read: " + strings.Join(shown, ", ")
		if more > 0 {
			line += fmt.Sprintf(" (+%d more)", more)
		}
		lines = append(lines, line)
	}

	return lines
}

// countKind counts the touched paths of one kind.
func countKind(order []fileTouch, kind string) int {
	n := 0
	for _, item := range order {
		if item.kind == kind {
			n++
		}
	}

	return n
}

// extractCommits reports the commits the session made, newest last.
func extractCommits(entries []Entry) []string {
	var out []string
	for _, entry := range entries {
		for _, call := range entry.Calls {
			if call.Name != "bash" {
				continue
			}
			command := argString(call.Args, "command")
			if !gitCommit.MatchString(command) {
				continue
			}
			out = append(out, fmt.Sprintf("%s (#%d)", clipLine(commitSubject(command), commitClip), entry.Index))
		}
	}

	return keepTail(dedupLines(out), maxCommits)
}

// commitSubject is the commit command with its message, the pair that says what
// landed. A commit with no -m is named as it was written.
func commitSubject(command string) string {
	match := commitMessage.FindStringSubmatch(command)
	if match == nil {
		return clipLine(command, commitClip)
	}
	message := match[1] + match[2] + match[3]
	if message == "" {
		return clipLine(command, commitClip)
	}

	return `git commit -m "` + message + `"`
}

// extractOutstanding keeps the tool results that failed and were not answered by
// a later success of the same call: the blockers a compaction must not hide.
func extractOutstanding(entries []Entry) []string {
	var out []string
	for i, entry := range entries {
		if entry.Role != provider.RoleTool || !looksFailed(entry.Text) {
			continue
		}
		if resolvedLater(entries[i+1:], entry) {
			continue
		}
		name := entry.Name
		if name == "" {
			name = "tool"
		}
		out = append(out, fmt.Sprintf("[%s] %s (#%d)", name, clip(firstLine(entry.Text), goalClip), entry.Index))
	}

	return keepTail(dedupLines(out), maxOutstanding)
}

// resolvedLater reports a success that answers the failed call itself. The
// session stores no error flag, so the evidence is a later result of the same
// tool that speaks no failure and carries the same argument: a passing build
// does not clear a failing test, and a result whose call is unknown clears
// nothing, because a hidden blocker costs more than a stale one.
func resolvedLater(entries []Entry, failed Entry) bool {
	for _, entry := range entries {
		if entry.Role != provider.RoleTool || entry.Name != failed.Name || looksFailed(entry.Text) {
			continue
		}
		if failed.CallKey != "" && entry.CallKey == failed.CallKey {
			return true
		}
	}

	return false
}

// extractPrefs keeps the user lines that state how the work is to be done. One
// line per turn: a wall of rules is a document, not a preference.
func extractPrefs(entries []Entry) []string {
	var out []string
	for _, entry := range entries {
		if entry.Role != provider.RoleUser {
			continue
		}
		line := substantiveLine(entry.Text)
		if line == "" || len(line) < 5 || len(line) > goalClip {
			continue
		}
		if !prefMarker.MatchString(line) {
			continue
		}
		if questionStart.MatchString(line) && strings.Contains(line, "?") {
			continue
		}
		out = append(out, clip(line, goalClip))
	}

	return keepTail(dedupLines(out), maxPrefs)
}

// buildBrief is the transcript the summary carries: one clipped line per message
// and one line per tool call, each pointing at its entry index.
func buildBrief(entries []Entry) string {
	var lines []string
	for _, entry := range entries {
		switch entry.Role {
		case provider.RoleUser:
			if text := clipLine(entry.Text, userClip); text != "" {
				lines = append(lines, "[user]", fmt.Sprintf("%s (#%d)", text, entry.Index))
			}
		case provider.RoleAssistant:
			block := make([]string, 0, len(entry.Calls)+1)
			if text := clipLine(entry.Text, assistantClip); text != "" {
				block = append(block, text)
			}
			for _, call := range entry.Calls {
				arg := argSummary(call)
				if arg == "" {
					block = append(block, fmt.Sprintf("* %s (#%d)", call.Name, entry.Index))

					continue
				}
				block = append(block, fmt.Sprintf("* %s %s (#%d)", call.Name, arg, entry.Index))
			}
			if len(block) > 0 {
				lines = append(lines, "[assistant]")
				lines = append(lines, block...)
			}
		case provider.RoleTool:
			if !looksFailed(entry.Text) {
				continue
			}
			name := entry.Name
			if name == "" {
				name = "tool"
			}
			lines = append(lines, "[tool_error] "+name,
				fmt.Sprintf("%s (#%d)", clip(firstLine(entry.Text), toolClip), entry.Index))
		default:
		}
	}
	if len(lines) > maxBriefLines {
		omitted := len(lines) - maxBriefLines
		lines = append([]string{fmt.Sprintf("... %d earlier lines omitted ...", omitted)},
			lines[len(lines)-maxBriefLines:]...)
	}

	return strings.Join(lines, "\n")
}

// sectionLines reads the lines of one header out of a rendered summary. The
// renderer writes "- " lines under a header, so the reader needs nothing more.
func sectionLines(text, header string) []string {
	if text == "" {
		return nil
	}
	var lines []string
	inSection := false
	for _, line := range strings.Split(text, "\n") {
		switch {
		case strings.TrimSpace(line) == header:
			inSection = true
		case inSection && strings.HasPrefix(line, "- "):
			lines = append(lines, strings.TrimPrefix(line, "- "))
		case inSection:
			inSection = false
		default:
		}
	}

	return lines
}

// mergeLines puts the old lines before the new ones, drops duplicates, and keeps
// the newest when the section has outgrown its cap.
func mergeLines(prev, current []string, cap int) []string {
	merged := dedupLines(append(append([]string{}, prev...), current...))
	if cap > 0 && len(merged) > cap {
		merged = merged[len(merged)-cap:]
	}

	return merged
}

// dedupLines drops a line that was said before, comparing case-insensitively.
func dedupLines(lines []string) []string {
	seen := make(map[string]bool, len(lines))
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		key := strings.ToLower(strings.TrimSpace(line))
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, line)
	}

	return out
}

func keepTail(lines []string, cap int) []string {
	if cap > 0 && len(lines) > cap {
		return lines[len(lines)-cap:]
	}

	return lines
}

func prefixAll(lines []string, prefix string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		out = append(out, prefix+line)
	}

	return out
}

func indexList(indices []int) string {
	parts := make([]string, 0, len(indices))
	for _, index := range indices {
		parts = append(parts, fmt.Sprintf("#%d", index))
	}

	return strings.Join(parts, ", ")
}

func contains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}

	return false
}

// substantiveLine is the first line a human wrote: not empty, not code, not a
// bare acknowledgement, long enough to carry a meaning.
func substantiveLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || goalNoise.MatchString(trimmed) || codeish.MatchString(trimmed) {
			continue
		}
		if len([]rune(trimmed)) < 6 {
			continue
		}

		return trimmed
	}

	return ""
}

// firstGoalLines takes the opening lines of the first user turn.
func firstGoalLines(text string, limit int) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || goalNoise.MatchString(trimmed) || codeish.MatchString(trimmed) {
			continue
		}
		if len([]rune(trimmed)) < 6 {
			continue
		}
		out = append(out, clip(trimmed, goalClip))
		if len(out) >= limit {
			break
		}
	}

	return out
}
