package config

import (
	"encoding/json"
	"fmt"
	"os"
)

const (
	DefaultTasksEnabled            = false
	DefaultTasksMaxWorkers         = 2
	DefaultTasksPauseReservationMs = 900000
)

// TasksConfig is the global tasks section of ~/.ksh/config.json. The manager is
// process-wide, so project config files do not override these keys.
type TasksConfig struct {
	Enabled            bool
	MaxWorkers         int
	PauseReservationMs int
}

// DefaultTasksConfig returns the defaults of the tasks section.
func DefaultTasksConfig() TasksConfig {
	return TasksConfig{
		Enabled:            DefaultTasksEnabled,
		MaxWorkers:         DefaultTasksMaxWorkers,
		PauseReservationMs: DefaultTasksPauseReservationMs,
	}
}

// Normalized clamps invalid values back to their defaults.
func (c TasksConfig) Normalized() TasksConfig {
	def := DefaultTasksConfig()
	if c.MaxWorkers < 1 {
		c.MaxWorkers = def.MaxWorkers
	}
	if c.PauseReservationMs < 0 {
		c.PauseReservationMs = def.PauseReservationMs
	}
	return c
}

type tasksSection struct {
	Tasks struct {
		Enabled            *bool `json:"enabled"`
		MaxWorkers         *int  `json:"maxWorkers"`
		PauseReservationMs *int  `json:"pauseReservationMs"`
	} `json:"tasks"`
}

// LoadTasks reads the tasks section of the given config files in order.
func LoadTasks(paths ...string) (TasksConfig, error) {
	out := DefaultTasksConfig()
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return out, fmt.Errorf("reading config %s: %w", path, err)
		}
		var section tasksSection
		if err := json.Unmarshal(data, &section); err != nil {
			return out, fmt.Errorf("parsing config %s: %w", path, err)
		}
		if section.Tasks.Enabled != nil {
			out.Enabled = *section.Tasks.Enabled
		}
		if section.Tasks.MaxWorkers != nil {
			out.MaxWorkers = *section.Tasks.MaxWorkers
		}
		if section.Tasks.PauseReservationMs != nil {
			out.PauseReservationMs = *section.Tasks.PauseReservationMs
		}
	}
	return out.Normalized(), nil
}

// WriteTasksKey writes one key of the global tasks section, keeping every
// other key of the file. A nil value removes the key so the default resumes.
func WriteTasksKey(path, key string, value any) error {
	return WriteSections(path, map[string]SectionChanges{"tasks": {key: value}})
}
