// Package config loads layered configuration: the model catalog, template
// variables, from the global and project directories.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/provider"
)

// keyCommandTimeout bounds one "!command" key source: a catalog load must not
// hang on a credential helper that stopped answering.
const keyCommandTimeout = 5 * time.Second

// modelKeyNames are the JSON keys a model entry is allowed to use. A key that
// is not on the list is a typo, and a typo here is invisible: the field reads
// as empty and the model fails at request time.
var modelKeyNames = []string{
	"default", "models", "id", "name", "provider", "baseURL", "apiKey", "apiKeyEnv",
	"contextWindow", "maxOutput", "promptCacheId", "temperature",
	"isDefault", "vision", "reasoning", "reasoningEffort", "thinkingFormat",
}

// strictModelFile decodes a catalog file and refuses keys it does not know.
// The check runs on the raw keys, not through the decoder: the decoder names
// the unknown key as a type error and quotes the JSON prefix, which buries the
// one thing the user needs, the key itself.
func strictModelFile(data []byte) (ModelFile, error) {
	var file ModelFile
	if err := json.Unmarshal(data, &file); err != nil {
		return file, err
	}

	known := map[string]bool{}
	for _, name := range modelKeyNames {
		known[name] = true
	}

	var document struct {
		Default string                       `json:"default"`
		Models  []map[string]json.RawMessage `json:"models"`
	}
	if err := json.Unmarshal(data, &document); err != nil {
		return file, err
	}

	keys := []string{}
	for _, entry := range document.Models {
		for key := range entry {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !known[key] {
			return file, fmt.Errorf("unknown key %q in a model entry; known keys: %s",
				key, strings.Join(modelKeyNames, ", "))
		}
	}

	return file, nil
}

// Catalog is an ordered model catalog with a default entry.
type Catalog struct {
	byID      map[string]provider.Model
	order     []string
	defaultID string
}

// ModelFile is the on-disk shape of models.json.
type ModelFile struct {
	Default string       `json:"default"`
	Models  []ModelEntry `json:"models"`
}

// ModelEntry is one catalog record. APIKey may reference an environment
// variable as "$NAME" or "${NAME}", or name a command as "!command" whose
// trimmed stdout is the key.
type ModelEntry struct {
	ID            string  `json:"id"`
	Name          string  `json:"name"`
	Provider      string  `json:"provider"`
	BaseURL       string  `json:"baseURL"`
	APIKey        string  `json:"apiKey"`
	APIKeyEnv     string  `json:"apiKeyEnv"`
	ContextWindow int     `json:"contextWindow"`
	MaxOutput     int     `json:"maxOutput"`
	PromptCacheID string  `json:"promptCacheId"`
	Temperature   float64 `json:"temperature"`
	IsDefault     bool    `json:"isDefault"`
	// Vision declares the model takes image input. Off when the key is absent.
	Vision bool `json:"vision"`
	// ReasoningEffort asks the endpoint for a thinking level: minimal, low,
	// medium or high. Empty sends no field, which is the endpoint's own default.
	ReasoningEffort string `json:"reasoningEffort"`
	// Reasoning switches reasoning on or off for the model. Absent leaves the
	// choice to ReasoningEffort and the endpoint, so older catalogs keep working.
	Reasoning *bool `json:"reasoning"`
	// ThinkingFormat names the wire dialect of that level: "zai" is the
	// Z.AI/GLM shape, where the level rides a `thinking` object. Empty sends no
	// dialect field and leaves the decision to the endpoint.
	ThinkingFormat string `json:"thinkingFormat"`
}

// LoadCatalog reads catalog files in order; later files override by model id.
func LoadCatalog(paths ...string) (*Catalog, error) {
	catalog := &Catalog{byID: map[string]provider.Model{}}

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading model catalog %s: %w", path, err)
		}
		file, err := strictModelFile(data)
		if err != nil {
			return nil, fmt.Errorf("parsing model catalog %s: %w", path, err)
		}
		for _, entry := range file.Models {
			// An effort the wire does not know is a 400 on every request of the
			// model, so the catalog refuses it where the typo was made.
			if effort := strings.TrimSpace(entry.ReasoningEffort); effort != "" && !provider.ValidEffort(effort) {
				return nil, fmt.Errorf("model catalog %s: model %q has reasoningEffort %q; known efforts: %s",
					path, entry.ID, effort, strings.Join(provider.Efforts(), ", "))
			}
			// A dialect the harness does not know sends no dialect field at all,
			// and the model then thinks at the endpoint's own default.
			if format := strings.TrimSpace(entry.ThinkingFormat); format != "" && !provider.ValidThinkingFormat(format) {
				return nil, fmt.Errorf("model catalog %s: model %q has thinkingFormat %q; known formats: %s",
					path, entry.ID, format, strings.Join(provider.ThinkingFormats(), ", "))
			}
			if err := catalog.put(entry); err != nil {
				return nil, fmt.Errorf("model catalog %s: %w", path, err)
			}
		}
		if file.Default != "" && !catalog.known(file.Default) {
			return nil, fmt.Errorf("model catalog %s: default %q is not among the models", path, file.Default)
		}
		if file.Default != "" {
			catalog.defaultID = file.Default
		}
	}
	return catalog, nil
}

