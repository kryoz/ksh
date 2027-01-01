package config

import (
	"github.com/kryoz/ksh/internal/child"
)

// EnvTodoistEnabled is the environment override of the todoist section: an
// operator switches the role on for one run without editing configuration.
const EnvTodoistEnabled = "KSH_TODOIST_ENABLED"

// LoadTodoistFiles merges the todoist sections of the config files over the
// built-in defaults, without applying environment overrides.
func LoadTodoistFiles(paths ...string) (child.Config, error) {
	return loadChildFiles("todoist", child.DefaultTodoistConfig(), paths...)
}

// LoadTodoist merges the todoist sections of the config files in order over
// the built-in defaults, then applies the environment override.
func LoadTodoist(paths ...string) (child.Config, error) {
	return loadChildConfig("todoist", child.DefaultTodoistConfig(), EnvTodoistEnabled, "", paths...)
}
