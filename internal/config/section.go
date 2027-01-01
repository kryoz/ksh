package config

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
)

// SectionChanges are keyed by dotted paths inside one config.json section,
// e.g. "outputCompaction.truncate.maxChars" in "rtk". A nil value removes the
// key, which lets a project fall back to a global setting again.
type SectionChanges map[string]any

// WriteSectionKeys stores the named keys of one section in a single config
// file, keeping every other section and key byte-independent. It is the write
// the settings panel makes: unrelated keys of config.json are never touched.
func WriteSectionKeys(path, section string, changes SectionChanges) error {
	return WriteSections(path, map[string]SectionChanges{section: changes})
}

// WriteSections stores the named keys of the named sections in one atomic config
// file write. Unrelated sections and keys of config.json are never touched.
func WriteSections(path string, sections map[string]SectionChanges) error {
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

	names := make([]string, 0, len(sections))
	for name := range sections {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var root map[string]json.RawMessage
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, &root); err != nil {
				return fmt.Errorf("parsing %s section of %s: %w", name, path, err)
			}
		}
		if root == nil {
			root = map[string]json.RawMessage{}
		}
		keys := make([]string, 0, len(sections[name]))
		for key := range sections[name] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			if err := setNestedKey(root, key, sections[name][key]); err != nil {
				return fmt.Errorf("%s.%s: %w", name, key, err)
			}
		}
		raw, err := json.Marshal(root)
		if err != nil {
			return fmt.Errorf("encoding %s section: %w", name, err)
		}
		fields[name] = raw
	}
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

// setNestedKey writes one dotted key into an object tree of raw JSON values.
func setNestedKey(root map[string]json.RawMessage, dotted string, value any) error {
	parts := strings.Split(dotted, ".")
	for _, part := range parts {
		if part == "" || strings.ContainsAny(part, " \t\n") {
			return fmt.Errorf("invalid key %q", dotted)
		}
	}
	return setNestedAt(root, parts, value)
}

// setNestedAt walks a dotted path and writes the leaf, rebuilding the raw JSON
// of every object it descends through so sibling keys survive.
func setNestedAt(node map[string]json.RawMessage, parts []string, value any) error {
	if len(parts) == 1 {
		if value == nil {
			delete(node, parts[0])
			return nil
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return fmt.Errorf("encoding value: %w", err)
		}
		node[parts[0]] = encoded
		return nil
	}
	var child map[string]json.RawMessage
	if raw, ok := node[parts[0]]; ok {
		if err := json.Unmarshal(raw, &child); err != nil {
			return fmt.Errorf("%q is not an object: %w", parts[0], err)
		}
	}
	if child == nil {
		child = map[string]json.RawMessage{}
	}
	if err := setNestedAt(child, parts[1:], value); err != nil {
		return err
	}
	encoded, err := json.Marshal(child)
	if err != nil {
		return fmt.Errorf("encoding %q: %w", parts[0], err)
	}
	node[parts[0]] = encoded
	return nil
}
