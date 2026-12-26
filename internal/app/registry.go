package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sync"

	"github.com/kryoz/ksh/internal/config"
)

// Registry is the projects of one running server: a root names one App, built on
// the first command that asks for it and kept for the life of the process. Every
// entry is a whole app - its configuration, prompt, tools, session family,
// language servers and MCP servers - so two projects work side by side in one
// process, and a window that looks at one never has it switched out from under
// it by a command that came from another.
type Registry struct {
	// base is the run's options: the model the server was started with and how
	// strict its prompt templates are. The session is never taken from here: a
	// project a server opens starts its own conversation, the way a `ksh`
	// started in that directory does.
	base Options

	mu    sync.Mutex
	apps  map[string]*App
	order []string
}

// ProjectSwitch is the project commands of one running project: the picker of
// that project, and the switch a client of that project makes. It carries the
// root it was built for, so a window's listing opens on its own project and not
// on whatever a different window opened last.
type ProjectSwitch struct {
	reg  *Registry
	root string
}

// NewRegistry returns a registry that opens projects with the given options.
func NewRegistry(base Options) *Registry {
	base.SessionPath = ""
	base.Continue = false

	return &Registry{base: base, apps: map[string]*App{}}
}

// Open returns the app of root, building it the first time the root is named.
// The build holds the registry's lock: opening a project applies that project's
// environment files to the process, so two projects must not open at once, and
// two clients that name the same new root in one moment get one app, not two.
func (r *Registry) Open(root string) (*App, error) {
	return r.OpenWith(root, nil)
}

// OpenWith returns the app of root like Open does, but builds it over the
// base options a caller amends first. A project that is open already ignores
// the amendment: its configuration, MCP servers included, was settled when it
// was built, and a rebuild would move the prefix under a running client.
func (r *Registry) OpenWith(root string, amend func(*Options)) (*App, error) {
	abs, err := resolveProject(root)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if application, ok := r.apps[abs]; ok {
		return application, nil
	}

	opts := r.base
	opts.Root = abs
	if amend != nil {
		amend(&opts)
	}

	application, err := New(opts)
	if err != nil {
		return nil, err
	}
	r.apps[abs] = application
	r.order = append(r.order, abs)

	return application, nil
}

// Adopt registers an app the server built before the registry had it: a client
// that names that root then addresses the app that is already running, and not a
// second one built over the same directory.
func (r *Registry) Adopt(application *App) {
	r.mu.Lock()
	defer r.mu.Unlock()

	root := application.Root()
	if _, ok := r.apps[root]; ok {
		return
	}
	r.apps[root] = application
	r.order = append(r.order, root)
}

// Roots lists the roots the registry has opened, oldest first.
func (r *Registry) Roots() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append([]string(nil), r.order...)
}

// SetProject implements the project command of a server that runs many projects:
// the directory is opened beside the projects that are already running, and the
// caller addresses its own commands to it from then on. Nothing is taken away
// from a project another window is reading.
func (r *Registry) SetProject(path string) (json.RawMessage, error) {
	application, err := r.Open(path)
	if err != nil {
		return nil, err
	}
	proj := application.current()

	return projectReport(proj.root, proj, application.Agent.Model().ID)
}

// Rename moves an app that changed its project directory in place: the root it
// left stops naming this app, so a client that keeps addressing the directory
// that was left is no longer answered by a project that moved away from it.
func (r *Registry) Rename(oldRoot, newRoot string) {
	oldRoot, newRoot = canonicalRoot(oldRoot), canonicalRoot(newRoot)
	if oldRoot == newRoot {
		return
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	application, ok := r.apps[oldRoot]
	if !ok {
		return
	}

	delete(r.apps, oldRoot)
	r.apps[newRoot] = application
	for i, root := range r.order {
		if root == oldRoot {
			r.order[i] = newRoot

			break
		}
	}
}

// Switcher returns the project commands of one running project: its picker opens
// on that project's siblings, and a switch it makes opens the picked directory
// beside every project the server already runs.
func (r *Registry) Switcher(root string) *ProjectSwitch {
	return &ProjectSwitch{reg: r, root: canonicalRoot(root)}
}

// ListProjects implements the picker command of one project: the listing opens
// on the siblings of that project, and every root this process holds open is
// marked, not one active project.
func (s *ProjectSwitch) ListProjects(path string) (json.RawMessage, error) {
	roots := s.reg.Roots()
	open := make(map[string]bool, len(roots))
	for _, root := range roots {
		open[root] = true
	}
	globalDir, _ := config.DefaultPaths(s.root)

	return projectList(s.root, path, globalDir, open)
}

// SetProject implements the switch command of one project: the directory picked
// is opened beside the projects that are running, and the client addresses its
// own commands to it from the answer on.
func (s *ProjectSwitch) SetProject(path string) (json.RawMessage, error) {
	return s.reg.SetProject(path)
}

// ForgetProject implements the forget command of one project: the row leaves the
// recent-project list of the install this project reads its picker from. A
// project the process holds open is refused: the list is the history of where the
// user has worked, and the row of a project standing open would return on the
// next switch and read as a bug.
func (s *ProjectSwitch) ForgetProject(path string) (json.RawMessage, error) {
	root, err := filepath.Abs(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}
	for _, open := range s.reg.Roots() {
		if open == root {
			return nil, fmt.Errorf("%s is an open project of this server", root)
		}
	}
	globalDir, _ := config.DefaultPaths(s.root)

	return forgetProject(globalDir, path)
}

// Close releases every project the registry opened.
func (r *Registry) Close() error {
	r.mu.Lock()
	apps := make([]*App, 0, len(r.order))
	for _, root := range r.order {
		apps = append(apps, r.apps[root])
	}
	r.mu.Unlock()

	var firstErr error
	for _, application := range apps {
		if err := application.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}

// canonicalRoot is the name one project is keyed by, the same way the transport
// keys it: absolute and cleaned.
func canonicalRoot(root string) string {
	abs, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return root
	}

	return abs
}
