package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/kryoz/ksh/internal/mcp"
)

// EnvMCPEnabled switches the MCP feature off without a config edit.
const EnvMCPEnabled = "KSH_MCP_ENABLED"

// MCPFile is the on-disk shape of the mcp section of config.json. Durations are
// milliseconds, matching the other sections.
type MCPFile struct {
	Enabled        *bool                `json:"enabled"`
	Servers        map[string]MCPServer `json:"servers"`
	Timeouts       *MCPTimeouts         `json:"timeouts"`
	MaxResultBytes int                  `json:"maxResultBytes"`
}

// MCPServer is one configured MCP server: the command that starts it, the
// environment it gets, the probe that has to pass, and the tool allowlist.
type MCPServer struct {
	Command string            `json:"command"`
	Args    []string          `json:"args"`
	Env     map[string]string `json:"env"`
	Gate    []string          `json:"gate"`
	Tools   []string          `json:"tools"`
}

// MCPTimeouts are the lifecycle bounds of a server process, in milliseconds.
type MCPTimeouts struct {
	InitializeMs int `json:"initializeMs"`
	CallMs       int `json:"callMs"`
	GateMs       int `json:"gateMs"`
	ShutdownMs   int `json:"shutdownMs"`
}

// MCPSection is the shape of a config file, narrowed to the MCP section.
type MCPSection struct {
	MCP MCPFile `json:"mcp"`
}

// LoadMCPSection reads the section of one config file. A file without it yields
// an empty section, which is how a project leaves the global servers alone.
func LoadMCPSection(path string) (MCPFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return MCPFile{}, nil
	}
	if err != nil {
		return MCPFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section MCPSection
	if err := json.Unmarshal(data, &section); err != nil {
		return MCPFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.MCP, nil
}

// LoadMCP merges the MCP sections of the config files in order, over the
// built-in defaults, then applies the environment overrides. A project adds its
// servers to the global ones and overrides a server of the same name field by
// field, which is how one installed extension serves many projects.
func LoadMCP(paths ...string) (mcp.Config, error) {
	merged := mcp.DefaultConfig()

	for _, path := range paths {
		file, err := LoadMCPSection(path)
		if err != nil {
			return merged, err
		}
		if file.isEmpty() {
			continue
		}

		merged = mergeMCP(merged, file)
	}

	return applyMCPEnv(merged), nil
}

// isEmpty reports a section with nothing in it.
func (f MCPFile) isEmpty() bool {
	return f.Enabled == nil && f.Servers == nil && f.Timeouts == nil && f.MaxResultBytes == 0
}

// mergeMCP applies one file's section over the configuration built so far.
func mergeMCP(into mcp.Config, file MCPFile) mcp.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.MaxResultBytes > 0 {
		into.MaxResultBytes = file.MaxResultBytes
	}
	if file.Timeouts != nil {
		into.Timeouts.Initialize = duration(file.Timeouts.InitializeMs, into.Timeouts.Initialize)
		into.Timeouts.Call = duration(file.Timeouts.CallMs, into.Timeouts.Call)
		into.Timeouts.Gate = duration(file.Timeouts.GateMs, into.Timeouts.Gate)
		into.Timeouts.Shutdown = duration(file.Timeouts.ShutdownMs, into.Timeouts.Shutdown)
	}
	for name, server := range file.Servers {
		if into.Servers == nil {
			into.Servers = map[string]mcp.ServerDef{}
		}
		into.Servers[name] = mergeMCPServer(into.Servers[name], name, server)
	}

	return into
}

// mergeMCPServer applies one file's server over the definition built so far.
// Command, gate and allowlist are replaced whole because a half-swapped command
// line is never what a project meant; env is merged key by key.
func mergeMCPServer(into mcp.ServerDef, name string, file MCPServer) mcp.ServerDef {
	into.Name = name
	if file.Command != "" {
		into.Command = expandConfigValue(file.Command)
	}
	if len(file.Args) > 0 {
		into.Args = expandArgs(file.Args)
	}
	if len(file.Gate) > 0 {
		into.Gate = expandArgs(file.Gate)
	}
	if len(file.Tools) > 0 {
		into.Tools = file.Tools
	}
	for key, value := range file.Env {
		if into.Env == nil {
			into.Env = map[string]string{}
		}
		into.Env[key] = expandConfigValue(value)
	}

	return into
}

// expandArgs resolves "$NAME" references in a command line against the
// environment, so a server installed under a home directory is written once.
func expandArgs(args []string) []string {
	out := make([]string, len(args))
	for i, arg := range args {
		out[i] = expandConfigValue(arg)
	}

	return out
}

// applyMCPEnv applies the environment override of the feature.
func applyMCPEnv(cfg mcp.Config) mcp.Config {
	if value := strings.TrimSpace(os.Getenv(EnvMCPEnabled)); value != "" {
		cfg.Enabled = truthy(value)
	}

	return cfg
}
