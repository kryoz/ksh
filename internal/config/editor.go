package config

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Env variables naming the external editor, in the order the shell world uses
// them: VISUAL for a full-screen editor, EDITOR for any editor.
const (
	EnvVisual = "VISUAL"
	EnvEditor = "EDITOR"
)

// DefaultEditor is the editor ksh opens when neither config.json nor the
// environment names one: a plain, always-usable editor beats refusing to open
// the draft.
const DefaultEditor = "nano"

// EditorFile is the on-disk shape of the editor section of config.json.
type EditorFile struct {
	Command string `json:"command"`
}

// EditorSection is the shape of a config file, narrowed to the editor section.
type EditorSection struct {
	Editor EditorFile `json:"editor"`
}

// LoadEditorSection reads the section of one config file.
func LoadEditorSection(path string) (EditorFile, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return EditorFile{}, nil
	}
	if err != nil {
		return EditorFile{}, fmt.Errorf("reading config %s: %w", path, err)
	}

	var section EditorSection
	if err := json.Unmarshal(data, &section); err != nil {
		return EditorFile{}, fmt.Errorf("parsing config %s: %w", path, err)
	}

	return section.Editor, nil
}

// LoadEditor resolves the external editor command line: the editor sections of
// the config files win over the environment, so one line in ~/.ksh/config.json
// replaces whatever the shell exports. With nothing set anywhere the answer is
// DefaultEditor. The command may carry flags, as in "vim -u NONE".
func LoadEditor(paths ...string) (string, error) {
	command := ""

	for _, path := range paths {
		file, err := LoadEditorSection(path)
		if err != nil {
			return "", err
		}
		if trimmed := strings.TrimSpace(file.Command); trimmed != "" {
			command = trimmed
		}
	}
	if command != "" {
		return expandConfigValue(command), nil
	}

	if visual := strings.TrimSpace(os.Getenv(EnvVisual)); visual != "" {
		return visual, nil
	}
	if editor := strings.TrimSpace(os.Getenv(EnvEditor)); editor != "" {
		return editor, nil
	}

	return DefaultEditor, nil
}
