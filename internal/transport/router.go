package transport

import (
	"context"
	"errors"
	"path/filepath"
	"sync"

	"github.com/kryoz/ksh/internal/protocol"
)

// ErrNoProject is the refusal of a command that names no project on a server
// that was started with none.
var ErrNoProject = errors.New("no project is open: this command must name one")

// errEmptyProject is the failure of an opener that answered with no project.
var errEmptyProject = errors.New("the project opener returned no project")

// Project is one running project of a multiplexing server: the dispatcher that
// answers for it and the event fan-out of the agent that runs on it.
type Project struct {
	Root       string
	Dispatcher *Dispatcher
	Hub        *Hub
}

// ProjectOpener builds the project of one root. It is the serve layer's job: the
// transport knows how to route a command to a project, not how to read the .ksh
// directory of one. The root it is given is canonical.
type ProjectOpener func(ctx context.Context, root string) (*Project, error)

// build is one project opening in progress.
type build struct {
	done chan struct{}
	proj *Project
	err  error
}

// Router serves many projects of one process. A command carries the root it is
// addressed to, and the router answers it with the dispatcher of that project,
// opening the project when no command named it before. A client reads the events
// of one project from that project's own hub, so two windows of two projects
// never share a stream. The root a command is answered on is canonical, and the
// router writes it onto every event the command produces.
type Router struct {
	// ctx is the life of the server: a project opened for one request lives
	// beyond it, and the event fan-out of that project must not end with the
	// request that opened it.
	ctx  context.Context
	open ProjectOpener
	def  string

	mu sync.Mutex
	// by maps a canonical root to the project that runs on it.
	by map[string]*Project
	// opening holds the roots whose project is being built right now, so that a
	// client naming one of them waits for that build instead of starting a
	// second copy of the same project.
	opening map[string]*build
}

// NewRouter returns a router whose projects are built by open on demand and live
// as long as ctx. def is the root of the project the server opened at start,
// which is what a command with an empty project field is answered by.
func NewRouter(ctx context.Context, def string, open ProjectOpener) *Router {
	return &Router{
		ctx:     ctx,
		open:    open,
		def:     canonicalRoot(def),
		by:      map[string]*Project{},
		opening: map[string]*build{},
	}
}

// Seed registers a project the server built at start, so the router answers for
// that root with it instead of opening a second app beside the running one.
func (r *Router) Seed(proj *Project) {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.by[canonicalRoot(proj.Root)] = proj
}

// Relocate moves a project that changed the directory it runs on: a client that
// owns the process switches in place, and the router has to stop answering for
// the root that was left, or a window reading it is served another project.
func (r *Router) Relocate(oldRoot, newRoot string, proj *Project) {
	oldRoot, newRoot = canonicalRoot(oldRoot), canonicalRoot(newRoot)

	r.mu.Lock()
	defer r.mu.Unlock()

	delete(r.by, oldRoot)
	if r.def == oldRoot {
		r.def = newRoot
	}
	r.by[newRoot] = proj
}

// Resolve returns the canonical root a project field names, the root the
// transport stamps on the events of a command addressed to it.
func (r *Router) Resolve(root string) string {
	return r.resolve(root)
}

// Dispatch answers one command against the project it names. A project no
// command named before is opened for this one; a project that will not open is
// the command's failure, and the code names which.
func (r *Router) Dispatch(ctx context.Context, cmd protocol.Command, sink EventSink) (any, string, string) {
	proj, err := r.project(r.resolve(cmd.Project))
	if err != nil {
		code := "open_project_failed"
		if errors.Is(err, ErrNoProject) {
			code = "no_project"
		}

		return nil, code, err.Error()
	}

	// The events a command produces belong to the project that answered it, and
	// the client's own spelling of the root is no name for it.
	if sink != nil {
		inner, root := sink, proj.Root
		sink = func(event protocol.Event) {
			event.Project = root
			inner(event)
		}
	}

	return proj.Dispatcher.Dispatch(ctx, cmd, sink)
}

// Subscribe returns the event stream of one project, opening it when the client
// names a project the server has not opened yet: a window that opens with a
// project in its address starts that project.
func (r *Router) Subscribe(root string) (*Subscription, error) {
	proj, err := r.project(r.resolve(root))
	if err != nil {
		return nil, err
	}

	return proj.Hub.Subscribe(), nil
}

// resolve turns the project field of a command into a root: an empty field names
// the project the server started on.
func (r *Router) resolve(root string) string {
	if root == "" {
		return r.def
	}

	return canonicalRoot(root)
}

// project returns the project of root, building it once. The lock guards the
// maps and nothing else: a build reads configuration, opens a session and starts
// language and MCP servers, so it runs with the lock released - held here, one
// opening would stop the commands and the new streams of every other project for
// its whole length. Clients that name one new root at the same moment share the
// build; the opener gets the life of the server, not the context of the command
// that asked.
func (r *Router) project(root string) (*Project, error) {
	r.mu.Lock()

	if proj, ok := r.by[root]; ok {
		r.mu.Unlock()

		return proj, nil
	}
	if root == "" {
		r.mu.Unlock()

		return nil, ErrNoProject
	}
	if running, ok := r.opening[root]; ok {
		r.mu.Unlock()
		<-running.done

		return running.proj, running.err
	}

	running := &build{done: make(chan struct{})}
	r.opening[root] = running
	r.mu.Unlock()

	proj, err := r.open(r.ctx, root)
	if err == nil && proj == nil {
		err = errEmptyProject
	}

	// The opener is the one that knows the root it built on: a client that named
	// the project through a symlink is answered by the project already running on
	// the directory it points at, not by a second copy of it.
	key := root
	if err == nil {
		key = canonicalRoot(proj.Root)
	}

	r.mu.Lock()
	delete(r.opening, root)
	if err == nil {
		if existing, ok := r.by[key]; ok {
			proj = existing
		} else {
			r.by[key] = proj
		}
		r.by[root] = proj
	}
	r.mu.Unlock()

	running.proj, running.err = proj, err
	close(running.done)

	return proj, err
}

// canonicalRoot is the name one project is keyed by: absolute and cleaned, the
// same way the app resolves a project root, so every spelling of one directory
// addresses one project. A root reached through a symlink is a second project:
// the app resolves no links, and the router keys by what it is given.
func canonicalRoot(root string) string {
	if root == "" {
		return ""
	}

	abs, err := filepath.Abs(filepath.Clean(root))
	if err != nil {

		return root
	}

	return abs
}
