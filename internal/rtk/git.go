package rtk

import (
	"regexp"
	"strings"
)

var (
	gitCommandPattern = regexp.MustCompile(`^git\s+(diff|status|log|show|stash)\b`)
	gitDiffHeader     = regexp.MustCompile(`^diff --git `)
	gitStatusShape    = regexp.MustCompile(`(?m)^(?:## |(?:M|A|D|R|C|U|\?| )\S)`)
	gitBranchLine     = regexp.MustCompile(`^## (.+?)(?:\.\.\.|$)`)
)

// A compacted diff keeps file and hunk headers plus added/removed counts; a
// compacted status keeps branch and file names. Both are budgets of lines.
const (
	gitMaxDiffLines   = 50
	gitMaxHunkLines   = 10
	gitMaxStatusFiles = 5
	gitMaxUntracked   = 3
	gitMaxLogLines    = 20
	gitLogLineRunes   = 80
)

// compactGitOutput condenses git status, diff and log to what changed.
func compactGitOutput(command, output string) (string, bool) {
	normalized := normalizeCommand(command)
	if !gitCommandPattern.MatchString(normalized) {
		return output, false
	}

	switch {
	case gitDiffHeader.MatchString(output):
		return compactDiff(output)
	case strings.HasPrefix(normalized, "git status") && gitStatusShape.MatchString(output):
		return compactStatus(output)
	case strings.HasPrefix(normalized, "git log") || strings.HasPrefix(normalized, "git show"):
		return compactLog(output)
	default:
		return output, false
	}
}

// compactDiff reports one line per file with its hunk headers, and counts of
// added and removed lines. The hunks themselves are what a re-read is for.
func compactDiff(output string) (string, bool) {
	lines := linesOf(output)
	var (
		out       []string
		files     int
		added     int
		removed   int
		hunkLines int
		inFile    bool
	)

	for _, line := range lines {
		if len(out) >= gitMaxDiffLines {
			out = append(out, "... (more changes truncated)")

			break
		}
		switch {
		case gitDiffHeader.MatchString(line):
			path := diffPath(line)
			if inFile {
				out = append(out, "  +"+itoa(added)+" -"+itoa(removed))
			}
			inFile, files, added, removed, hunkLines = true, files+1, 0, 0, 0
			out = append(out, "\n> "+path)

			continue
		case !inFile:
			continue
		case strings.HasPrefix(line, "@@"):
			if hunkLines >= gitMaxHunkLines {
				out = append(out, "  ... (truncated)")
			}
			hunkLines = 0
			out = append(out, "  "+clip(line, 100))

			continue
		case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
			added++

			continue
		case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
			removed++

			continue
		}
		hunkLines++
	}
	if inFile {
		out = append(out, "  +"+itoa(added)+" -"+itoa(removed))
	}
	if len(out) == 0 {
		return output, false
	}

	return strings.Join(out, "\n"), true
}

func diffPath(line string) string {
	fields := strings.Fields(line)
	if len(fields) < 4 {
		return strings.TrimSpace(strings.TrimPrefix(line, "diff --git "))
	}

	// The header names both sides: `a/path b/path`. The reader wants the path,
	// not the side marker of the new file.
	return strings.TrimPrefix(fields[3], "b/")
}

// compactStatus turns porcelain status output into branch, staged, modified
// and untracked groups. Anything that is not porcelain is left alone.
func compactStatus(output string) (string, bool) {
	var (
		branch    string
		staged    []string
		modified  []string
		untracked []string
		conflicts int
	)

	for _, line := range linesOf(output) {
		if line == "" {
			continue
		}
		if match := gitBranchLine.FindStringSubmatch(line); match != nil {
			branch = strings.TrimSpace(match[1])

			continue
		}
		if len(line) < 3 || (line[1] == ' ' && line[0] == ' ' && line[2] == ' ') {
			continue
		}
		status, path := line[0], strings.TrimSpace(line[3:])

		switch status {
		case 'M', 'A', 'D', 'R', 'C':
			staged = append(staged, path)
		case '?':
			untracked = append(untracked, path)
		case 'U':
			conflicts++
		}
		if len(line) > 3 && line[1] == 'M' {
			modified = append(modified, path)
		}
	}

	if branch == "" && len(staged) == 0 && len(modified) == 0 && len(untracked) == 0 && conflicts == 0 {
		return output, false
	}

	var out strings.Builder
	if branch != "" {
		out.WriteString("Branch: " + branch + "\n")
	}
	writeFileList(&out, "Staged", staged, gitMaxStatusFiles)
	writeFileList(&out, "Modified", modified, gitMaxStatusFiles)
	writeFileList(&out, "Untracked", untracked, gitMaxUntracked)
	if conflicts > 0 {
		out.WriteString("Conflicts: " + itoa(conflicts) + " files\n")
	}
	if len(staged) == 0 && len(modified) == 0 && len(untracked) == 0 && conflicts == 0 {
		out.WriteString("Clean working tree\n")
	}

	return strings.TrimRight(out.String(), "\n"), true
}

func writeFileList(out *strings.Builder, label string, files []string, max int) {
	if len(files) == 0 {
		return
	}
	out.WriteString(label + ":\n")
	shown := files
	if len(shown) > max {
		shown = shown[:max]
	}
	for _, file := range shown {
		out.WriteString("  " + file + "\n")
	}
	if len(files) > max {
		out.WriteString("  ... +" + itoa(len(files)-max) + " more\n")
	}
}

// compactLog keeps the subject lines of recent commits, clipped.
func compactLog(output string) (string, bool) {
	lines := linesOf(output)
	var out []string
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if len(out) >= gitMaxLogLines {
			out = append(out, "... and "+itoa(len(lines)-len(out))+" more commits")

			break
		}
		out = append(out, clip(strings.TrimRight(line, " \t"), gitLogLineRunes))
	}
	if len(out) == 0 {
		return output, false
	}

	return strings.Join(out, "\n"), true
}
