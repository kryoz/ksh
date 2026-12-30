package mcp

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/kryoz/ksh/internal/tools"
)

// Manager owns the MCP servers of one project. It starts them at the project
// build, hands their tools to the registry, and stops them when the project is
// left. The tool set is read once and never re-read: the tool schema is part of
// the cached prompt prefix, so a server that changes its list mid-session is
// picked up by the next session, not by the running one.
type Manager struct {
	root   string
	config Config

	servers []*server
	tools   []*Tool
	report  []string
	started bool
}

// NewManager prepares the servers of a project. Nothing is started here: the
// project build is the point where a session decides its tool set.
func NewManager(root string, config Config) *Manager {
	config.Timeouts = config.Timeouts.resolve()

	return &Manager{root: root, config: config}
}

// Enabled reports whether the feature is on and has servers to run.
func (m *Manager) Enabled() bool {
	return m.config.Enabled && len(m.config.Servers) > 0
}

// Start launches every configured server. A server that cannot start is
// reported and dropped: the session runs on the tools that did come up, because
// a missing VPN is not a reason to refuse the whole project.
func (m *Manager) Start(ctx context.Context) {
	if m.started || !m.Enabled() {
		return
	}
	m.started = true

	for _, name := range m.config.Names() {
		def := m.config.Servers[name]
		srv := &server{def: def, root: m.root, timeouts: m.config.Timeouts}
		if err := srv.start(ctx); err != nil {
			m.report = append(m.report, fmt.Sprintf("mcp server %q skipped: %v", name, err))
			continue
		}
		m.servers = append(m.servers, srv)
		for _, def := range srv.tools {
			m.tools = append(m.tools, NewTool(srv, def, m.config.MaxResultBytes))
		}
	}
}

// Register puts the server tools into the registry and returns the lines that
// name what it refused to add: a name a harness tool already owns stays with the
// harness tool.
func (m *Manager) Register(registry *tools.Registry) []string {
	skipped := []string{}
	seen := map[string]bool{}

	for _, tool := range m.tools {
		if seen[tool.Name()] {
			skipped = append(skipped, fmt.Sprintf("mcp tool %s skipped: a server of this project already offers it", tool.Name()))
			continue
		}
		if _, taken := registry.Get(tool.Name()); taken {
			skipped = append(skipped, fmt.Sprintf("mcp tool %s skipped: the harness has a tool of that name", tool.Name()))
			seen[tool.Name()] = true

			continue
		}
		seen[tool.Name()] = true
		registry.Add(tool)
	}

	m.report = append(m.report, skipped...)

	return skipped
}

// Tools returns the adapted tools of the started servers.
func (m *Manager) Tools() []*Tool {
	out := make([]*Tool, len(m.tools))
	copy(out, m.tools)

	return out
}

// Report is what the user has to know about the servers: which were skipped and
// why. It is printed, never sent to the model.
func (m *Manager) Report() []string {
	out := make([]string, len(m.report))
	copy(out, m.report)

	return out
}

// Note is the tooling-layer guidance of the feature: the model learns which
// servers its prefixed tools talk to and what an unreachable endpoint means.
// It is built from the configuration, so it is the same bytes every turn.
func (m *Manager) Note() string {
	if !m.Enabled() {
		return ""
	}

	names := make([]string, 0, len(m.servers))
	for _, srv := range m.servers {
		names = append(names, srv.def.Name)
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)

	return "External tools run as MCP servers: " + strings.Join(names, ", ") +
		". Their names are prefixed with the server name. A tool of a server that is not listed " +
		"was skipped at session start, and a call that reports an unreachable endpoint means the " +
		"network path to it is down: say so to the user and stop, do not retry in a loop."
}

// Close stops every server process of the project.
func (m *Manager) Close() error {
	first := error(nil)
	for _, srv := range m.servers {
		if err := srv.close(); err != nil && first == nil {
			first = err
		}
	}
	m.servers = nil
	m.tools = nil

	return first
}
