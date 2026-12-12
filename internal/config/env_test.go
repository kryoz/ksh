package config_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/config"
)

// TestLoadEnvPrecedence keeps the layering of the env files: the global file
// first, the project .env over it, the .envrc over that, the shell over all of
// them, and the value forms a dotenv file carries read the way a shell reads
// them.
func TestLoadEnvPrecedence(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	// t.Setenv forbids t.Parallel; it also points os.UserHomeDir at the temp home.
	t.Setenv("HOME", home)
	t.Setenv("KSH_TEST_ENV_FROM", "expanded")
	t.Setenv("KSH_TEST_ENV_SHELL", "from-shell")

	writeEnvFile(t, filepath.Join(home, ".ksh", config.EnvFileName), `
# global scope
KSH_TEST_ENV_GLOBAL=global
KSH_TEST_ENV_OVERLAP=global
KSH_TEST_ENV_RC=global
KSH_TEST_ENV_SHELL=from-file
`)
	writeEnvFile(t, filepath.Join(root, config.EnvFileName), "KSH_TEST_ENV_OVERLAP=project\r\nKSH_TEST_ENV_RC=project\n"+
		"export KSH_TEST_ENV_EXPORTED=1\n"+
		"KSH_TEST_ENV_QUOTED=\"a\\nb\"\n"+
		"KSH_TEST_ENV_LITERAL='$KSH_TEST_ENV_FROM'\n"+
		"KSH_TEST_ENV_DOLLAR=\"cost \\$5\"\n"+
		"KSH_TEST_ENV_COMMENT=value # trailing note\n"+
		"KSH_TEST_ENV_HASH=p#ss\n"+
		"KSH_TEST_ENV_EXPANDED=$KSH_TEST_ENV_FROM\n"+
		"KSH_TEST_ENV_EMPTY=\n"+
		"layout go\n"+
		"source ./setup.sh\n"+
		"1BAD=skipped\n"+
		"NO_EQUALS_HERE\n")
	writeEnvFile(t, filepath.Join(root, config.EnvrcName), "export KSH_TEST_ENV_RC=rc\n")

	set, err := config.LoadEnv(root)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}
	t.Cleanup(set.Clear)

	for _, tc := range []struct{ key, want string }{
		{"KSH_TEST_ENV_GLOBAL", "global"},
		{"KSH_TEST_ENV_OVERLAP", "project"},
		{"KSH_TEST_ENV_RC", "rc"},
		{"KSH_TEST_ENV_SHELL", "from-shell"},
		{"KSH_TEST_ENV_EXPORTED", "1"},
		{"KSH_TEST_ENV_QUOTED", "a\nb"},
		{"KSH_TEST_ENV_LITERAL", "$KSH_TEST_ENV_FROM"},
		{"KSH_TEST_ENV_DOLLAR", "cost $5"},
		{"KSH_TEST_ENV_COMMENT", "value"},
		{"KSH_TEST_ENV_HASH", "p#ss"},
		{"KSH_TEST_ENV_EXPANDED", "expanded"},
		{"KSH_TEST_ENV_EMPTY", ""},
	} {
		if got := os.Getenv(tc.key); got != tc.want {
			t.Errorf("%s = %q, want %q", tc.key, got, tc.want)
		}
	}

	for _, key := range []string{"1BAD", "NO_EQUALS_HERE", "layout", "source"} {
		if _, ok := os.LookupEnv(key); ok {
			t.Errorf("%s was set: a line that is not an assignment must be skipped", key)
		}
	}
}

// TestEnvSetClearRestore keeps a project switch even: the keys one project
// applied go back out and come back in, and a key the shell exported is not
// touched by either.
func TestEnvSetClearRestore(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("KSH_TEST_ENV_KEPT", "shell")

	writeEnvFile(t, filepath.Join(root, config.EnvFileName),
		"KSH_TEST_ENV_APPLIED=project\nKSH_TEST_ENV_KEPT=project\n")

	set, err := config.LoadEnv(root)
	if err != nil {
		t.Fatalf("LoadEnv: %v", err)
	}

	if got := os.Getenv("KSH_TEST_ENV_KEPT"); got != "shell" {
		t.Fatalf("exported key = %q, want the shell value to win", got)
	}

	set.Clear()
	if got, ok := os.LookupEnv("KSH_TEST_ENV_APPLIED"); ok {
		t.Errorf("after Clear %s = %q, want it unset", "KSH_TEST_ENV_APPLIED", got)
	}
	if got := os.Getenv("KSH_TEST_ENV_KEPT"); got != "shell" {
		t.Errorf("after Clear %s = %q, want the shell value kept", "KSH_TEST_ENV_KEPT", got)
	}

	set.Restore()
	if got := os.Getenv("KSH_TEST_ENV_APPLIED"); got != "project" {
		t.Errorf("after Restore %s = %q, want it back", "KSH_TEST_ENV_APPLIED", got)
	}
	set.Clear()
}

func writeEnvFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}
