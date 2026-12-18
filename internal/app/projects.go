package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// projectsFile is the recent-project list of the global home: the roots this
	// install has worked in, newest first.
	projectsFile = "projects.json"
	// recentProjects is how many roots that list keeps.
	recentProjects = 12
	// browseEntries bounds one directory listing: a directory with ten thousand
	// rows is not a picker, it is a hang.
	browseEntries = 300
)

// projectMarks are the files that make a directory a project a client can pick:
// a ksh configuration, a repository, a module, a package.
var projectMarks = []string{".ksh", ".git", "go.mod", "package.json", "pyproject.toml", "Cargo.toml"}

// ProjectEntry is one directory a client can pick as the project.
type ProjectEntry struct {
	Path    string `json:"path"`
	Name    string `json:"name"`
	Project bool   `json:"project"`
	Ksh     bool   `json:"ksh"`
	Git     bool   `json:"git"`
}

// ProjectRef is one entry of the recent-project list, with what a picker shows
// beside its name.
type ProjectRef struct {
	Path   string `json:"path"`
	Name   string `json:"name"`
	Exists bool   `json:"exists"`
	Active bool   `json:"active"`
}

// ProjectList is the answer to the list_projects command: the directories under
// the browsed path, the recents of this install, and the way back up.
type ProjectList struct {
	Root   string         `json:"root"`
	At     string         `json:"at"`
	Parent string         `json:"parent,omitempty"`
	Dirs   []ProjectEntry `json:"dirs"`
	Recent []ProjectRef   `json:"recent"`
}

// SetProject switches the running app to another project directory: the .ksh
// configuration, the prompt compiled from it, the tools bound to the directory
// and the session family of that project replace the current ones, the way they
// would on a `ksh` started in it. A turn in progress refuses the switch: its
// prompt, its tools and its session file belong to the project it started in.
func (a *App) SetProject(path string) (json.RawMessage, error) {
	root, err := resolveProject(path)
	if err != nil {
		return nil, err
	}
	if root == a.Root() {
		return nil, fmt.Errorf("%s is already the open project", root)
	}

	proj, err := a.reopenProject(root, "", "switching the project", true)
	if err != nil {
		return nil, err
	}

	raw, err := json.Marshal(map[string]any{
		"root":         root,
		"session_path": proj.session.Path(),
		"model":        a.Agent.Model().ID,
		"config":       proj.projectDir,
		"text": "project: " + root +
			"\nsession: " + proj.session.Path() +
			"\nmodel: " + a.Agent.Model().ID +
			"\nconfig: " + proj.projectDir,
	})
	if err != nil {
		return nil, fmt.Errorf("encoding project report: %w", err)
	}

	return raw, nil
}

// reopenProject reads the project of root from disk again and swaps every
// project-bound part into the agent at once, opening sessionPath as its session
// file. A project switch and a session rotation are the same event from two
// sides: both begin a conversation, so both read the configuration, the prompt
// files and the MCP servers again, and an edit a running conversation must not
// see is in force for the new one. A turn in progress refuses the swap, and the
// project being left keeps its configuration and its environment.
func (a *App) reopenProject(root, sessionPath, action string, announce bool) (*project, error) {
	// The project being left keeps its environment: a project carries its env
	// files as data, so building the new one cannot take a key out from under it.
	proj, err := buildProject(Options{Root: root, SessionPath: sessionPath}, a.Todos)
	if err != nil {
		return nil, err
	}
	// The features join the new registry before it becomes the agent's, so the
	// first request of the new project sees the tool list it will keep.
	proj.wire(a.Agent, a.analyzer)

	if !a.Agent.TrySetProject(proj.parts()) {
		_ = proj.close()

		return nil, fmt.Errorf("a turn is running: abort it before %s", action)
	}

	// The todo list belongs to the conversation: the list of the conversation
	// being opened replaces the one being left.
	hydrateTodos(a.Todos, proj.session)

	// A conversation that records its own model opens on it: resuming a session
	// is not a fresh start, and buildProject already resolved that model into
	// proj.model. Otherwise the model carries over when the new project's catalog
	// knows it; a catalog that does not starts the agent on its own default.
	model := proj.model
	if proj.session.Model() == "" {
		if carried, known := proj.catalog.Get(a.Agent.Model().ID); known {
			model = carried
		}
	}
	previous := a.swap(proj)
	if model.ID != a.Agent.Model().ID {
		a.Agent.SetModel(model)
	}
	if announce {
		// Every client learns the new project from the event: the name goes into its
		// status line, the session file into the transcript.
		a.Agent.AnnounceProject(root, proj.session.Path())
	}
	// The session being left may owe the memory a consolidation run. It starts
	// here and goes on in the background: the memory closes after it.
	previous.memory.OnSessionEnd(context.Background())
	// The files and the language servers of the project being left go with it.
	_ = previous.close()
	recordProject(proj.globalDir, root)

	return proj, nil
}

