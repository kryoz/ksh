// Package tools implements the callable tools the agent exposes to the model.
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"sync"

	"github.com/kryoz/ksh/internal/provider"
)

// pathDescription is the shared wording of the path argument of the anchored
// tools. Tool descriptions are prompt bytes, so the anchor protocol is stated
// once in the tooling layer and this const repeats only what each schema needs
// to name its own argument.
const pathDescription = "Project-relative file path."

// Tool is one callable tool exposed to the model.
type Tool interface {
	Name() string
	Description() string
	// Schema returns the canonical JSON Schema of the tool arguments. Its
	// bytes are part of the cached prompt prefix, so serialization is stable.
	Schema() json.RawMessage
	Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (Result, error)
}

// Result is the outcome of one tool execution.
type Result struct {
	Content string
	IsError bool
	// Images are attachments the result carries to a vision model. A tool that
	// produces pixels sets them, and the agent puts them on the tool message.
	Images []provider.Image
	// Path is the project-relative file a tool changed. The agent uses it to
	// run the post-edit checks; tools that change nothing leave it empty.
	Path string
}

// Registry holds the active tools in a stable order. The mutex lets a settings
// change add or remove a feature tool while a turn reads the schema.
type Registry struct {
	mu     sync.RWMutex
	byName map[string]Tool
	names  []string
}

// NewRegistry builds a registry from the given tools, sorted by name.
func NewRegistry(items ...Tool) *Registry {
	names := make([]string, 0, len(items))
	byName := make(map[string]Tool, len(items))
	for _, item := range items {
		if _, exists := byName[item.Name()]; exists {
			continue
		}
		byName[item.Name()] = item
		names = append(names, item.Name())
	}
	sort.Strings(names)
	return &Registry{byName: byName, names: names}
}

// Add inserts a tool into the registry, keeping the canonical order. Adding a
// name that is already present replaces its implementation.
func (r *Registry) Add(item Tool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, exists := r.byName[item.Name()]; exists {
		r.byName[item.Name()] = item
		return
	}
	r.byName[item.Name()] = item
	r.names = append(r.names, item.Name())
	sort.Strings(r.names)
}

// Remove drops one tool by name. Removing an absent name does nothing.
func (r *Registry) Remove(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if _, ok := r.byName[name]; !ok {
		return
	}
	delete(r.byName, name)
	for i, existing := range r.names {
		if existing == name {
			r.names = append(r.names[:i], r.names[i+1:]...)
			return
		}
	}
}

// Names returns tool names in canonical order.
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()

	out := make([]string, len(r.names))
	copy(out, r.names)
	return out
}

// Get returns a tool by name.
func (r *Registry) Get(name string) (Tool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()

	tool, ok := r.byName[name]
	return tool, ok
}

// Specs returns provider-facing tool specs in canonical order.
func (r *Registry) Specs() []provider.ToolSpec {
	r.mu.RLock()
	defer r.mu.RUnlock()

	specs := make([]provider.ToolSpec, 0, len(r.names))
	for _, name := range r.names {
		tool := r.byName[name]
		specs = append(specs, provider.ToolSpec{
			Name:        tool.Name(),
			Description: tool.Description(),
			Parameters:  tool.Schema(),
		})
	}
	return specs
}

// Schema builds a canonical JSON Schema document. Object keys are sorted by
// encoding/json, so the output is byte-stable across runs.
func Schema(properties map[string]any, required ...string) json.RawMessage {
	sort.Strings(required)
	doc := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		doc["required"] = required
	}
	doc["additionalProperties"] = false
	raw, err := json.Marshal(doc)
	if err != nil {
		// Schema documents are built from literals, so this cannot fail in
		// practice; failing loudly beats shipping a broken tool definition.
		panic(fmt.Sprintf("encoding tool schema: %v", err))
	}
	return raw
}
