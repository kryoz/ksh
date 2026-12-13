package config_test

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/mcp"
)

func TestLoadMCP(t *testing.T) {
	// t.Setenv forbids t.Parallel.

	cases := []struct {
		name    string
		global  string
		project string
		env     string
		wantErr bool
		check   func(t *testing.T, cfg mcp.Config)
	}{
		{
			name: "no files leaves the feature on with no servers",
			check: func(t *testing.T, cfg mcp.Config) {
				if !cfg.Enabled {
					t.Fatal("Enabled = false, want the feature on by default")
				}
				if len(cfg.Servers) != 0 {
					t.Fatalf("Servers = %v, want none declared", cfg.Servers)
				}
			},
		},
		{
			name:   "the environment switch turns the feature off",
			env:    "0",
			global: `{"mcp":{"servers":{"pg":{"command":"pg-mcp"}}}}`,
			check: func(t *testing.T, cfg mcp.Config) {
				if cfg.Enabled {
					t.Fatal("Enabled = true, want the environment switch to win")
				}
			},
		},
		{
			name:   "a global server is read whole",
			global: `{"mcp":{"servers":{"pg":{"command":"node","args":["server.js"],"gate":["pg_isready"],"tools":["query"],"env":{"PG_CONN_HOST":"db"}}}}}`,
			check: func(t *testing.T, cfg mcp.Config) {
				server, ok := cfg.Servers["pg"]
				if !ok {
					t.Fatalf("Servers = %v, want pg", cfg.Servers)
				}
				if server.Name != "pg" || server.Command != "node" || server.Gate[0] != "pg_isready" {
					t.Fatalf("server = %+v, want the declared command, name and gate", server)
				}
				if server.Env["PG_CONN_HOST"] != "db" || server.Tools[0] != "query" {
					t.Fatalf("server = %+v, want the declared env and allowlist", server)
				}
			},
		},
		{
			name:    "a project adds a server and keeps the global one",
			global:  `{"mcp":{"servers":{"pg":{"command":"pg-mcp"}}}}`,
			project: `{"mcp":{"servers":{"prom":{"command":"prom-mcp"}}}}`,
			check: func(t *testing.T, cfg mcp.Config) {
				if len(cfg.Servers) != 2 {
					t.Fatalf("Servers = %v, want both servers declared", cfg.Servers)
				}
			},
		},
		{
			name:    "a project overrides one field of a global server",
			global:  `{"mcp":{"servers":{"pg":{"command":"pg-mcp","args":["a"],"env":{"PG_DBS":"RU"}}}}}`,
			project: `{"mcp":{"servers":{"pg":{"command":"pg-mcp-dev","env":{"PG_DBS":"BY"}}}}}`,
			check: func(t *testing.T, cfg mcp.Config) {
				server := cfg.Servers["pg"]
				if server.Command != "pg-mcp-dev" {
					t.Fatalf("Command = %q, want the project value", server.Command)
				}
				if len(server.Args) != 1 || server.Args[0] != "a" {
					t.Fatalf("Args = %v, want the global command line kept", server.Args)
				}
				if server.Env["PG_DBS"] != "BY" {
					t.Fatalf("Env = %v, want the project value", server.Env)
				}
			},
		},
		{
			name:   "timeouts are read as milliseconds",
			global: `{"mcp":{"timeouts":{"callMs":1500,"gateMs":250},"maxResultBytes":1024}}`,
			check: func(t *testing.T, cfg mcp.Config) {
				if cfg.Timeouts.Call.Milliseconds() != 1500 || cfg.Timeouts.Gate.Milliseconds() != 250 {
					t.Fatalf("Timeouts = %+v, want the declared bounds", cfg.Timeouts)
				}
				if cfg.MaxResultBytes != 1024 {
					t.Fatalf("MaxResultBytes = %d, want 1024", cfg.MaxResultBytes)
				}
			},
		},
		{
			name:    "a broken section is reported",
			project: `{"mcp":{"servers": `,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// t.Setenv forbids t.Parallel.
			dir := t.TempDir()
			global, project := filepath.Join(dir, "global.json"), filepath.Join(dir, "project.json")
			if tc.global != "" {
				write(t, dir, "global.json", tc.global)
			}
			if tc.project != "" {
				write(t, dir, "project.json", tc.project)
			}
			t.Setenv(config.EnvMCPEnabled, tc.env)

			cfg, err := config.LoadMCP(global, project)
			if tc.wantErr {
				if err == nil {
					t.Fatal("LoadMCP() error = nil, want a parse failure")
				}

				return
			}
			if err != nil {
				t.Fatalf("LoadMCP() error = %v", err)
			}
			tc.check(t, cfg)
		})
	}
}

func TestLoadMCPExpandsEnvironmentReferences(t *testing.T) {
	// t.Setenv forbids t.Parallel.

	dir := t.TempDir()
	write(t, dir, "global.json", `{"mcp":{"servers":{"pg":{"command":"node","args":["$FAKE_MCP_HOME/server.js"],"env":{"HOME_DIR":"$FAKE_MCP_HOME"}}}}}`)
	t.Setenv(config.EnvMCPEnabled, "")
	t.Setenv("FAKE_MCP_HOME", "/opt/mcp")

	cfg, err := config.LoadMCP(filepath.Join(dir, "global.json"))
	if err != nil {
		t.Fatalf("LoadMCP() error = %v", err)
	}
	server := cfg.Servers["pg"]
	if server.Args[0] != "/opt/mcp/server.js" {
		t.Fatalf("Args = %v, want the reference expanded", server.Args)
	}
	if server.Env["HOME_DIR"] != "/opt/mcp" {
		t.Fatalf("Env = %v, want the reference expanded", server.Env)
	}
}
