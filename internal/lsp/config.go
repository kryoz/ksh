package lsp

import (
	"sort"
	"strings"
	"time"
)

// ServerDef is one configured language server: how to start it and which files
// it owns.
type ServerDef struct {
	// Name identifies the server in reports and logs.
	Name string
	// Language is the LSP languageId sent in didOpen.
	Language string
	// Command is the executable, resolved through PATH.
	Command string
	// Args are passed to the command verbatim.
	Args []string
	// Extensions are the file suffixes this server owns, dot included.
	Extensions []string
	// RootMarkers stop the walk upward: the directory holding the first one
	// becomes the server's workspace root. Without a marker the file's own
	// directory is used, which is the narrowest safe root.
	RootMarkers []string
}

// Timeouts bound the lifecycle calls. They are configuration, not constants,
// because a slow local model box and a laptop disagree about what is slow.
type Timeouts struct {
	// Initialize bounds the handshake, the slowest call: gopls loads modules.
	Initialize time.Duration
	// Shutdown bounds shutdown and the grace period before the kill.
	Shutdown time.Duration
	// Idle is how long a server may go unused before it is stopped.
	Idle time.Duration
}

// Settle bounds the readiness wait after a document sync.
type Settle struct {
	// Poll is how often the publish stamp is read.
	Poll time.Duration
	// Window is the quiet period that counts as settled.
	Window time.Duration
	// Deadline is the normal upper bound of one wait.
	Deadline time.Duration
	// Absolute is the hard bound, past which the wait ends with what it has.
	Absolute time.Duration
}

// Config is the LSP section of the harness configuration.
type Config struct {
	// Enabled gates the whole feature. It is on by default: starting a server
	// runs project binaries, so a project that does not want them turns it off.
	Enabled bool
	// Servers maps a language key to its server. An empty map means Defaults.
	Servers map[string]ServerDef
	// Timeouts holds the lifecycle bounds; zero fields take DefaultTimeouts.
	Timeouts Timeouts
	// Settle bounds the post-edit readiness wait.
	Settle Settle
	// CheckSettle bounds the shorter wait used inside an edit tool result.
	CheckSettle Settle
	// MaxPerFile caps the diagnostics rendered for one file; the rest are
	// counted into an "N more" line.
	MaxPerFile int
}

// Defaults are the servers the harness knows out of the box. A server is only
// started when its command is in PATH, so shipping all of them costs nothing.
func Defaults() map[string]ServerDef {
	return map[string]ServerDef{
		"go": {
			Name:        "gopls",
			Language:    "go",
			Command:     "gopls",
			Extensions:  []string{".go"},
			RootMarkers: []string{"go.mod", "go.work"},
		},
		"typescript": {
			Name:        "typescript-language-server",
			Language:    "typescript",
			Command:     "typescript-language-server",
			Args:        []string{"--stdio"},
			Extensions:  []string{".ts", ".tsx", ".mts", ".cts"},
			RootMarkers: []string{"package.json", "tsconfig.json", "jsconfig.json"},
		},
		"javascript": {
			Name:        "typescript-language-server",
			Language:    "javascript",
			Command:     "typescript-language-server",
			Args:        []string{"--stdio"},
			Extensions:  []string{".js", ".jsx", ".mjs", ".cjs"},
			RootMarkers: []string{"package.json", "jsconfig.json"},
		},
		"python": {
			Name:        "pyright",
			Language:    "python",
			Command:     "pyright-langserver",
			Args:        []string{"--stdio"},
			Extensions:  []string{".py", ".pyi"},
			RootMarkers: []string{"pyproject.toml", "setup.py", "requirements.txt"},
		},
		"rust": {
			Name:        "rust-analyzer",
			Language:    "rust",
			Command:     "rust-analyzer",
			Extensions:  []string{".rs"},
			RootMarkers: []string{"Cargo.toml"},
		},
	}
}

