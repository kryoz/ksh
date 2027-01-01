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

// TestAppMemoryDefault pins the switch: the memory is on for a project that
// never mentioned it, and `enabled: false` takes its tools and its directory
// away.
func TestAppMemoryDefault(t *testing.T) {
	// t.Setenv forbids t.Parallel: each case isolates the global config.
	t.Run("on by default", func(t *testing.T) {
		root := t.TempDir()
		isolateGlobalConfig(t)
		writeProject(t, root, "demo")

		application, err := app.New(app.Options{Root: root})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		defer func() { _ = application.Close() }()

		if !slices.Contains(application.Agent.Tools().Names(), "memory_search") {
			t.Fatalf("Tools().Names() = %v, want the memory tools", application.Agent.Tools().Names())
		}
		if _, err := os.Stat(filepath.Join(root, ".ksh", "memory")); err != nil {
			t.Fatalf("a project that never mentioned the memory has no memory directory: %v", err)
		}
	})

	t.Run("off when disabled", func(t *testing.T) {
		root := t.TempDir()
		isolateGlobalConfig(t)
		writeProject(t, root, "demo")
		config := filepath.Join(root, ".ksh", "config.json")
		if err := os.WriteFile(config, []byte(`{"memory":{"enabled":false}}`), 0o600); err != nil {
			t.Fatalf("writing the memory config: %v", err)
		}

		application, err := app.New(app.Options{Root: root})
		if err != nil {
			t.Fatalf("New() error = %v", err)
		}
		defer func() { _ = application.Close() }()

		for _, name := range application.Agent.Tools().Names() {
			if strings.HasPrefix(name, "memory_") {
				t.Fatalf("a project with the memory off carries %q", name)
			}
		}
		if _, err := os.Stat(filepath.Join(root, ".ksh", "memory")); err == nil {
			t.Fatal("a project with the memory off created a memory directory")
		}
	})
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
	if want := memory.StaleSourceMissing + ": db/migrations"; stale.Items[0].Reason != want {
		t.Fatalf("stale reason = %q, want %q", stale.Items[0].Reason, want)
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

// TestAppMemoryReviewPagination pins the page window of the list actions,
// the same offset/limit/total contract as list_sessions: a page returns at
// most Limit items, Total keeps every match. Without a Limit the whole list
// comes back, as before.
func TestAppMemoryReviewPagination(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeMemory(t, root)
	writeSourcedRecord(t, root)
	writeProposal(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	first := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search", Limit: 1, Offset: 0})
	if first.Total != 2 || first.Count != 1 || len(first.Items) != 1 {
		t.Fatalf("first page = %+v, want 1 of 2", first)
	}
	second := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search", Limit: 1, Offset: 1})
	if second.Total != 2 || second.Count != 1 {
		t.Fatalf("second page = %+v, want the last one", second)
	}
	if second.Items[0].ID == first.Items[0].ID {
		t.Fatalf("pages overlap on %s", first.Items[0].ID)
	}
	past := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search", Limit: 1, Offset: 5})
	if past.Total != 2 || past.Count != 0 || len(past.Items) != 0 {
		t.Fatalf("past-the-end page = %+v, want empty", past)
	}
	whole := reviewOf(t, application, protocol.MemoryReviewParams{Action: "search"})
	if whole.Total != 2 || whole.Count != 2 {
		t.Fatalf("unpaginated search = %+v, want the whole list", whole)
	}
	inbox := reviewOf(t, application, protocol.MemoryReviewParams{Action: "inbox", Limit: 1})
	if inbox.Total != 1 || inbox.Count != 1 {
		t.Fatalf("inbox page = %+v, want the single proposal", inbox)
	}
	if _, err := application.Review(context.Background(), protocol.MemoryReviewParams{Action: "search", Limit: -1}); err == nil {
		t.Fatal("negative limit returned no error")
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

// TestAppMemoryReviewDetailShowsTheWholeRecord pins the detail action: a review
// screen expands a record of any tier into the fields a list leaves out, and the
// list itself stays a list of titles.
func TestAppMemoryReviewDetailShowsTheWholeRecord(t *testing.T) {
	root := t.TempDir()
	isolateGlobalConfig(t)
	writeProject(t, root, "demo")
	writeMemory(t, root)
	writeProposal(t, root)
	writeArchived(t, root)

	application, err := app.New(app.Options{Root: root})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	defer func() { _ = application.Close() }()

	tests := []struct {
		name string
		id   string
		want map[string]string
	}{
		{
			name: "a record of the notes tier",
			id:   "gotcha-redis-ttl",
			want: map[string]string{
				"id":     "gotcha-redis-ttl",
				"type":   "gotcha",
				"title":  "Кеш Redis живёт меньше, чем кажется",
				"суть":   "Записи кеша Redis истекают раньше, чем их пишут.",
				"эффект": "Проверять срок жизни записи перед тем, как на неё полагаться.",
				"файл":   "notes/gotcha/gotcha-redis-ttl.md",
			},
		},
		{
			name: "a record of the archive tier",
			id:   "convention-naming",
			want: map[string]string{
				"id":     "convention-naming",
				"type":   "convention",
				"status": "archived",
				"суть":   "Имя тестового файла начинается с test-.",
				"файл":   "archive/convention-naming.md",
			},
		},
		{
			name: "a proposal of the inbox, with the advice of the consolidator",
			id:   "decision-cache-ttl",
			want: map[string]string{
				"id":     "decision-cache-ttl",
				"type":   "decision",
				"origin": "agent",
				"суть":   "TTL кеша читается из config.json, а не зашит в код.",
				"почему": "Значение меняется на стенде, и код не должен его удваивать.",
				"эффект": "Агент меняет TTL в конфиге, а не в константе.",
				"задача": "Как задать TTL кеша на стенде?",
				"итог":   "worked",
				"подсказка консолидатора": "merge_into -> decision-config (дубликат)",
				"источники":               "internal/config/memory.go",
				"текст":                   "Текст записи: подробности про TTL.",
				"файл":                    "inbox/decision-cache-ttl.md",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			report := reviewOf(t, application, protocol.MemoryReviewParams{Action: "detail", RecordID: tc.id})
			if report.Action != "detail" || report.Count != 1 || len(report.Items) != 1 {
				t.Fatalf("detail report = %+v, want one item", report)
			}

			got := detailFields(report.Items[0])
			for field, want := range tc.want {
				if got[field] != want {
					t.Errorf("detail of %s: %s = %q, want %q", tc.id, field, got[field], want)
				}
			}
		})
	}

	// An unknown record is an error and not an empty card.
	if _, err := application.Review(context.Background(),
		protocol.MemoryReviewParams{Action: "detail", RecordID: "gotcha-nothing"}); err == nil {
		t.Fatal("detail of an unknown record returned no error")
	}

	// The list stays a list of titles: the fields of the detail do not ride it.
	list := reviewOf(t, application, protocol.MemoryReviewParams{Action: "inbox"})
	for _, item := range list.Items {
		if len(item.Detail) != 0 {
			t.Fatalf("the inbox list carries the detail of %s: %+v", item.ID, item)
		}
	}

	// The fields of a record reach a client in the order a review reads them.
	proposal := reviewOf(t, application, protocol.MemoryReviewParams{
		Action: "detail", RecordID: "decision-cache-ttl",
	})
	labels := make([]string, 0, len(proposal.Items[0].Detail))
	for _, field := range proposal.Items[0].Detail {
		labels = append(labels, field.Label)
	}
	wantLabels := []string{"суть", "почему", "эффект", "задача", "итог",
		"подсказка консолидатора", "источники", "текст", "файл"}
	if !slices.Equal(labels, wantLabels) {
		t.Errorf("detail labels = %v, want %v", labels, wantLabels)
	}
}

// detailFields is one review item as the named fields a test reads: the card
// fields by their own name, the fields of the record by their label. The age is a
// clock and not a fact of the record, so it stays out of the comparison.
func detailFields(item protocol.MemoryReviewItem) map[string]string {
	got := map[string]string{
		"id": item.ID, "type": item.Type, "status": item.Status, "origin": item.Origin,
		"title": item.Title, "updateOf": item.UpdateOf, "reason": item.Reason,
	}
	for _, field := range item.Detail {
		got[field.Label] = field.Value
	}

	return got
}

// writeProposal writes one proposal into the inbox, with every field the detail
// of a record carries.
func writeProposal(t *testing.T, root string) {
	t.Helper()

	record := `---
id: decision-cache-ttl
type: decision
status: active
origin: agent
title: TTL кеша задаёт конфиг
claim: TTL кеша читается из config.json, а не зашит в код.
why: Значение меняется на стенде, и код не должен его удваивать.
impact: Агент меняет TTL в конфиге, а не в константе.
problem: Как задать TTL кеша на стенде?
outcome: worked
sources:
  - path: internal/config/memory.go
created: 2026-12-15
updated: 2026-12-15
suggestion:
  action: merge_into
  target: decision-config
  reason: дубликат
---

Текст записи: подробности про TTL.
`

	path := filepath.Join(root, ".ksh", "memory", "inbox", "decision-cache-ttl.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// writeArchived writes one record into the archive tier: the detail reads a
// record of any tier, not only the live ones.
func writeArchived(t *testing.T, root string) {
	t.Helper()

	record := `---
id: convention-naming
type: convention
status: archived
origin: user
title: Имя тестового файла
claim: Имя тестового файла начинается с test-.
created: 2026-12-10
updated: 2026-12-10
---
`

	path := filepath.Join(root, ".ksh", "memory", "archive", "convention-naming.md")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(record), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}
