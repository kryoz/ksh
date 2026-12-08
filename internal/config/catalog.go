// Package config loads layered configuration: the model catalog, template
// variables and project trust, from the global and project directories.
package config

import (
	"encoding/json"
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
	"isDefault",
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
		ID:            entry.ID,
		Provider:      entry.Provider,
		BaseURL:       entry.BaseURL,
		APIKey:        resolveKey(entry),
		ContextWindow: entry.ContextWindow,
		MaxOutput:     entry.MaxOutput,
		CacheFormat:   entry.CacheFormat,
		PromptCacheID: entry.PromptCacheID,
		Temperature:   entry.Temperature,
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

// IsTrusted reports whether the project root was approved by the user.
func IsTrusted(root string) bool {
	entries, err := os.ReadFile(trustPath())
	if err != nil {
		return false
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	for _, line := range strings.Split(string(entries), "\n") {
		if strings.TrimSpace(line) == abs {
			return true
		}
	}
	return false
}

// Trust marks the project root as approved.
func Trust(root string) error {
	abs, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolving project root: %w", err)
	}
	if IsTrusted(abs) {
		return nil
	}

	path := trustPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating trust directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("opening trust file: %w", err)
	}
	defer func() { _ = file.Close() }()

	if _, err := fmt.Fprintf(file, "%s\n", abs); err != nil {
		return fmt.Errorf("writing trust entry: %w", err)
	}
	return nil
}

func trustPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".ksh", "trust.txt")
	}
	return filepath.Join(home, ".ksh", "trust.txt")
}
