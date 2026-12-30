package config

import (
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/kryoz/ksh/internal/memory"
)

// MemoryFile is the on-disk shape of the project memory section of config.json.
// Durations are milliseconds, which is what hand-written JSON reads as.
type MemoryFile struct {
	Enabled *bool              `json:"enabled"`
	Root    string             `json:"root"`
	Recall  *MemoryRecall      `json:"recall"`
	Gate    *MemoryGate        `json:"gate"`
	Write   *MemoryWrite       `json:"write"`
	Consl   *MemoryConsolidate `json:"consolidate"`
	Embeds  *MemoryEmbeddings  `json:"embeddings"`
	Metrics *MemoryMetrics     `json:"metrics"`
}

// MemoryRecall is the budget of one injection.
type MemoryRecall struct {
	Mode                string   `json:"mode"`
	BudgetTokens        int      `json:"budgetTokens"`
	MaxHits             int      `json:"maxHits"`
	MinScore            *float64 `json:"minScore"`
	SessionBudgetTokens *int     `json:"sessionBudgetTokens"`
	StaticFullMaxTokens *int     `json:"staticFullMaxTokens"`
	TimeoutMs           int      `json:"timeoutMs"`
}

// MemoryGate is what refuses a proposal.
type MemoryGate struct {
	ClaimMaxChars             *int     `json:"claimMaxChars"`
	RequireExistingSourcePath *bool    `json:"requireExistingSourcePath"`
	MinCyrillicShare          *float64 `json:"minCyrillicShare"`
}

// MemoryWrite is what bounds the write path.
type MemoryWrite struct {
	Mode                   string   `json:"mode"`
	MaxProposalsPerSession *int     `json:"maxProposalsPerSession"`
	MaxCaptureOnCompaction *int     `json:"maxCaptureOnCompaction"`
	MaxImportPerRun        *int     `json:"maxImportPerRun"`
	UpdateMinScore         *float64 `json:"updateMinScore"`
}

// MemoryConsolidate is the background pass of the small model over the inbox.
type MemoryConsolidate struct {
	Model            string `json:"model"`
	TriggerInboxSize *int   `json:"triggerInboxSize"`
	TimeoutMs        *int   `json:"timeoutMs"`
}

// MemoryEmbeddings is the semantic half of the search.
type MemoryEmbeddings struct {
	Enabled   *bool  `json:"enabled"`
	Endpoint  string `json:"endpoint"`
	Model     string `json:"model"`
	TimeoutMs *int   `json:"timeoutMs"`
	Batch     *int   `json:"batch"`
}

// MemoryMetrics is the export of the numbers the memory keeps.
type MemoryMetrics struct {
	Enabled         *bool  `json:"enabled"`
	ProjectLabel    string `json:"projectLabel"`
	Listen          string `json:"listen"`
	TextfilePath    string `json:"textfilePath"`
	GaugeRefreshSec *int   `json:"gaugeRefreshSec"`
}

// MemorySection is the shape of a config file, narrowed to the memory section.
type MemorySection struct {
	Memory MemoryFile `json:"memory"`
}

