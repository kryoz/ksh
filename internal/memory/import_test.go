package memory

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeWikiPage writes one page of a test wiki under the project root.
func writeWikiPage(t *testing.T, root, rel, text string) {
	t.Helper()

	path := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
}

// importAnswer renders the strict JSON of an import answer: one proposal per
// key, each citing the wiki page of the same number. The key named in refuse
// loses its impact, which is what the Gate refuses a record for.
func importAnswer(refuse string, keys ...string) string {
	const validImpact = `"Агент проверяет TTL кеша перед тем, как искать причину."`

	parts := make([]string, 0, len(keys))
	for i, key := range keys {
		impact := validImpact
		if key == refuse {
			impact = `""`
		}
		parts = append(parts, `{"type":"gotcha","key":"`+key+`",`+
			`"title":"Кеш Redis истекает раньше настройки",`+
			`"claim":"Записи кеша истекают быстрее, чем обещает настройка окружения.",`+
			`"impact":`+impact+`,`+
			`"sources":[".llm-wiki/wiki/cache-`+fmt.Sprint(i)+`.md"]}`)
	}

	return `{"proposals":[` + strings.Join(parts, ",") + `]}`
}

func TestImportRunsTheWikiThroughTheGate(t *testing.T) {
	const page = "---\ntype: concept\ntitle: Кеш Redis\nslug: redis-cache\n---\n\nЗаписи кеша истекают быстрее, чем обещает настройка.\n"

	tests := []struct {
		name    string
		pages   int
		answers []string
		maxRun  int
		maxSess int
		spend   int
		twice   bool
		outside bool
		direct  bool
		errCall int
		obs     bool
		want    ImportReport
		wantErr string
	}{
		{
			name:    "two pages become two inbox records",
			pages:   2,
			answers: []string{importAnswer("", "redis-cache-0", "redis-cache-1")},
			want:    ImportReport{Scanned: 2, Proposed: 2, Accepted: 2},
		},
		{
			name:    "a proposal the gate refuses is counted, not written",
			pages:   2,
			answers: []string{importAnswer("redis-cache-1", "redis-cache-0", "redis-cache-1")},
			want:    ImportReport{Scanned: 2, Proposed: 2, Accepted: 1, Rejected: 1},
		},
		{
			name:    "a second run of an unchanged page is a duplicate",
			pages:   1,
			answers: []string{importAnswer("", "redis-cache-0"), importAnswer("", "redis-cache-0")},
			twice:   true,
			want:    ImportReport{Scanned: 1, Proposed: 1, Duplicate: 1},
		},
		{
			name:    "the run cap bounds the writes of one batch",
			pages:   2,
			answers: []string{importAnswer("", "redis-cache-0", "redis-cache-1")},
			maxRun:  1,
			want:    ImportReport{Scanned: 2, Proposed: 2, Accepted: 1, Capped: 1},
		},
		{
			name:    "the run cap stops reading the next batches",
			pages:   6,
			answers: []string{importAnswer("", "redis-cache-0")},
			maxRun:  1,
			want:    ImportReport{Scanned: 5, Proposed: 1, Accepted: 1, Capped: 0, Left: 1},
		},
		{
			name:    "the session budget does not count an import",
			pages:   2,
			answers: []string{importAnswer("", "redis-cache-0", "redis-cache-1")},
			maxSess: 1,
			spend:   1,
			want:    ImportReport{Scanned: 2, Proposed: 2, Accepted: 2},
		},
		{
			name:    "a run no answer of which parses is an error",
			pages:   1,
			answers: []string{"Я подумал и решил, что страницы полезны."},
			wantErr: "не разобран",
			want:    ImportReport{Failed: 1},
		},
		{
			name:    "a proposal citing a page the run did not read is rejected",
			pages:   1,
			answers: []string{`{"proposals":[{"type":"gotcha","key":"foreign","title":"T","claim":"C","impact":"I","sources":["README.md"]}]}`},
			want:    ImportReport{Scanned: 1, Proposed: 1, Rejected: 1},
		},
		{
			name:    "a batch the model fails on mid-run is failed pages, the rest is kept",
			pages:   6,
			answers: []string{importAnswer("", "redis-cache-0"), "Не разобрался."},
			want:    ImportReport{Scanned: 5, Proposed: 1, Accepted: 1, Failed: 1},
		},
		{
			name:    "a model error mid-run returns the partial report with the error",
			pages:   6,
			answers: []string{importAnswer("", "redis-cache-0")},
			errCall: 2,
			wantErr: "модель импорта",
			want:    ImportReport{Scanned: 5, Proposed: 1, Accepted: 1},
		},
		{
			name:  "a proposal the cap drops but the store has is a duplicate",
			pages: 2,
			answers: func() []string {
				entry := `{"type":"gotcha","key":"redis-cache-0","title":"Кеш Redis истекает раньше настройки",` +
					`"claim":"Записи кеша истекают быстрее, чем обещает настройка окружения.",` +
					`"impact":"Агент проверяет TTL кеша перед тем, как искать причину.",` +
					`"sources":[".llm-wiki/wiki/cache-0.md"]}`

				return []string{`{"proposals":[` + entry + "," + entry + `]}`}
			}(),
			maxRun: 1,
			want:   ImportReport{Scanned: 2, Proposed: 2, Accepted: 1, Duplicate: 1},
		},
		{
			name:    "a direct project still reviews an import in the inbox",
			pages:   2,
			answers: []string{importAnswer("", "redis-cache-0", "redis-cache-1")},
			direct:  true,
			want:    ImportReport{Scanned: 2, Proposed: 2, Accepted: 2},
		},
		{
			name:    "a wiki outside the project root is refused",
			outside: true,
			wantErr: "вне корня проекта",
		},
		{
			name:    "a wiki of observations alone has nothing to import",
			obs:     true,
			wantErr: "нет страниц wiki",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service, root := reviewService(t)
			if tc.maxRun > 0 {
				service.cfg.Write.MaxImportPerRun = tc.maxRun
			}
			if tc.maxSess > 0 {
				service.cfg.Write.MaxProposalsPerSession = tc.maxSess
			}
			if tc.direct {
				service.cfg.Write.Mode = WriteDirect
			}
			for i := 0; i < tc.spend; i++ {
				if _, _, err := service.propose(context.Background(), "test", goodProposal()); err != nil {
					t.Fatalf("propose() error = %v", err)
				}
			}

			for i := 0; i < tc.pages; i++ {
				writeWikiPage(t, root,
					fmt.Sprintf(".llm-wiki/wiki/cache-%d.md", i), page)
			}
			writeWikiPage(t, root, ".llm-wiki/raw/capture-note.md", page)

			if tc.obs {
				writeWikiPage(t, root, ".llm-wiki/wiki/sources/obs-1.md",
					"---\nstatus: observation\n---\n\n"+page)
			}
			dir := filepath.Join(root, ".llm-wiki")
			if tc.outside {
				dir = filepath.Join(root, "..", "wiki-outside")
			}

			llm := &fakeLLM{answers: tc.answers}
			if tc.errCall > 0 {
				llm.err = errors.New("boom")
				llm.errAfter = tc.errCall
			}
			report, err := service.Import(context.Background(), llm, dir)
			if tc.twice {
				report, err = service.Import(context.Background(), llm, dir)
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("Import() error = %v, want it to contain %q", err, tc.wantErr)
				}
			} else if err != nil {
				t.Fatalf("Import() error = %v", err)
			}
			if report != tc.want {
				t.Fatalf("Import() = %+v, want %+v", report, tc.want)
			}

			if tc.wantErr != "" || tc.twice || tc.outside {
				return
			}

			if !strings.Contains(llm.prompts[0], ".llm-wiki/wiki/cache-0.md") {
				t.Fatalf("the model prompt names no page path: %q", llm.prompts[0])
			}
			if strings.Contains(llm.prompts[0], ".llm-wiki/raw/capture-note.md") {
				t.Fatalf("the model prompt read the raw/ capture: %q", llm.prompts[0])
			}

			if tc.maxRun > 0 && tc.maxRun <= tc.want.Accepted {
				return
			}

			inbox, err := service.Inbox(context.Background())
			if err != nil {
				t.Fatalf("Inbox() error = %v", err)
			}
			if len(inbox) != tc.want.Accepted+tc.spend {
				t.Fatalf("Inbox() has %d records, want %d", len(inbox), tc.want.Accepted+tc.spend)
			}
			for _, item := range inbox {
				if len(item.Record.Sources) != 0 {
					t.Fatalf("record %s keeps wiki sources %+v", item.Record.ID, item.Record.Sources)
				}
				if item.Record.Origin != OriginImport && item.Record.Origin != OriginAgent {
					t.Fatalf("record %s has origin %q", item.Record.ID, item.Record.Origin)
				}
			}
		})
	}
}

