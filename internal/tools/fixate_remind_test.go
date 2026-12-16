package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixationAt(root string) *FixationReminders {
	return NewFixationReminders(func() string { return root })
}

func TestFixationRemindersStructural(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "pkg", "existing"), 0o755); err != nil {
		t.Fatalf("building the fixture: %v", err)
	}
	for _, name := range []string{"a.go", "b.go"} {
		if err := os.WriteFile(filepath.Join(root, "pkg", "existing", name), []byte("package existing\n"), 0o600); err != nil {
			t.Fatalf("writing the fixture: %v", err)
		}
	}

	tests := []struct {
		name string
		tool string
		path string
		want bool
	}{
		{"a build manifest is a decision", "replace", "go.mod", true},
		{"a lock file is a decision", "write", "pnpm-lock.yaml", true},
		{"a contract file is a boundary", "write", "api/service.proto", true},
		{"a schema migration is a boundary", "write", "db/schema.sql", true},
		{"a pipeline is a decision", "write", ".github/workflows/ci.yml", true},
		{"a migrations directory is a boundary", "write", "db/migrations/0001_init.up.txt", true},
		{"the first source file of a directory is a new package", "write", "internal/newpkg/newpkg.go", true},
		{"a second file of a package is not", "write", "pkg/existing/c.go", false},
		{"an edit of an existing source file is not", "replace", "pkg/existing/a.go", false},
		{"prose is not", "write", "README.md", false},
		{"a test of an existing package is not", "write", "pkg/existing/a_test.go", false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := fixationAt(root).isStructural(tc.tool, tc.path)
			if got != tc.want {
				t.Fatalf("isStructural(%q, %q) = %t, want %t", tc.tool, tc.path, got, tc.want)
			}
		})
	}
}

func feed(t *testing.T, paths ...string) *FixationReminders {
	reminders := fixationAt(t.TempDir())
	for _, path := range paths {
		reminders.Observe("write", true, path)
	}

	return reminders
}

func TestFixationRemindersMidRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		paths []string
		want  bool
	}{
		{"a plain source edit has nothing to fixate", []string{"a.go"}, false},
		{"a few structural files are still work", []string{"go.mod", "api/a.proto"}, false},
		{"a run that moved many boundaries earns the note", []string{"go.mod", "api/a.proto", "db/schema.sql", "Makefile"}, true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			reminders := feed(t, tc.paths...)
			note := reminders.MidRun()
			if got := note != ""; got != tc.want {
				t.Fatalf("MidRun() = %q, want fired = %t", note, tc.want)
			}
			if tc.want && !strings.Contains(note, "go.mod") {
				t.Fatalf("MidRun() = %q, want the touched files named", note)
			}
		})
	}
}

func TestFixationRemindersBudget(t *testing.T) {
	t.Parallel()

	t.Run("the nudge speaks once per prompt", func(t *testing.T) {
		reminders := feed(t, "go.mod", "api/a.proto", "db/schema.sql", "Makefile", "Taskfile.yml")
		if note := reminders.MidRun(); note == "" {
			t.Fatal("MidRun() was silent, want the first note")
		}
		if note := reminders.MidRun(); note != "" {
			t.Fatalf("MidRun() = %q, want silence after the budget is spent", note)
		}
	})

	t.Run("a reset re-arms the voice", func(t *testing.T) {
		reminders := feed(t, "go.mod", "api/a.proto", "db/schema.sql", "Makefile")
		if note := reminders.MidRun(); note == "" {
			t.Fatal("MidRun() was silent, want the note")
		}
		reminders.ResetCycle()
		if note := reminders.MidRun(); note != "" {
			t.Fatalf("MidRun() = %q, want a spent cycle to start clean", note)
		}
		if len(reminders.paths) != 0 {
			t.Fatalf("paths = %v, want the cycle cleared", reminders.paths)
		}
	})

	t.Run("the completion budget is bounded", func(t *testing.T) {
		reminders := feed(t, "go.mod")
		if note := reminders.Completion("done"); note == "" {
			t.Fatal("Completion() was silent, want the first note")
		}
		reminders.Observe("bash", true, "")
		if note := reminders.Completion("done"); note == "" {
			t.Fatal("Completion() was silent after the model worked, want the second note")
		}
		reminders.Observe("bash", true, "")
		if note := reminders.Completion("done"); note != "" {
			t.Fatalf("Completion() = %q, want silence after the budget is spent", note)
		}
	})

	t.Run("a question to the user is not an unfixed change", func(t *testing.T) {
		reminders := feed(t, "go.mod")
		if note := reminders.Completion("Should I add the dependency?"); note != "" {
			t.Fatalf("Completion() = %q, want silence on a question", note)
		}
	})

	t.Run("an edit of AGENTS.md disarms the voice", func(t *testing.T) {
		reminders := feed(t, "go.mod", "api/a.proto", "db/schema.sql", "Makefile")
		reminders.Observe("replace", true, "AGENTS.md")
		if note := reminders.MidRun(); note != "" {
			t.Fatalf("MidRun() = %q, want silence once the record was written", note)
		}
		if note := reminders.Completion("done"); note != "" {
			t.Fatalf("Completion() = %q, want silence once the record was written", note)
		}
	})

	t.Run("an undo is not a fixation", func(t *testing.T) {
		reminders := feed(t, "go.mod", "api/a.proto", "db/schema.sql", "Makefile")
		reminders.Observe("undo_last_change", true, "AGENTS.md")
		if note := reminders.MidRun(); note == "" {
			t.Fatal("MidRun() was silent, want a reverted AGENTS.md to disarm nothing")
		}

		undone := feed(t, "go.mod", "api/a.proto", "db/schema.sql")
		undone.Observe("undo_last_change", true, "composer.json")
		if note := undone.MidRun(); note != "" {
			t.Fatalf("MidRun() = %q, want an undone file counted nowhere", note)
		}
	})

	t.Run("the same file counted once", func(t *testing.T) {
		reminders := feed(t, "go.mod", "go.mod", "go.mod", "go.mod")
		if note := reminders.MidRun(); note != "" {
			t.Fatalf("MidRun() = %q, want one file to be one signal", note)
		}
	})
}