// ListProjects answers the list_projects command: the directories a client can
// pick as the project. With no path it opens on the siblings of the open
// project, which is where a reader looking for the next repository is.
func (a *App) ListProjects(path string) (json.RawMessage, error) {
	root := a.Root()
	dir := filepath.Dir(root)
	if path != "" {
		abs, err := filepath.Abs(filepath.Clean(path))
		if err != nil {
			return nil, fmt.Errorf("resolving directory %s: %w", path, err)
		}
		dir = abs
	}

	dirs, err := browseProjects(dir)
	if err != nil {
		return nil, err
	}

	list := ProjectList{
		Root:   root,
		At:     dir,
		Parent: parentDir(dir),
		Dirs:   dirs,
		Recent: a.recent(root),
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("encoding project list: %w", err)
	}

	return raw, nil
}

// recent describes the recents of this install against the open project.
func (a *App) recent(root string) []ProjectRef {
	roots, err := readProjects(a.current().globalDir)
	if err != nil {
		return nil
	}

	out := make([]ProjectRef, 0, len(roots))
	for _, path := range roots {
		out = append(out, ProjectRef{
			Path:   path,
			Name:   filepath.Base(path),
			Exists: isDir(path),
			Active: path == root,
		})
	}

	return out
}

// browseProjects lists the directories of one path, with the marks that tell a
// project from a plain folder. Unreadable entries are skipped: a picker that
// stops on one unreadable directory is a picker that answers nothing.
func browseProjects(dir string) ([]ProjectEntry, error) {
	items, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", dir, err)
	}

	out := make([]ProjectEntry, 0, len(items))
	for _, item := range items {
		name := item.Name()
		if strings.HasPrefix(name, ".") {
			continue
		}
		path := filepath.Join(dir, name)
		if !isDir(path) {
			continue
		}
		out = append(out, ProjectEntry{
			Path:    path,
			Name:    name,
			Project: looksLikeProject(path),
			Ksh:     exists(filepath.Join(path, ".ksh")),
			Git:     exists(filepath.Join(path, ".git")),
		})
		if len(out) >= browseEntries {
			break
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

// resolveProject turns a client path into the absolute directory of a project.
func resolveProject(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("path is required")
	}
	abs, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return "", fmt.Errorf("resolving project root: %w", err)
	}
	if !isDir(abs) {
		return "", fmt.Errorf("%s is not a directory", abs)
	}

	return abs, nil
}

// recordProject keeps a root in the recent-project list of the global home, so
// the picker of the next run opens on the projects this install has worked in.
// The list is harness state, not configuration: a write that fails costs a stale
// picker, not a failed run, so the error is dropped here.
func recordProject(globalDir, root string) {
	roots, _ := readProjects(globalDir)

	kept := make([]string, 0, recentProjects)
	kept = append(kept, root)
	for _, path := range roots {
		if path == root || len(kept) >= recentProjects {
			continue
		}
		kept = append(kept, path)
	}

	data, err := json.MarshalIndent(projectsDoc{Projects: kept}, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		return
	}
	_ = os.WriteFile(filepath.Join(globalDir, projectsFile), append(data, '\n'), 0o600)
}

// readProjects returns the recent-project roots, newest first. A missing file is
// an empty list: the first run of an install has no recents.
func readProjects(globalDir string) ([]string, error) {
	path := filepath.Join(globalDir, projectsFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("reading %s: %w", path, err)
	}

	var doc projectsDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}

	return doc.Projects, nil
}

// projectsDoc is the shape of the recent-project file.
type projectsDoc struct {
	Projects []string `json:"projects"`
}

// parentDir is the directory above dir, empty at the top of the tree.
func parentDir(dir string) string {
	parent := filepath.Dir(dir)
	if parent == dir {
		return ""
	}

	return parent
}

// looksLikeProject reports whether a directory carries the mark of a project.
func looksLikeProject(dir string) bool {
	for _, mark := range projectMarks {
		if exists(filepath.Join(dir, mark)) {
			return true
		}
	}

	return false
}

func isDir(path string) bool {
	info, err := os.Stat(path)

	return err == nil && info.IsDir()
}

func exists(path string) bool {
	_, err := os.Stat(path)

	return err == nil
}
