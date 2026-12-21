package config_test

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

func TestLoadSkillsMergesLayersAndEnv(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	global := t.TempDir()
	project := t.TempDir()

	write(t, global, "config.json", `{"skills":{"dirs":["~/.shared/skills"]}}`)
	write(t, project, "config.json", `{"skills":{"enabled":false,"dirs":["team/skills"]}}`)

	loaded, err := config.LoadSkills(
		filepath.Join(global, "config.json"),
		filepath.Join(project, "config.json"),
	)
	if err != nil {
		t.Fatalf("LoadSkills() error = %v", err)
	}
	if loaded.Enabled {
		t.Fatal("Enabled = true, want the project switch to win")
	}
	if len(loaded.Dirs) != 2 || loaded.Dirs[0] != "~/.shared/skills" || loaded.Dirs[1] != "team/skills" {
		t.Fatalf("Dirs = %v, want the roots of both files kept in order", loaded.Dirs)
	}
}

func TestLoadSkillsDefaultsAndEnv(t *testing.T) {
	// t.Setenv forbids t.Parallel.
	dir := t.TempDir()
	write(t, dir, "config.json", `{"skills":{"enabled":true}}`)

	loaded, err := config.LoadSkills(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadSkills() error = %v", err)
	}
	if !loaded.Enabled || len(loaded.Dirs) != 0 {
		t.Fatalf("loaded = %+v, want the built-in default", loaded)
	}

	t.Setenv(config.EnvSkillsEnabled, "off")
	loaded, err = config.LoadSkills(filepath.Join(dir, "config.json"))
	if err != nil {
		t.Fatalf("LoadSkills() error = %v", err)
	}
	if loaded.Enabled {
		t.Fatal("Enabled = true, want the environment switch to win")
	}

	t.Setenv(config.EnvSkillsEnabled, "")
	missing, err := config.LoadSkills(filepath.Join(dir, "absent.json"))
	if err != nil {
		t.Fatalf("LoadSkills() error = %v", err)
	}
	if !missing.Enabled {
		t.Fatal("Enabled = false, want the default with no config file")
	}
}