// DefaultTimeouts are the lifecycle bounds: a language server is a heavy
// process, so it is started once and kept warm.
func DefaultTimeouts() Timeouts {
	return Timeouts{
		Initialize: 20 * time.Second,
		Shutdown:   3 * time.Second,
		Idle:       5 * time.Minute,
	}
}

// DefaultSettle is the readiness bound for an explicit diagnostics query.
func DefaultSettle() Settle {
	return Settle{
		Poll:     25 * time.Millisecond,
		Window:   300 * time.Millisecond,
		Deadline: 5 * time.Second,
		Absolute: 12 * time.Second,
	}
}

// DefaultCheckSettle is the readiness bound used inside an edit: the model is
// waiting on the tool result, so the wait is cut roughly in half and a slow
// server reports what it has already found instead of stalling the turn.
func DefaultCheckSettle() Settle {
	return Settle{
		Poll:     20 * time.Millisecond,
		Window:   150 * time.Millisecond,
		Deadline: 2 * time.Second,
		Absolute: 4 * time.Second,
	}
}

// DefaultConfig returns the configuration an unconfigured harness runs with.
func DefaultConfig() Config {
	return Config{
		Enabled:     true,
		Servers:     Defaults(),
		Timeouts:    DefaultTimeouts(),
		Settle:      DefaultSettle(),
		CheckSettle: DefaultCheckSettle(),
		MaxPerFile:  40,
	}
}

// withDefaults fills the zero fields of a partial configuration.
func (c Config) withDefaults() Config {
	defaults := DefaultConfig()

	if c.Servers == nil {
		c.Servers = defaults.Servers
	}
	if c.Timeouts.Initialize <= 0 {
		c.Timeouts.Initialize = defaults.Timeouts.Initialize
	}
	if c.Timeouts.Shutdown <= 0 {
		c.Timeouts.Shutdown = defaults.Timeouts.Shutdown
	}
	if c.Timeouts.Idle <= 0 {
		c.Timeouts.Idle = defaults.Timeouts.Idle
	}
	if c.Settle.Poll <= 0 {
		c.Settle = mergeSettle(c.Settle, defaults.Settle)
	}
	if c.CheckSettle.Poll <= 0 {
		c.CheckSettle = mergeSettle(c.CheckSettle, defaults.CheckSettle)
	}
	if c.MaxPerFile <= 0 {
		c.MaxPerFile = defaults.MaxPerFile
	}

	return c
}

// withDefaults fills the zero fields of a settle bound from the standard ones.
func (s Settle) withDefaults() Settle {
	return mergeSettle(s, DefaultSettle())
}

// mergeSettle fills the zero fields of a settle bound from a fallback.
func mergeSettle(given, fallback Settle) Settle {
	if given.Poll <= 0 {
		given.Poll = fallback.Poll
	}
	if given.Window <= 0 {
		given.Window = fallback.Window
	}
	if given.Deadline <= 0 {
		given.Deadline = fallback.Deadline
	}
	if given.Absolute <= 0 {
		given.Absolute = fallback.Absolute
	}

	return given
}

// ServerFor returns the server definition owning a file extension. Iteration
// is by map key, so a file claimed by two servers resolves to the same one on
// every run.
func (c Config) ServerFor(ext string) (ServerDef, bool) {
	if ext == "" {
		return ServerDef{}, false
	}

	for _, key := range sortedServerKeys(c.Servers) {
		def := c.Servers[key]
		for _, candidate := range def.Extensions {
			if strings.EqualFold(candidate, ext) {
				return def, true
			}
		}
	}

	return ServerDef{}, false
}

// sortedServerKeys returns the map keys in lexicographic order.
func sortedServerKeys(servers map[string]ServerDef) []string {
	keys := make([]string, 0, len(servers))
	for key := range servers {
		keys = append(keys, key)
	}
	sort.Strings(keys)

	return keys
}