// Get returns a model by id.
func (c *Catalog) Get(id string) (provider.Model, bool) {
	model, ok := c.byID[id]
	return model, ok
}

// List returns models in catalog order.
func (c *Catalog) List() []provider.Model {
	out := make([]provider.Model, 0, len(c.order))
	for _, id := range c.order {
		out = append(out, c.byID[id])
	}
	return out
}

// known reports whether a model id is in the catalog.
func (c *Catalog) known(id string) bool {
	_, ok := c.byID[id]

	return ok
}

// Default returns the default model, falling back to the first entry.
func (c *Catalog) Default() (provider.Model, bool) {
	if model, ok := c.byID[c.defaultID]; ok {
		return model, true
	}
	if len(c.order) > 0 {
		return c.byID[c.order[0]], true
	}
	return provider.Model{}, false
}

// DefaultID returns the configured default model id.
func (c *Catalog) DefaultID() string {
	return c.defaultID
}

func (c *Catalog) put(entry ModelEntry) error {
	if entry.ID == "" {
		return nil
	}

	apiKey, err := resolveKey(entry)
	if err != nil {
		return fmt.Errorf("model %q: %w", entry.ID, err)
	}

	model := provider.Model{
		ID:              entry.ID,
		Name:            strings.TrimSpace(entry.Name),
		Provider:        entry.Provider,
		BaseURL:         entry.BaseURL,
		APIKey:          apiKey,
		ContextWindow:   entry.ContextWindow,
		MaxOutput:       entry.MaxOutput,
		PromptCacheID:   entry.PromptCacheID,
		Temperature:     entry.Temperature,
		Vision:          entry.Vision,
		ReasoningEffort: strings.TrimSpace(entry.ReasoningEffort),
		Reasoning:       entry.Reasoning,
		ThinkingFormat:  strings.TrimSpace(entry.ThinkingFormat),
	}
	if _, exists := c.byID[model.ID]; !exists {
		c.order = append(c.order, model.ID)
	}
	c.byID[model.ID] = model
	if entry.IsDefault {
		c.defaultID = model.ID
	}
	return nil
}

// WriteDefaultModel stores a model id as the default of one catalog file. Every
// other key of the file is kept, so the model entries survive the command that
// touches the default of them. The id is written as it comes: the caller checks
// it against the catalog, which is where the model was picked from.
func WriteDefaultModel(path, id string) error {
	name := strings.TrimSpace(id)
	if name == "" {
		return errors.New("model id is required")
	}

	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &fields); err != nil {
			return fmt.Errorf("parsing catalog %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading catalog %s: %w", path, err)
	}

	value, err := json.Marshal(name)
	if err != nil {
		return fmt.Errorf("encoding the default of %s: %w", path, err)
	}
	fields["default"] = value

	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding catalog %s: %w", path, err)
	}
	out = append(out, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating the catalog directory of %s: %w", path, err)
	}

	return writeConfigAtomic(path, out)
}

// resolveKey returns the API key of one entry. The value is an environment
// interpolation, a literal, or "!command": the trimmed stdout of a shell
// command. The command form is how a key that lives in another tool's
// credential file reaches the catalog without being copied into it.
func resolveKey(entry ModelEntry) (string, error) {
	if entry.APIKeyEnv != "" {
		return os.Getenv(entry.APIKeyEnv), nil
	}
	if command, ok := strings.CutPrefix(entry.APIKey, "!"); ok {
		return keyCommand(command)
	}
	if entry.APIKey == "" {
		return "", nil
	}
	return os.Expand(entry.APIKey, os.Getenv), nil
}

// keyCommand runs one "!command" key source. Its stderr is discarded: a command
// that fails may have written the key there, and an error carrying it would put
// the secret in a log line.
func keyCommand(command string) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", errors.New("apiKey \"!\" names no command")
	}

	ctx, cancel := context.WithTimeout(context.Background(), keyCommandTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Stderr = io.Discard
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("running the apiKey command: %w", err)
	}

	return strings.TrimSpace(string(out)), nil
}

// DefaultPaths returns the global and project config locations for root.
func DefaultPaths(root string) (globalDir, projectDir string) {
	home, err := os.UserHomeDir()
	if err == nil {
		globalDir = filepath.Join(home, ".ksh")
	}
	projectDir = filepath.Join(root, ".ksh")
	return globalDir, projectDir
}
