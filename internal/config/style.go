package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/prompt"
)

// PromptStyleKey is the config key that names the change style of a project:
// restrained keeps the smallest correct change, creative builds the solution
// that solves the task well. The prompt compiler reads it, the /style command
// writes it.
const PromptStyleKey = "promptStyle"

// PromptStyleSection is the shape of a config file, narrowed to the key.
type PromptStyleSection struct {
	PromptStyle string `json:"promptStyle"`
}

// LoadPromptStyle reads the change style from the config files in order. The
// last file that names one wins, which is how a project overrides the global
// setting. An empty or unknown name is restrained, the default of every
// project, so a broken value degrades to the default instead of failing the
// start.
func LoadPromptStyle(paths ...string) (string, error) {
	style := ""
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading config %s: %w", path, err)
		}

		var section PromptStyleSection
		if err := json.Unmarshal(data, &section); err != nil {
			return "", fmt.Errorf("parsing config %s: %w", path, err)
		}
		if name := strings.TrimSpace(section.PromptStyle); name != "" && prompt.ValidStyle(name) {
			style = strings.ToLower(name)
		}
	}

	return style, nil
}

// WritePromptStyle stores the change style in one config file. Every other key
// of the file is kept, so a hand-edited config survives the command that
// touches one key of it.
// An empty or restrained style removes the
// key: restrained is the default, and a stored default would only shadow the
// global one.
func WritePromptStyle(path, style string) error {
	name := strings.ToLower(strings.TrimSpace(style))
	if !prompt.ValidStyle(name) {
		return fmt.Errorf("unknown change style %q: known styles: %s", style, strings.Join(prompt.Styles(), ", "))
	}

	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &fields); err != nil {
			return fmt.Errorf("parsing config %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading config %s: %w", path, err)
	}

	if name == "" || name == prompt.StyleRestrained {
		delete(fields, PromptStyleKey)
	} else {
		value, err := json.Marshal(name)
		if err != nil {
			return fmt.Errorf("encoding %s: %w", PromptStyleKey, err)
		}
		fields[PromptStyleKey] = value
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config %s: %w", path, err)
	}
	out = append(out, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating the config directory of %s: %w", path, err)
	}

	return writeConfigAtomic(path, out)
}
