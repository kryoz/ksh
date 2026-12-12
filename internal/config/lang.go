package config

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// PrimaryLangKey is the config key that names the primary language of a
// project. The /detect-lang command writes it, the prompt compiler reads it.
const PrimaryLangKey = "primaryProjectLang"

// PrimaryLangSection is the shape of a config file, narrowed to the key.
type PrimaryLangSection struct {
	PrimaryProjectLang string `json:"primaryProjectLang"`
}

// LoadPrimaryLang reads the primary language from the config files in order.
// The last file that names one wins, which is how a project overrides the
// global setting.
func LoadPrimaryLang(paths ...string) (string, error) {
	language := ""

	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("reading config %s: %w", path, err)
		}

		var section PrimaryLangSection
		if err := json.Unmarshal(data, &section); err != nil {
			return "", fmt.Errorf("parsing config %s: %w", path, err)
		}
		if name := strings.TrimSpace(section.PrimaryProjectLang); name != "" {
			language = name
		}
	}

	return language, nil
}

// WritePrimaryLang stores the primary language in one config file. Every other
// key of the file is kept byte for byte, so a hand-edited config survives the
// command that touches one key of it. An empty language removes the key: the
// project asks for no language profile, which is the template switched off.
func WritePrimaryLang(path, language string) error {
	name := strings.TrimSpace(language)
	if name != "" && !validLangName(name) {
		return fmt.Errorf("invalid language name %q: use letters, digits, dot, dash or underscore", language)
	}

	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(data, &fields); err != nil {
			return fmt.Errorf("parsing config %s: %w", path, err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading config %s: %w", path, err)
	}

	if name == "" {
		delete(fields, PrimaryLangKey)
	} else {
		value, err := json.Marshal(name)
		if err != nil {
			return fmt.Errorf("encoding %s: %w", PrimaryLangKey, err)
		}
		fields[PrimaryLangKey] = value
	}
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config %s: %w", path, err)
	}
	out = append(out, '\n')

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating the config directory of %s: %w", path, err)
	}

	return writeConfigAtomic(path, out)
}

// writeConfigAtomic replaces a config file through a temporary file in the same
// directory, so an interrupted write leaves the previous file readable.
func writeConfigAtomic(path string, data []byte) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".ksh-config-*.tmp")
	if err != nil {
		return fmt.Errorf("creating a temporary config file: %w", err)
	}
	name := temp.Name()

	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)

		return fmt.Errorf("writing the temporary config file: %w", err)
	}
	if err := temp.Chmod(0o600); err != nil {
		_ = temp.Close()
		_ = os.Remove(name)

		return fmt.Errorf("setting the mode of %s: %w", name, err)
	}
	if err := temp.Close(); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("closing the temporary config file: %w", err)
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)

		return fmt.Errorf("replacing %s: %w", path, err)
	}

	return nil
}

// validLangName accepts the language ids the harness detects: a short word, no
// path separators, no spaces.
func validLangName(name string) bool {
	if name == "" || len(name) > 32 {
		return false
	}
	for _, r := range name {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
		default:
			return false
		}
	}

	return true
}
