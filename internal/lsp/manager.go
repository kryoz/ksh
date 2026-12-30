package lsp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ErrDisabled means the feature is switched off by configuration. Callers
// treat it as "no check", never as a failure.
var ErrDisabled = errors.New("language server checks are disabled")

// ErrClosedManager means the manager was closed while a check was starting.
var ErrClosedManager = errors.New("language server manager is closed")

// ErrNoServer means no configured language server owns the file. It is
// distinct from ErrDisabled: the feature works, this file is simply not its
// business.
var ErrNoServer = errors.New("no language server is configured for this file")

// Manager owns the language servers of one project: it maps a file to a
// server, starts servers on first use, and stops them when they go idle.
type Manager struct {
	root   string
	config Config
	// env is the environment of the project, given to every server the manager
	// starts. See Server.env.
	env []string

	mu      sync.Mutex
	servers map[string]*Server
	idle    chan struct{}
	closed  bool
	// failures remembers why a server refused to start, so a missing binary
	// costs one start attempt for the session, not one per edited file.
	failures map[string]error
}

// NewManager returns a manager for one project root.
func NewManager(root string, config Config) *Manager {
	m := &Manager{
		root:    root,
		config:  config.withDefaults(),
		servers: map[string]*Server{},
		idle:    make(chan struct{}),
	}
	go m.reapIdle()

	return m
}

// WithEnv gives the language servers the environment of the project the manager
// runs on and returns the manager. A project that runs beside other projects
// keeps its env files as data, so a server started later, long after the build,
// still starts with them.
func (m *Manager) WithEnv(env []string) *Manager {
	m.env = env

	return m
}

// Config returns the effective configuration.
func (m *Manager) Config() Config { return m.config }

// Enabled reports whether checks can run at all in this project.
func (m *Manager) Enabled() bool {
	return m.config.Enabled
}

// Check syncs one file to its language server, waits for the server to settle,
// and renders what it found. The second result is false when no server owns
// the file, which the caller reports as "no check", not as clean.
func (m *Manager) Check(ctx context.Context, path string, budget Settle) (string, bool, error) {
	if !m.Enabled() {
		return "", false, ErrDisabled
	}

	abs, rel, def, err := m.locate(path)
	if err != nil {
		if errors.Is(err, ErrDisabled) {
			return "", false, nil
		}

		return "", false, err
	}

	server, err := m.serverFor(ctx, def, abs)
	if err != nil {
		return "", true, err
	}

	text, err := os.ReadFile(abs)
	if err != nil {
		return "", true, fmt.Errorf("reading %s for the language server: %w", rel, err)
	}

	version, err := server.Open(ctx, abs, string(text))
	if err != nil {
		return "", true, err
	}

	report, fresh := server.Ready(ctx, abs, version, budget.withDefaults())

	return Render(rel, report, fresh, m.config.MaxPerFile), true, nil
}

// Cached renders the diagnostics already known for a file, without starting
// anything. It answers "what did the last check find".
func (m *Manager) Cached(path string) (string, bool, error) {
	if !m.Enabled() {
		return "", false, ErrDisabled
	}

	abs, rel, def, err := m.locate(path)
	if err != nil {
		if errors.Is(err, ErrDisabled) {
			return "", false, nil
		}

		return "", false, err
	}

	key := serverKey(def, m.rootFor(filepath.Dir(abs), def.RootMarkers))

	m.mu.Lock()
	server := m.servers[key]
	m.mu.Unlock()

	if server == nil {
		return "", true, nil
	}
	report, ok := server.Cached(abs)
	if !ok {
		return "", true, nil
	}

	return Render(rel, report, true, m.config.MaxPerFile), true, nil
}

// Close stops every server. It is safe to call twice.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()

		return nil
	}
	m.closed = true
	close(m.idle)
	servers := make([]*Server, 0, len(m.servers))
	for _, server := range m.servers {
		servers = append(servers, server)
	}
	m.mu.Unlock()

	var firstErr error
	for _, server := range servers {
		if err := server.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}

	return firstErr
}

// serverFor returns the running server for one definition, starting it once.
func (m *Manager) serverFor(ctx context.Context, def ServerDef, file string) (*Server, error) {
	root := m.rootFor(filepath.Dir(file), def.RootMarkers)
	key := serverKey(def, root)

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()

		return nil, ErrClosedManager
	}
	if broken, failed := m.failures[key]; failed {
		m.mu.Unlock()

		return nil, broken
	}
	server, ok := m.servers[key]
	m.mu.Unlock()
	if ok {
		return server, nil
	}

	fresh := newServer(def, root, def.Language, m.config.Timeouts, m.env)
	if err := fresh.start(ctx); err != nil {
		m.noteFailure(key, ctx, err)

		return nil, err
	}

	m.mu.Lock()
	if existing, raced := m.servers[key]; raced {
		m.mu.Unlock()
		_ = fresh.Close()

		return existing, nil
	}
	m.servers[key] = fresh
	m.mu.Unlock()

	return fresh, nil
}

// noteFailure remembers a server that refused to start, so the next edit does
// not pay for a second attempt. A start cut short by cancellation is not the
// server's fault and is not remembered.
func (m *Manager) noteFailure(key string, ctx context.Context, err error) {
	if ctx.Err() != nil {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	if m.failures == nil {
		m.failures = map[string]error{}
	}
	m.failures[key] = err
}

// locate resolves a path to its absolute and project-relative forms and finds
// the server that owns its extension.
func (m *Manager) locate(path string) (abs, rel string, def ServerDef, err error) {
	abs = path
	if !filepath.IsAbs(abs) {
		abs = filepath.Join(m.root, path)
	}
	abs = filepath.Clean(abs)
	rel = m.relative(abs)

	def, ok := m.config.ServerFor(strings.ToLower(filepath.Ext(abs)))
	if !ok {
		return abs, rel, def, fmt.Errorf("%w: %s", ErrNoServer, rel)
	}
	if !m.Enabled() {
		return abs, rel, def, ErrDisabled
	}

	return abs, rel, def, nil
}

// relative renders a path the way the model addresses files: relative to the
// project root when it is inside it.
func (m *Manager) relative(abs string) string {
	if rel, err := filepath.Rel(m.root, abs); err == nil && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != ".." {
		return rel
	}

	return abs
}

// rootFor walks upward from a directory to the first root marker. Falling back
// to the file's own directory keeps a server from loading a whole monorepo the
// model only touched once.
func (m *Manager) rootFor(dir string, markers []string) string {
	current := dir
	for {
		for _, marker := range markers {
			if _, err := os.Stat(filepath.Join(current, marker)); err == nil {
				return current
			}
		}

		parent := filepath.Dir(current)
		if parent == current || len(parent) < len(m.root) {
			return dir
		}
		current = parent
	}
}

// reapIdle stops servers nobody has used for the idle bound.
func (m *Manager) reapIdle() {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()

	for {
		select {
		case <-m.idle:
			return
		case <-ticker.C:
		}

		m.mu.Lock()
		stale := make([]*Server, 0, len(m.servers))
		for key, server := range m.servers {
			if server.Idle(m.config.Timeouts.Idle) {
				stale = append(stale, server)
				delete(m.servers, key)
			}
		}
		m.mu.Unlock()

		for _, server := range stale {
			_ = server.Close()
		}
	}
}

// serverKey identifies a running server: the same command serving the same
// workspace root is one process.
func serverKey(def ServerDef, root string) string {
	return def.Name + "|" + def.Language + "|" + root
}
