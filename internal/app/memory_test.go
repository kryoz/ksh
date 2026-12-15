package app_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/protocol"
)

// TestAppMemoryIsOffUntilAskedFor pins the default: a project that never
// mentioned the memory carries no memory tools and creates no directory.
func TestAppMemoryIsOffUntilAskedFor(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	for _, name := range application.Agent.Tools().Names() {
		if strings.HasPrefix(name, "memory_") {
			t.Fatalf("a project without the memory carries %q", name)
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".ksh", "memory")); err == nil {
		t.Fatal("a project without the memory created a memory directory")
	}
}

// TestAppMemoryJoinsTheToolSetWhenEnabled pins the wiring: the two readers join
// the registry and nothing else does, so the model cannot write a record.
func TestAppMemoryJoinsTheToolSetWhenEnabled(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeMemory(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	names := application.Agent.Tools().Names()
	for _, want := range []string{"memory_search", "memory_get", "memory_propose"} {
		if !slices.Contains(names, want) {
			t.Fatalf("Tools().Names() = %v, want %q", names, want)
		}
	}
	for _, name := range names {
		if strings.HasPrefix(name, "memory_") &&
			name != "memory_search" && name != "memory_get" && name != "memory_propose" {
			t.Fatalf("the memory exposes %q, want only the three tools", name)
		}
	}
}

// TestAppMemoryBuildsTheIndexAndKeepsTheBlockOutOfTheSession pins the read path
// of the wiring: a turn of a project with a memory opens its index, and the
// block rides the request tail instead of the session file.
func TestAppMemoryBuildsTheIndexAndKeepsTheBlockOutOfTheSession(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeMemory(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	if err := application.Agent.Prompt(context.Background(), "что с кешем Redis?"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	for event := range application.Agent.Events() {
		if event.Type == protocol.EventAgentSettled {
			break
		}
	}

	if _, err := os.Stat(filepath.Join(root, ".ksh", "memory", ".index", "memory.db")); err != nil {
		t.Fatalf("the turn did not open the index: %v", err)
	}
	// The block rides the request tail and is never stored: the session holds
	// the prompt and the answer, and nothing of the memory.
	for _, message := range application.Agent.Messages() {
		if strings.Contains(message.Content, "project_memory") {
			t.Fatalf("the session stored the memory block: %+v", message)
		}
	}
}

// TestAppMemoryReviewServesTheBrowserAndTheState pins the two screens of the
// memory that are not the inbox: the browser answers with the records and the
// reason each is stale, the state screen with the numbers of the memory.
func TestAppMemoryReviewServesTheBrowserAndTheState(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeMemory(t, root)
	writeSourcedRecord(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	report := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search"})
	if report.Count != 2 {
		t.Fatalf("search count = %d, want the two records: %+v", report.Count, report.Items)
	}

	// The record whose source is gone is the one the stale filter keeps.
	stale := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search", StaleOnly: true})
	if stale.Count != 1 {
		t.Fatalf("stale search count = %d, want one: %+v", stale.Count, stale.Items)
	}
	if stale.Items[0].ID != "convention-migrations" {
		t.Fatalf("stale search = %+v, want the record with the missing source", stale.Items)
	}
	if stale.Items[0].Reason != memory.StaleSourceMissing {
		t.Fatalf("stale reason = %q, want %q", stale.Items[0].Reason, memory.StaleSourceMissing)
	}

	// A type filter keeps one type and nothing else.
	only := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search", Type: "gotcha"})
	if only.Count != 1 || only.Items[0].ID != "gotcha-redis-ttl" {
		t.Fatalf("type filter = %+v, want the gotcha only", only.Items)
	}

	state := reviewOf(t, application, protocol.MemoryReviewParams{Action: "stats"})
	if state.Stats == nil {
		t.Fatal("stats report carries no numbers")
	}
	if state.Stats.Notes != 2 {
		t.Fatalf("stats notes = %d, want two", state.Stats.Notes)
	}
	if state.Stats.CoreBytes == 0 {
		t.Fatal("stats report the core as empty")
	}
	if state.Stats.Stale != 1 {
		t.Fatalf("stats stale = %d, want one", state.Stats.Stale)
	}
}

// reviewOf runs one review action and decodes its report.
func reviewOf(t *testing.T, application *app.App, params protocol.MemoryReviewParams) protocol.MemoryReviewReport {
	t.Helper()

	raw, err := application.Review(context.Background(), params)
	if err != nil {
		t.Fatalf("Review(%s) error = %v", params.Action, err)
	}

	var report protocol.MemoryReviewReport
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatalf("decoding the report of %s: %v", params.Action, err)
	}

	return report
}

// writeSourcedRecord writes a record whose source is a path that is not on the
// disk: the browser has to report it as stale without a recall having run.
func writeSourcedRecord(t *testing.T, root string) {
	t.Helper()

	record := `---
id: convention-migrations
type: convention
status: active
origin: user
title: Миграции живут в db/migrations
claim: Каждая миграция — один файл в db/migrations.
impact: Агент кладёт новую миграцию в db/migrations, а не правит существующую.
sources:
  - path: db/migrations
    hash: abc123
created: 2026-12-15
updated: 2026-12-15
---
Каталог db/migrations не существует в этом проекте.
`
	path := filepath.Join(root, ".ksh", "memory", "notes", "convention", "convention-migrations.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// writeMemory turns the memory on for the project and writes one record and a
// core into it.
func writeMemory(t *testing.T, root string) {
	t.Helper()

	config := filepath.Join(root, ".ksh", "config.json")
	section := `{"memory":{"enabled":true}}`
	if err := os.WriteFile(config, []byte(section), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	memory := filepath.Join(root, ".ksh", "memory")
	if err := os.MkdirAll(filepath.Join(memory, "notes", "gotcha"), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	core := "Ядро проекта: не ломать публичный API.\n"
	if err := os.WriteFile(filepath.Join(memory, "core.md"), []byte(core), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	record := `---
id: gotcha-redis-ttl
type: gotcha
status: active
origin: user
title: Кеш Redis живёт меньше, чем кажется
claim: Записи кеша Redis истекают раньше, чем их пишут.
impact: Проверять срок жизни записи перед тем, как на неё полагаться.
created: 2026-12-15
updated: 2026-12-15
---
`
	path := filepath.Join(memory, "notes", "gotcha", "gotcha-redis-ttl.md")
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}