// TestImportLogsProgress pins the log of a run: one line opens it and one
// line per read batch moves it, so the console watches the work before the
// summary prints.
func TestImportLogsProgress(t *testing.T) {
	const page = "---\ntype: concept\ntitle: Кеш Redis\nslug: redis-cache\n---\n\nЗаписи кеша истекают быстрее, чем обещает настройка.\n"

	tests := []struct {
		name    string
		pages   int
		answers []string
		maxRun  int
		want    []string
		notWant []string
	}{
		{
			name:  "a line opens the run and every read batch closes with one",
			pages: 6,
			answers: []string{
				importAnswer("", "redis-cache-0", "redis-cache-1"),
				`{"proposals":[{"type":"gotcha","key":"redis-cache-5","title":"Кеш Redis истекает раньше настройки",` +
					`"claim":"Записи кеша истекают быстрее, чем обещает настройка окружения.",` +
					`"impact":"Агент проверяет TTL кеша перед тем, как искать причину.",` +
					`"sources":[".llm-wiki/wiki/cache-5.md"]}]}`,
			},
			want: []string{
				"memory: import reads 6 pages in 2 batches",
				"memory: import read 5 of 6 pages, accepted 2, duplicates 0, rejected 0",
				"memory: import read 6 of 6 pages, accepted 3, duplicates 0, rejected 0",
			},
		},
		{
			name:    "a batch no answer of which parses logs its own line instead of progress",
			pages:   6,
			answers: []string{importAnswer("", "redis-cache-0"), "Не разобрался."},
			want: []string{
				"memory: import reads 6 pages in 2 batches",
				"memory: import read 5 of 6 pages, accepted 1, duplicates 0, rejected 0",
				"memory: import answer is not valid JSON, batch of 1 pages left unwritten",
			},
			notWant: []string{"read 6 of 6"},
		},
		{
			name:    "the cap stops the run after the batch that filled it",
			pages:   6,
			answers: []string{importAnswer("", "redis-cache-0")},
			maxRun:  1,
			want: []string{
				"memory: import reads 6 pages in 2 batches",
				"memory: import read 5 of 6 pages, accepted 1, duplicates 0, rejected 0",
			},
			notWant: []string{"read 6 of 6"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			service, root := reviewService(t)
			if tc.maxRun > 0 {
				service.cfg.Write.MaxImportPerRun = tc.maxRun
			}
			for i := 0; i < tc.pages; i++ {
				writeWikiPage(t, root,
					fmt.Sprintf(".llm-wiki/wiki/cache-%d.md", i), page)
			}

			logs := &bytes.Buffer{}
			log.SetOutput(logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			report, err := service.Import(context.Background(), &fakeLLM{answers: tc.answers}, filepath.Join(root, ".llm-wiki"))
			if err != nil {
				t.Fatalf("Import() error = %v", err)
			}
			if report.Scanned+report.Failed+report.Left != tc.pages {
				t.Fatalf("Import() miscounted its pages: report %+v, pages %d", report, tc.pages)
			}

			for _, line := range tc.want {
				if !strings.Contains(logs.String(), line) {
					t.Fatalf("Import() log misses %q:\n%s", line, logs.String())
				}
			}
			for _, line := range tc.notWant {
				if strings.Contains(logs.String(), line) {
					t.Fatalf("Import() log carries %q:\n%s", line, logs.String())
				}
			}
		})
	}
}

func TestWikiPagesReadsTheStructure(t *testing.T) {
	service, root := reviewService(t)

	const (
		concept = "---\ntype: concept\ntitle: \"Кеш Redis\"\nslug: redis-cache\ntags:\n  - cache\nstatus: active\n---\n\nЗаписи кеша истекают быстрее настройки.\n"
	)

	writeWikiPage(t, root, ".llm-wiki/wiki/concepts/redis-cache.md", concept)
	writeWikiPage(t, root, ".llm-wiki/wiki/index.md", concept)
	writeWikiPage(t, root, ".llm-wiki/wiki/concepts/index.md", concept)
	writeWikiPage(t, root, ".llm-wiki/wiki/log.md", concept)
	writeWikiPage(t, root, ".llm-wiki/WIKI_SCHEMA.md", concept)
	writeWikiPage(t, root, ".llm-wiki/wiki/sources/obs-2026-12-10-todo.md",
		"---\ntype: source\nslug: obs-2026-12-10-todo\nstatus: observation\n---\n\nДобавлена колонка плана в TUI.\n")
	writeWikiPage(t, root, ".llm-wiki/wiki/concepts/plain.md", "Страница без frontmatter.\n")

	pages, err := service.wikiPages(filepath.Join(root, ".llm-wiki"))
	if err != nil {
		t.Fatalf("wikiPages() error = %v", err)
	}
	if len(pages) != 2 {
		t.Fatalf("wikiPages() returned %d pages, want 2: %+v", len(pages), pages)
	}

	want := []importPage{
		{Path: ".llm-wiki/wiki/concepts/plain.md", Text: "Страница без frontmatter."},
		{Path: ".llm-wiki/wiki/concepts/redis-cache.md", Type: "concept", Slug: "redis-cache", Text: "Записи кеша истекают быстрее настройки."},
	}
	for i := range want {
		if pages[i] != want[i] {
			t.Fatalf("wikiPages()[%d] = %+v, want %+v", i, pages[i], want[i])
		}
	}
}

func TestPageHeadKeepsWholeRunes(t *testing.T) {
	tests := []struct {
		name string
		text string
		max  int
		want string
	}{
		{
			name: "a short text is kept whole",
			text: "строка",
			max:  100,
			want: "строка",
		},
		{
			name: "the cut drops a broken rune at the edge",
			text: "абвгд",
			max:  7,
			want: "абв",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := pageHead(tc.text, tc.max); got != tc.want {
				t.Fatalf("pageHead() = %q, want %q", got, tc.want)
			}
		})
	}
}
