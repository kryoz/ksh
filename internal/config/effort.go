package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// ReasoningEffortKey is the config key that asks the endpoint for a thinking
// level. The model catalog names the effort of a model; this key overrides it
// for the project, and the runtime command overrides both for the session.
const ReasoningEffortKey = "reasoningEffort"

// ReasoningEffortSection is the shape of a config file, narrowed to the key.
type ReasoningEffortSection struct {
	ReasoningEffort string `json:"reasoningEffort"`
}

// LoadReasoningEffort reads the reasoning effort from the config files in order.
// The last file that names one wins, which is how a project overrides the global
// setting. An empty name is the effort switched off.
func LoadReasoningEffort(paths ...string) (string, error) {
	effort := ""

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading config %s: %w", path, err)
		}

		var section ReasoningEffortSection
		if err := json.Unmarshal(data, &section); err != nil {
			return "", fmt.Errorf("parsing config %s: %w", path, err)
		}
		if name := strings.TrimSpace(section.ReasoningEffort); name != "" {
			effort = name
		}
	}

	return effort, nil
}

// WriteReasoningEffort stores the effort in one config file. Every other key of
// the file is kept byte for byte, so a hand-edited config survives the command
// that touches one key of it. An empty effort removes the key: the project stops
// overriding the catalog value of the model, which is the effort switched off.
func WriteReasoningEffort(path, effort string) error {
	name := strings.TrimSpace(effort)
	if !provider.ValidEffort(name) {
		return fmt.Errorf("invalid effort %q: known efforts: %s", effort, effortNames())
	}

	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &fields); err != nil {
			return fmt.Errorf("parsing config %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading config %s: %w", path, err)
	}

	if name == "" {
		delete(fields, ReasoningEffortKey)
	} else {
		value, err := json.Marshal(name)
		if err != nil {
			return fmt.Errorf("encoding %s: %w", ReasoningEffortKey, err)
		}
		fields[ReasoningEffortKey] = value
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

// effortNames is the effort list in the words an error message shows.
func effortNames() string {
	return strings.Join(provider.Efforts(), ", ")
}
