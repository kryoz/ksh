package config

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// EnvFileName is the dotenv file of a scope, EnvrcName the direnv file of the
// project. Both are read as assignments: a .envrc is a shell script, and the
// lines of it that are not assignments are left alone, not an error.
const (
	EnvFileName = ".env"
	EnvrcName   = ".envrc"
)

// envEscape stands for a dollar sign the file means literally: os.Expand has no
// escape of its own, so the value goes through the sentinel and back.
const envEscape = "\x00"

// EnvSet is the environment one project applied to the process: the keys it set
// and the values it set them to, so the project can take them back out of the
// process and carry them as its own data after the build.
type EnvSet struct {
	keys   []string
	values map[string]string
}

// envAssignment is one KEY=value line of an env file, with the value parsed.
type envAssignment struct {
	key   string
	value string
}

// LoadEnv applies the environment files of the project root to the process
// environment: the global ~/.ksh/.env first, then the project .env, then the
// project .envrc, so a project key overrides the global one and the .envrc
// overrides the .env.
//
// A key the shell already exported keeps its value: the file fills in what the
// shell left unset, it does not overwrite what the user set on purpose.
func LoadEnv(root string) (EnvSet, error) {
	set := EnvSet{values: make(map[string]string)}
	exported := exportedKeys()

	for _, path := range envPaths(root) {
		assignments, err := parseEnvFile(path)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}

			return set, err
		}

		for _, item := range assignments {
			if exported[item.key] {
				continue
			}
			if err := os.Setenv(item.key, item.value); err != nil {
				return set, fmt.Errorf("setting %s: %w", item.key, err)
			}
			if _, seen := set.values[item.key]; !seen {
				set.keys = append(set.keys, item.key)
			}
			set.values[item.key] = item.value
		}
	}

	return set, nil
}

// Clear takes the keys this set applied out of the process environment, and only
// while they still carry the value the set gave them: a value the shell or
// another project put there since is left alone.
func (s EnvSet) Clear() {
	for _, key := range s.keys {
		if os.Getenv(key) == s.values[key] {
			_ = os.Unsetenv(key)
		}
	}
}

// Environ returns the keys this set applied, as KEY=value entries. A project that
// runs beside other projects keeps its environment as data: the process environment
// is one namespace, so the keys go back out of the process when the project is
// built, and the programs the project starts later take them from here.
func (s EnvSet) Environ() []string {
	out := make([]string, 0, len(s.keys))
	for _, key := range s.keys {
		out = append(out, key+"="+s.values[key])
	}

	return out
}

// envPaths returns the env files to read, in the order they are applied.
func envPaths(root string) []string {
	paths := make([]string, 0, 3)
	globalDir, _ := DefaultPaths(root)
	if globalDir != "" {
		paths = append(paths, filepath.Join(globalDir, EnvFileName))
	}

	return append(paths, filepath.Join(root, EnvFileName), filepath.Join(root, EnvrcName))
}

// exportedKeys is the set of keys the process environment already carries. It is
// taken before any file is applied, so the keys a file sets stay overridable by
// the next file while the shell's own values stay out of reach.
func exportedKeys() map[string]bool {
	out := make(map[string]bool)
	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if found {
			out[key] = true
		}
	}

	return out
}

// parseEnvFile reads one env file. A missing file is the fs.ErrNotExist the
// caller skips over; a line that is not an assignment is skipped, which is what
// makes a shell .envrc readable.
func parseEnvFile(path string) ([]envAssignment, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading env file %s: %w", path, err)
	}

	var out []envAssignment
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")

		key, raw, found := strings.Cut(line, "=")
		if !found {
			continue
		}
		key = strings.TrimSpace(key)
		if !isEnvKey(key) {
			continue
		}
		out = append(out, envAssignment{key: key, value: parseEnvValue(raw)})
	}

	return out, nil
}

// parseEnvValue turns the right side of an assignment into its value: quotes are
// stripped, escapes are read in a double-quoted value, and $NAME is expanded from
// the environment the file is applied to.
func parseEnvValue(raw string) string {
	raw = strings.TrimSpace(raw)

	if len(raw) >= 2 {
		last := raw[len(raw)-1]
		if raw[0] == '\'' && last == '\'' {
			return raw[1 : len(raw)-1]
		}
		if raw[0] == '"' && last == '"' {
			return expandEnvValue(unescapeEnv(raw[1 : len(raw)-1]))
		}
	}

	// Unquoted: a comment starts at a space and a hash, so a hash inside a
	// value stays part of it.
	if cut := strings.Index(raw, " #"); cut >= 0 {
		raw = raw[:cut]
	}

	return expandEnvValue(strings.TrimSpace(raw))
}

// unescapeEnv reads the escape sequences a double-quoted value may carry.
func unescapeEnv(value string) string {
	value = strings.ReplaceAll(value, `\$`, envEscape)
	value = strings.ReplaceAll(value, `\n`, "\n")
	value = strings.ReplaceAll(value, `\t`, "\t")
	value = strings.ReplaceAll(value, `\r`, "\r")

	return value
}

// expandEnvValue resolves $NAME and ${NAME} against the process environment,
// keeping a dollar sign the file escaped.
func expandEnvValue(value string) string {
	return strings.ReplaceAll(os.Expand(value, os.Getenv), envEscape, "$")
}

// isEnvKey reports whether key is a shell identifier: a name that is not one is
// not an assignment, it is a line of a script.
func isEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c == '_':
		case c >= '0' && c <= '9' && i > 0:
		default:
			return false
		}
	}

	return true
}
