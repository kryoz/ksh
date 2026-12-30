package config

import (
	"encoding/json"
	"fmt"
	"os"
)

// PermissionsFile is the on-disk shape of the permissions section of
// config.json. AllowAll is a pointer so an explicit false survives the
// merge over a default.
type PermissionsFile struct {
	AllowAll *bool `json:"allowAll"`
}

// permissionsSection is the shape of a config file, narrowed to the
// permissions section.
type permissionsSection struct {
	Permissions PermissionsFile `json:"permissions"`
}

// LoadPermissionsAllowAll merges the permissions sections of the config
// files in order: the project file overrides the global one. A missing
// file means not set.
func LoadPermissionsAllowAll(paths ...string) (bool, error) {
	allowAll := false
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return allowAll, fmt.Errorf("reading config %s: %w", path, err)
		}
		var section permissionsSection
		if err := json.Unmarshal(data, &section); err != nil {
			return allowAll, fmt.Errorf("parsing config %s: %w", path, err)
		}
		if section.Permissions.AllowAll != nil {
			allowAll = *section.Permissions.AllowAll
		}
	}
	return allowAll, nil
}

// WritePermissionsAllowAll stores permissions.allowAll in one config file,
// keeping every other key. It is the write an allow_all answer makes: the
// choice is a project setting, so it lands in the project config and the
// global config stays the default every project inherits.
func WritePermissionsAllowAll(path string, allowAll bool) error {
	fields := map[string]json.RawMessage{}
	if data, err := os.ReadFile(path); err == nil {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal(data, &doc); err != nil {
			return fmt.Errorf("parsing config %s: %w", path, err)
		}
		fields = doc
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading config %s: %w", path, err)
	}
	var section map[string]json.RawMessage
	if raw, ok := fields["permissions"]; ok {
		if err := json.Unmarshal(raw, &section); err != nil {
			return fmt.Errorf("parsing permissions section of %s: %w", path, err)
		}
	}
	if section == nil {
		section = map[string]json.RawMessage{}
	}
	encoded, err := json.Marshal(allowAll)
	if err != nil {
		return fmt.Errorf("encoding permissions.allowAll: %w", err)
	}
	section["allowAll"] = encoded
	raw, err := json.Marshal(section)
	if err != nil {
		return fmt.Errorf("encoding permissions section: %w", err)
	}
	fields["permissions"] = raw
	out, err := json.MarshalIndent(fields, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding config %s: %w", path, err)
	}
	out = append(out, '\n')
	if err := os.MkdirAll(dirOf(path), 0o755); err != nil {
		return fmt.Errorf("creating the config directory of %s: %w", path, err)
	}
	return writeConfigAtomic(path, out)
}
