package config

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/kryoz/ksh/internal/lsp"
)

// LSPFile is the on-disk shape of the language server section of config.json.
// Durations are milliseconds, which is what hand-written JSON reads as.
type LSPFile struct {
	Enabled    *bool             `json:"enabled"`
	Servers    map[string]Server `json:"servers"`
	Settle     *LSPSettle        `json:"settle"`
	Check      *LSPSettle        `json:"check"`
	Timeouts   *LSPTimeouts      `json:"timeouts"`
	MaxPerFile int               `json:"maxPerFile"`
}

// Server is one configured language server.
type Server struct {
	Name        string   `json:"name"`
	Language    string   `json:"language"`
	Command     string   `json:"command"`
	Args        []string `json:"args"`
	Extensions  []string `json:"extensions"`
	RootMarkers []string `json:"rootMarkers"`
}

// LSPSettle is one readiness bound.
type LSPSettle struct {
	WindowMs   int `json:"windowMs"`
	DeadlineMs int `json:"deadlineMs"`
	AbsoluteMs int `json:"absoluteMs"`
}

// LSPTimeouts are the lifecycle bounds of a server process.
type LSPTimeouts struct {
	InitializeMs int `json:"initializeMs"`
	ShutdownMs   int `json:"shutdownMs"`
	IdleMs       int `json:"idleMs"`
}

// LSPSection is the shape of a config file, narrowed to the language server
// section.
type LSPSection struct {
	LSP LSPFile `json:"lsp"`
}

// LoadLSPSection reads the section of one config file. A file without it
// yields an empty section, which is how a project leaves the global settings
// alone.
func LoadLSPSection(path string) (LSPFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return LSPFile{}, nil
	}
	if err != nil {
		return LSPFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section LSPSection
	if err := json.Unmarshal(data, &section); err != nil {
		return LSPFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.LSP, nil
}

// expandConfigValue resolves a "$NAME" reference against the environment, so a
// secret stays out of the file.
func expandConfigValue(value string) string {
	return os.Expand(value, os.Getenv)
}

// LoadLSP merges the language server sections of the config files in order,
// over the built-in defaults. Later files win field by field, and a field the
// files never mention keeps its default: writing {"lsp":{"maxPerFile":20}}
// changes the cap and leaves everything else as it was.
func LoadLSP(paths ...string) (lsp.Config, error) {
	merged := lsp.DefaultConfig()

	for _, path := range paths {
		file, err := LoadLSPSection(path)
		if err != nil {
			return merged, err
		}
		if file.isEmpty() {
			continue
		}

		merged = mergeLSP(merged, file)
	}

	return merged, nil
}

// isEmpty reports a section with nothing in it.
func (f LSPFile) isEmpty() bool {
	return f.Enabled == nil && f.Servers == nil && f.Settle == nil && f.Check == nil &&
		f.Timeouts == nil && f.MaxPerFile == 0
}

// mergeLSP applies one file's section over the configuration built so far.
func mergeLSP(into lsp.Config, file LSPFile) lsp.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.MaxPerFile > 0 {
		into.MaxPerFile = file.MaxPerFile
	}
	if file.Timeouts != nil {
		into.Timeouts.Initialize = duration(file.Timeouts.InitializeMs, into.Timeouts.Initialize)
		into.Timeouts.Shutdown = duration(file.Timeouts.ShutdownMs, into.Timeouts.Shutdown)
		into.Timeouts.Idle = duration(file.Timeouts.IdleMs, into.Timeouts.Idle)
	}
	if file.Settle != nil {
		into.Settle = mergeLSPSettle(into.Settle, *file.Settle)
	}
	if file.Check != nil {
		into.CheckSettle = mergeLSPSettle(into.CheckSettle, *file.Check)
	}

	if len(file.Servers) > 0 {
		if into.Servers == nil {
			into.Servers = map[string]lsp.ServerDef{}
		}
		// A named key replaces the built-in server of the same key; the rest of
		// the set survives, so adding one language does not drop the others.
		for key, server := range file.Servers {
			into.Servers[key] = lsp.ServerDef{
				Name:        server.Name,
				Language:    server.Language,
				Command:     server.Command,
				Args:        server.Args,
				Extensions:  server.Extensions,
				RootMarkers: server.RootMarkers,
			}
		}
	}

	return into
}

// mergeLSPSettle applies configured bounds over the ones collected so far.
func mergeLSPSettle(into lsp.Settle, file LSPSettle) lsp.Settle {
	into.Window = duration(file.WindowMs, into.Window)
	into.Deadline = duration(file.DeadlineMs, into.Deadline)
	into.Absolute = duration(file.AbsoluteMs, into.Absolute)

	return into
}

// duration converts a configured millisecond count, keeping the previous value
// when the field is absent.
func duration(milliseconds int, previous time.Duration) time.Duration {
	if milliseconds <= 0 {
		return previous
	}

	return time.Duration(milliseconds) * time.Millisecond
}