// LoadMemorySection reads the section of one config file. A file without it
// yields an empty section, which is how a project leaves the global settings
// alone.
func LoadMemorySection(path string) (MemoryFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return MemoryFile{}, nil
	}
	if err != nil {
		return MemoryFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section MemorySection
	if err := json.Unmarshal(data, &section); err != nil {
		return MemoryFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Memory, nil
}

// LoadMemory merges the memory sections of the config files in order, over the
// built-in defaults. Later files win field by field, and a field the files
// never mention keeps its default.
func LoadMemory(paths ...string) (memory.Config, error) {
	merged := memory.DefaultConfig()

	for _, path := range paths {
		file, err := LoadMemorySection(path)
		if err != nil {
			return merged, err
		}
		if file.isEmpty() {
			continue
		}

		merged = mergeMemory(merged, file)
	}

	return merged, nil
}

// isEmpty reports a section with nothing in it.
func (f MemoryFile) isEmpty() bool {
	return f.Enabled == nil && f.Root == "" && f.Recall == nil && f.Gate == nil &&
		f.Write == nil && f.Consl == nil && f.Embeds == nil && f.Metrics == nil
}

// mergeMemory applies one file's section over the configuration built so far.
func mergeMemory(into memory.Config, file MemoryFile) memory.Config {
	if file.Enabled != nil {
		into.Enabled = *file.Enabled
	}
	if file.Root != "" {
		into.Root = file.Root
	}
	if file.Recall != nil {
		switch memory.RecallMode(file.Recall.Mode) {
		case memory.ModeDelta, memory.ModeStaticFull:
			into.Recall.Mode = memory.RecallMode(file.Recall.Mode)
		}
		if file.Recall.BudgetTokens > 0 {
			into.Recall.BudgetTokens = file.Recall.BudgetTokens
		}
		if file.Recall.MaxHits > 0 {
			into.Recall.MaxHits = file.Recall.MaxHits
		}
		if file.Recall.MinScore != nil && *file.Recall.MinScore > 0 {
			into.Recall.MinScore = *file.Recall.MinScore
		}
		if file.Recall.SessionBudgetTokens != nil && *file.Recall.SessionBudgetTokens > 0 {
			into.Recall.SessionBudgetTokens = *file.Recall.SessionBudgetTokens
		}
		if file.Recall.StaticFullMaxTokens != nil && *file.Recall.StaticFullMaxTokens > 0 {
			into.Recall.StaticFullMaxTokens = *file.Recall.StaticFullMaxTokens
		}
		if file.Recall.TimeoutMs > 0 {
			into.Recall.Timeout = duration(file.Recall.TimeoutMs, into.Recall.Timeout)
		}
	}
	if file.Gate != nil {
		if file.Gate.ClaimMaxChars != nil && *file.Gate.ClaimMaxChars > 0 {
			into.Gate.ClaimMaxChars = *file.Gate.ClaimMaxChars
		}
		if file.Gate.RequireExistingSourcePath != nil {
			into.Gate.RequireExistingSourcePath = *file.Gate.RequireExistingSourcePath
		}
		if file.Gate.MinCyrillicShare != nil && *file.Gate.MinCyrillicShare >= 0 {
			into.Gate.MinCyrillicShare = *file.Gate.MinCyrillicShare
		}
	}
	if file.Write != nil {
		switch memory.WriteMode(file.Write.Mode) {
		case memory.WriteInbox, memory.WriteDirect:
			into.Write.Mode = memory.WriteMode(file.Write.Mode)
		}
		if file.Write.MaxProposalsPerSession != nil && *file.Write.MaxProposalsPerSession >= 0 {
			into.Write.MaxProposalsPerSession = *file.Write.MaxProposalsPerSession
		}
		if file.Write.MaxCaptureOnCompaction != nil && *file.Write.MaxCaptureOnCompaction >= 0 {
			into.Write.MaxCaptureOnCompaction = *file.Write.MaxCaptureOnCompaction
		}
		if file.Write.MaxImportPerRun != nil && *file.Write.MaxImportPerRun >= 0 {
			into.Write.MaxImportPerRun = *file.Write.MaxImportPerRun
		}
		if file.Write.UpdateMinScore != nil && *file.Write.UpdateMinScore > 0 {
			into.Write.UpdateMinScore = *file.Write.UpdateMinScore
		}
	}
	if file.Consl != nil {
		if file.Consl.Model != "" {
			into.Consolidate.Model = file.Consl.Model
		}
		if file.Consl.TriggerInboxSize != nil && *file.Consl.TriggerInboxSize > 0 {
			into.Consolidate.TriggerInboxSize = *file.Consl.TriggerInboxSize
		}
		if file.Consl.TimeoutMs != nil && *file.Consl.TimeoutMs > 0 {
			into.Consolidate.Timeout = time.Duration(*file.Consl.TimeoutMs) * time.Millisecond
		}
	}
	if file.Embeds != nil {
		if file.Embeds.Enabled != nil {
			into.Embeddings.Enabled = *file.Embeds.Enabled
		}
		if file.Embeds.Endpoint != "" {
			into.Embeddings.Endpoint = file.Embeds.Endpoint
		}
		if file.Embeds.Model != "" {
			into.Embeddings.Model = file.Embeds.Model
		}
		if file.Embeds.TimeoutMs != nil && *file.Embeds.TimeoutMs > 0 {
			into.Embeddings.Timeout = time.Duration(*file.Embeds.TimeoutMs) * time.Millisecond
		}
		if file.Embeds.Batch != nil && *file.Embeds.Batch > 0 {
			into.Embeddings.Batch = *file.Embeds.Batch
		}
	}
	if file.Metrics != nil {
		if file.Metrics.Enabled != nil {
			into.Metrics.Enabled = *file.Metrics.Enabled
		}
		if file.Metrics.ProjectLabel != "" {
			into.Metrics.ProjectLabel = file.Metrics.ProjectLabel
		}
		if file.Metrics.Listen != "" {
			into.Metrics.Listen = file.Metrics.Listen
		}
		if file.Metrics.TextfilePath != "" {
			into.Metrics.TextfilePath = file.Metrics.TextfilePath
		}
		if file.Metrics.GaugeRefreshSec != nil && *file.Metrics.GaugeRefreshSec >= 0 {
			into.Metrics.GaugeRefresh = time.Duration(*file.Metrics.GaugeRefreshSec) * time.Second
		}
	}

	return into
}
