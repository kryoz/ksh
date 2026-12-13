// Package config loads layered configuration: the model catalog, template
// variables, from the global and project directories.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/kryoz/ksh/internal/provider"
)

// modelKeyNames are the JSON keys a model entry is allowed to use. A key that
// is not on the list is a typo, and a typo here is invisible: the field reads
// as empty and the model fails at request time.
var modelKeyNames = []string{
	"default", "models", "id", "provider", "baseURL", "apiKey", "apiKeyEnv",
	"contextWindow", "maxOutput", "cacheFormat", "promptCacheId", "temperature",
	"isDefault", "vision", "reasoningEffort",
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
// variable as "$NAME" or "${NAME}".
type ModelEntry struct {
	ID            string  `json:"id"`
	Provider      string  `json:"provider"`
	BaseURL       string  `json:"baseURL"`
	APIKey        string  `json:"apiKey"`
	APIKeyEnv     string  `json:"apiKeyEnv"`
	ContextWindow int     `json:"contextWindow"`
	MaxOutput     int     `json:"maxOutput"`
	CacheFormat   string  `json:"cacheFormat"`
	PromptCacheID string  `json:"promptCacheId"`
	Temperature   float64 `json:"temperature"`
	IsDefault     bool    `json:"isDefault"`
	// Vision declares the model takes image input. Off when the key is absent.
	Vision bool `json:"vision"`
	// ReasoningEffort asks the endpoint for a thinking level: minimal, low,
	// medium or high. Empty sends no field, which is the endpoint's own default.
	ReasoningEffort string `json:"reasoningEffort"`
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
			catalog.put(entry)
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

func (c *Catalog) put(entry ModelEntry) {
	model := provider.Model{
		ID:              entry.ID,
		Provider:        entry.Provider,
		BaseURL:         entry.BaseURL,
		APIKey:          resolveKey(entry),
		ContextWindow:   entry.ContextWindow,
		MaxOutput:       entry.MaxOutput,
		CacheFormat:     entry.CacheFormat,
		PromptCacheID:   entry.PromptCacheID,
		Temperature:     entry.Temperature,
		Vision:          entry.Vision,
		ReasoningEffort: strings.TrimSpace(entry.ReasoningEffort),
	}
	if model.ID == "" {
		return
	}
	if _, exists := c.byID[model.ID]; !exists {
		c.order = append(c.order, model.ID)
	}
	c.byID[model.ID] = model
	if entry.IsDefault {
		c.defaultID = model.ID
	}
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
func resolveKey(entry ModelEntry) string {
	if entry.APIKeyEnv != "" {
		return os.Getenv(entry.APIKeyEnv)
	}
	if entry.APIKey == "" {
		return ""
	}
	return os.Expand(entry.APIKey, os.Getenv)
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
