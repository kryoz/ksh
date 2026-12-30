package app

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/memory"
)

type MemoryClient struct {
	Service *memory.Service

	memory *memoryService
}

// LoadMemoryClient builds the memory of one project for a CLI command. It
// reads the config the same way a project switch does, so a command and the
// agent never disagree about what the memory is. A project that never turned
// the memory on gets nil.
func LoadMemoryClient(root string) (*MemoryClient, error) {
	globalDir, projectDir := config.DefaultPaths(root)

	catalog, err := config.LoadCatalog(
		filepath.Join(globalDir, "models.json"),
		filepath.Join(projectDir, "models.json"),
	)
	if err != nil {
		return nil, err
	}

	cfg, err := config.LoadMemory(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	built, err := newMemoryService(root, cfg, catalog)
	if err != nil {
		return nil, err
	}
	if built == nil {
		return nil, nil
	}

	return &MemoryClient{Service: built.svc, memory: built}, nil
}

// Consolidate runs the consolidator over the inbox once.
func (c *MemoryClient) Consolidate(ctx context.Context) (memory.ConsolidationReport, error) {
	if c == nil || c.memory == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}

	return c.memory.Consolidate(ctx)
}

// ConsolidateNotes runs the consolidator over the active notes once.
func (c *MemoryClient) ConsolidateNotes(ctx context.Context) (memory.ConsolidationReport, error) {
	if c == nil || c.memory == nil {
		return memory.ConsolidationReport{}, errors.New("memory: в этом проекте память не включена")
	}
	return c.memory.ConsolidateNotes(ctx)
}

// Import drafts records from the pages of an LLM wiki once.
func (c *MemoryClient) Import(ctx context.Context, dir string) (memory.ImportReport, error) {
	if c == nil || c.memory == nil {
		return memory.ImportReport{}, errors.New("memory: в этом проекте память не включена")
	}

	return c.memory.Import(ctx, dir)
}

// Close releases the index of the memory.
func (c *MemoryClient) Close() error {
	if c == nil {
		return nil
	}

	return c.memory.close()
}

// LoadMemory builds the memory of one project for a client that only reads and
// writes records. Commands that run the consolidator open a MemoryClient.
func LoadMemory(root string) (*memory.Service, error) {
	client, err := LoadMemoryClient(root)
	if err != nil || client == nil {
		return nil, err
	}

	return client.Service, nil
}
