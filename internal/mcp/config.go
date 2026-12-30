// Package mcp speaks the Model Context Protocol over stdio and hands the tools
// an MCP server offers to the model as ordinary harness tools. A project
// declares its servers in .ksh/config.json, so an integration (a database
// reader, a metrics endpoint) is connected by configuration, not by a rebuild
// of the harness.
//
// The subset is the tools one: initialize, tools/list, tools/call. Resources,
// prompts, sampling and elicitation are refused, and a server that asks for
// them gets a method-not-found answer.
package mcp

import (
	"sort"
	"time"
)

// ProtocolVersion is the MCP revision the client speaks. It is a constant, not
// a config key: the harness implements exactly this revision.
const ProtocolVersion = "2025-06-18"

// ClientName and ClientVersion identify the harness in the initialize
// handshake, which is what a server logs and gates on.
const (
	ClientName    = "ksh"
	ClientVersion = "1"
)

// ServerDef is one configured MCP server: how to start it, which of its tools
// the model may see, and what has to hold for it to start at all.
type ServerDef struct {
	// Name identifies the server and prefixes the tools it reports.
	Name string
	// Command is the executable, resolved through PATH.
	Command string
	// Args are passed to the command verbatim.
	Args []string
	// Env adds variables to the process environment. A value of the form
	// "$NAME" is expanded by the config loader before it gets here.
	Env map[string]string
	// Gate is a probe command run before the server starts. A non-zero exit
	// skips the server for the session: this is how a tool that needs the
	// office VPN stays out of a session started without it.
	Gate []string
	// Tools allowlists the tool names as the server reports them. Empty means
	// every tool the server reports.
	Tools []string
}

// Timeouts bound the lifecycle calls of a server process.
type Timeouts struct {
	// Initialize bounds the handshake plus the first tools/list, which is the
	// slowest part of a start: a node server loads its modules there.
	Initialize time.Duration
	// Call bounds one tool call.
	Call time.Duration
	// Gate bounds the reachability probe.
	Gate time.Duration
	// Shutdown bounds the graceful exit before the process is killed.
	Shutdown time.Duration
}

// Config is the mcp section of the harness configuration.
type Config struct {
	// Enabled gates the whole feature. It is on by default: a server runs only
	// when a config file declares it, so an empty section costs nothing.
	Enabled bool
	// Servers maps a server name to its definition.
	Servers map[string]ServerDef
	// Timeouts holds the lifecycle bounds; zero fields take DefaultTimeouts.
	Timeouts Timeouts
	// MaxResultBytes caps one tool result before it enters the history, so a
	// server that answers with megabytes cannot buy them on every later turn.
	MaxResultBytes int
}

// DefaultConfig is the configuration of a machine with no servers declared.
func DefaultConfig() Config {
	return Config{
		Enabled:        true,
		Servers:        map[string]ServerDef{},
		Timeouts:       DefaultTimeouts(),
		MaxResultBytes: 200000,
	}
}

// DefaultTimeouts are the lifecycle bounds of a local stdio server.
func DefaultTimeouts() Timeouts {
	return Timeouts{
		Initialize: 15 * time.Second,
		Call:       60 * time.Second,
		Gate:       5 * time.Second,
		Shutdown:   3 * time.Second,
	}
}

// Names returns the configured server names in sorted order, so the start
// order and the tool list do not depend on map iteration.
func (c Config) Names() []string {
	names := make([]string, 0, len(c.Servers))
	for name := range c.Servers {
		names = append(names, name)
	}
	sort.Strings(names)

	return names
}

// resolve fills the zero bounds of a timeout set from the defaults, so a config
// that names one bound leaves the rest of them as they are.
func (t Timeouts) resolve() Timeouts {
	def := DefaultTimeouts()
	if t.Initialize <= 0 {
		t.Initialize = def.Initialize
	}
	if t.Call <= 0 {
		t.Call = def.Call
	}
	if t.Gate <= 0 {
		t.Gate = def.Gate
	}
	if t.Shutdown <= 0 {
		t.Shutdown = def.Shutdown
	}

	return t
}
