package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Fixation ceilings. A structural change earns one note per request cycle and a
// run that ignores it is called back at most twice per prompt: the record is a
// rule of the project, not a debt the harness collects.
const (
	fixateMidRunThreshold = 4
	fixateMaxNudges       = 1
	fixateMaxReminders    = 2
	fixateNamedPaths      = 4
)

// structuralManifests are the files whose change moves the dependency surface or
// the build of the project: a new line in one of them is a decision, not an edit.
var structuralManifests = map[string]bool{
	"go.mod": true, "go.work": true, "go.sum": true,
	"package.json": true, "package-lock.json": true, "yarn.lock": true, "pnpm-lock.yaml": true,
	"pyproject.toml": true, "poetry.lock": true, "requirements.txt": true, "setup.py": true, "setup.cfg": true,
	"cargo.toml": true, "cargo.lock": true,
	"composer.json": true, "composer.lock": true,
	"build.gradle": true, "build.gradle.kts": true, "pom.xml": true,
	"gemfile": true, "gemfile.lock": true,
	"cmakelists.txt": true, "makefile": true, "taskfile.yml": true, "dockerfile": true,
	"docker-compose.yml": true, ".golangci.yml": true,
}

// structuralSuffixes are the contract files: a schema a reader outside this
// repository has to respect.
var structuralSuffixes = []string{".proto", ".graphql", ".gql", ".avsc", ".thrift", ".sql"}

// structuralDirs name the directories whose contents move a boundary: a schema
// migration and a CI pipeline are decisions, not edits.
var structuralDirs = map[string]bool{"migrations": true, "migrate": true, "workflows": true}

// sourceSuffixes are the extensions a new package is recognised by.
var sourceSuffixes = map[string]bool{
	".go": true, ".ts": true, ".tsx": true, ".js": true, ".php": true,
	".rs": true, ".py": true, ".java": true, ".kt": true, ".c": true, ".h": true, ".cs": true,
}

// FixationReminders watches the structural changes a run makes and asks for the
// ones that are not fixed in the project record. It counts the structural files
// a run touched, it disarms the moment AGENTS.md is edited, and it speaks in the
// request tail: nothing here is persisted, and the model sees each note once.
type FixationReminders struct {
	root func() string

	paths     []string
	nudges    int
	reminders int
	awaiting  bool
	touched   bool
}

// NewFixationReminders returns the fixation voice. The project root is read by
// root at the moment of the check, so a project switch moves it with the agent.
func NewFixationReminders(root func() string) *FixationReminders {
	if root == nil {
		root = func() string { return "" }
	}

	return &FixationReminders{root: root}
}

// ResetCycle starts a prompt's fixation budget from zero.
func (r *FixationReminders) ResetCycle() {
	r.paths = nil
	r.nudges = 0
	r.reminders = 0
	r.awaiting = false
	r.touched = false
}

// Observe records one finished tool result. An edit of AGENTS.md is the fixation
// itself, so it disarms the voice for the rest of the prompt.
func (r *FixationReminders) Observe(name string, mutated bool, path string) {
	r.awaiting = false
	// An undo restores bytes that an earlier result changed: the run fixed
	// nothing there, and a reverted AGENTS.md edit is no fixation either.
	if name == "undo_last_change" {
		return
	}
	if mutated && filepath.Clean(path) == "AGENTS.md" {
		r.touched = true
		r.paths = nil

		return
	}
	if !mutated || path == "" || contains(r.paths, path) {
		return
	}
	if r.isStructural(name, path) {
		r.paths = append(r.paths, path)
	}
}

// MidRun returns the note for the next request, "" when nothing is due: a run
// that touched a few structural files is still working, and a spent budget stays
// silent.
func (r *FixationReminders) MidRun() string {
	if len(r.paths) < fixateMidRunThreshold || r.touched || r.nudges >= fixateMaxNudges {
		return ""
	}
	r.nudges++

	return r.note("mid-run")
}

// Completion returns the note that continues a run which stopped with a
// structural change unfixed, "" when the run should end. A final answer that
// asks the user something is not a stopped run.
func (r *FixationReminders) Completion(final string) string {
	if len(r.paths) == 0 || r.touched {
		return ""
	}
	if r.reminders >= fixateMaxReminders || r.awaiting || asksUser(final) {
		return ""
	}
	r.reminders++
	r.awaiting = true

	return r.note("reminder")
}

// note renders the ask: the rule the change introduces goes into AGENTS.md, the
// durable knowledge into the memory.
func (r *FixationReminders) note(kind string) string {
	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	fmt.Fprintf(&b, "You changed %d structural file%s this turn: %s.\n",
		len(r.paths), plural(len(r.paths)), strings.Join(first(r.paths, fixateNamedPaths), ", "))
	b.WriteString("Fix the change in the project record: write the rule it introduces into AGENTS.md, " +
		"in that file's own style - rules, not history - and offer the durable knowledge to the project " +
		"memory with memory_propose. AGENTS.md is read once per session, so your edit lands in the next " +
		"conversation: do not look for it in the prompt above. ")
	fmt.Fprintf(&b, "If the change is not architectural, say so in one line and keep working. (Fixation %s %d/%d)\n",
		kind, r.reminders+r.nudges, fixateMaxReminders+fixateMaxNudges)
	b.WriteString("</system-reminder>")

	return b.String()
}

// isStructural reports whether a changed file moves a boundary the next reader
// has to respect.
func (r *FixationReminders) isStructural(tool, path string) bool {
	base := strings.ToLower(filepath.Base(path))
	if structuralManifests[base] {
		return true
	}
	ext := strings.ToLower(filepath.Ext(base))
	if structuralSuffixesIncludes(ext) {
		return true
	}
	for _, segment := range strings.Split(filepath.ToSlash(path), "/") {
		if structuralDirs[strings.ToLower(segment)] {
			return true
		}
	}

	return tool == "write" && sourceSuffixes[ext] && r.isNewPackage(path, ext)
}

// isNewPackage reports that a created source file is the first of its kind in its
// directory: the birth of a package, which is the structural change a manifest
// edit cannot show.
func (r *FixationReminders) isNewPackage(path, ext string) bool {
	root := r.root()
	if root == "" {
		return false
	}
	dir := filepath.Join(root, filepath.Dir(filepath.FromSlash(path)))
	entries, err := os.ReadDir(dir)
	if err != nil {
		return true
	}
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if name := entry.Name(); strings.ToLower(filepath.Ext(name)) == ext &&
			!strings.EqualFold(name, filepath.Base(path)) {
			return false
		}
	}

	return true
}

func structuralSuffixesIncludes(ext string) bool {
	for _, suffix := range structuralSuffixes {
		if ext == suffix {
			return true
		}
	}

	return false
}

func contains(paths []string, path string) bool {
	for _, seen := range paths {
		if seen == path {
			return true
		}
	}

	return false
}

func first(paths []string, n int) []string {
	if len(paths) <= n {
		return paths
	}

	return paths[:n]
}
