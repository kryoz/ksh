package memory

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/memory/obs"
)

// fakeLLM answers every call with one scripted text and records the prompts it
// read, so a test can pin what the run asked the model.
type fakeLLM struct {
	answers []string
	err     error
	// errAfter fails the call that would be number errAfter; zero means a
	// run that never fails mid-way.
	errAfter int

	prompts []string
}

func (f *fakeLLM) Complete(ctx context.Context, system, user string) (Completion, error) {
	// A call fails before it reads an answer: a permanent error fails every
	// call, errAfter fails only the call of that number.
	if f.err != nil && (f.errAfter == 0 || len(f.prompts) >= f.errAfter-1) {
		return Completion{}, f.err
	}
	f.prompts = append(f.prompts, system+"\x00"+user)
	answer := f.answers[0]
	f.answers = f.answers[1:]

	return Completion{Text: answer, TokensIn: 10, TokensOut: 5}, nil
}

// fillInbox puts n proposals into the inbox of a test service.
func fillInbox(t *testing.T, service *Service, n int) []string {
	t.Helper()

	ids := make([]string, 0, n)
	for i := 0; i < n; i++ {
		proposal := goodProposal()
		proposal.Key = proposal.Key + "-" + string(rune('a'+i))
		if _, err := service.Propose(context.Background(), "test", proposal); err != nil {
			t.Fatalf("Propose() error = %v", err)
		}
		ids = append(ids, proposal.ID())
	}

	return ids
}

func TestConsolidateWritesSuggestionsIntoTheFiles(t *testing.T) {
	service, _ := reviewService(t)
	ids := fillInbox(t, service, 2)
	notes := goodProposal()
	if _, violations, err := service.Remember(context.Background(), notes); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + ids[0] + `","action":"promote","reason":"новая и полезная"},` +
			`{"id":"` + ids[1] + `","action":"merge_into","target":"` + notes.ID() + `","reason":"повторяет соседа"}]}`,
	}}

	report, err := service.Consolidate(context.Background(), llm)
	if err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
	if report.Scanned != 2 || report.Suggested != 2 {
		t.Fatalf("Consolidate() = %+v, want 2 scanned and 2 suggested", report)
	}
	if report.ByAction[SuggestPromote] != 1 || report.ByAction[SuggestMergeInto] != 1 {
		t.Fatalf("ByAction = %+v, want one promote and one merge_into", report.ByAction)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	for _, item := range inbox {
		if item.Record.ID != ids[1] {
			continue
		}
		if item.Suggestion == nil || item.Suggestion.Action != SuggestMergeInto {
			t.Fatalf("Inbox() suggestion of %s = %+v, want a merge_into", ids[1], item.Suggestion)
		}
	}

	// The advice survives the file: a suggestion is frontmatter, not memory.
	parsed, err := service.store.Get(ids[1])
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if parsed.Suggestion == nil || parsed.Suggestion.Target != notes.ID() {
		t.Fatalf("Get() suggestion = %+v, want the target on the file", parsed.Suggestion)
	}
}

func TestConsolidateLeavesTheInboxUntouchedWhenTheAnswerIsNotJSON(t *testing.T) {
	service, _ := reviewService(t)
	fillInbox(t, service, 1)

	llm := &fakeLLM{answers: []string{"Я подумал и решил, что записи полезны."}}

	if _, err := service.Consolidate(context.Background(), llm); err == nil {
		t.Fatal("Consolidate() error = nil, want a parse failure")
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if inbox[0].Suggestion != nil {
		t.Fatalf("Inbox() suggestion = %+v, want the record untouched", inbox[0].Suggestion)
	}
}

func TestConsolidateDropsSuggestionsItCannotTrust(t *testing.T) {
	service, _ := reviewService(t)
	ids := fillInbox(t, service, 3)

	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + ids[0] + `","action":"obliterate","reason":"нет такого действия"},` +
			`{"id":"inventeed-id","action":"promote"},` +
			`{"id":"` + ids[1] + `","action":"supersede","reason":"без цели"},` +
			`{"id":"` + ids[2] + `","action":"discard","reason":"дубль"}]}`,
	}}

	report, err := service.Consolidate(context.Background(), llm)
	if err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
	if report.Suggested != 1 || report.ByAction[SuggestDiscard] != 1 {
		t.Fatalf("Consolidate() = %+v, want one discard and nothing else", report)
	}
}

func TestConsolidateRefusesToRunTwice(t *testing.T) {
	service, _ := reviewService(t)
	fillInbox(t, service, 1)

	// A gate that never answers keeps the first run inside the mutex.
	llm := &fakeLLM{err: errors.New("завис")}
	if _, err := service.Consolidate(context.Background(), llm); err == nil {
		t.Fatal("Consolidate() error = nil, want the model error")
	}

	// The failed run released the lock: the next one goes through.
	llm2 := &fakeLLM{answers: []string{`{"suggestions":[]}`}}
	if _, err := service.Consolidate(context.Background(), llm2); err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
}

func TestConsolidateOnAnEmptyInboxAsksTheModelForNothing(t *testing.T) {
	service, _ := reviewService(t)

	llm := &fakeLLM{}
	report, err := service.Consolidate(context.Background(), llm)
	if err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
	if report.Scanned != 0 || len(llm.prompts) != 0 {
		t.Fatalf("Consolidate() = %+v with %d calls, want an empty run", report, len(llm.prompts))
	}
}

func TestConsolidateShowsTheNeighborsOfARecord(t *testing.T) {
	service, _ := reviewService(t)
	fillInbox(t, service, 1)
	notes := goodProposal()
	if _, violations, err := service.Remember(context.Background(), notes); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}

	llm := &fakeLLM{answers: []string{`{"suggestions":[]}`}}
	if _, err := service.Consolidate(context.Background(), llm); err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}
	if len(llm.prompts) != 1 {
		t.Fatalf("calls = %d, want one", len(llm.prompts))
	}
	if !strings.Contains(llm.prompts[0], notes.ID()) {
		t.Fatalf("the prompt does not name the neighbor record %s", notes.ID())
	}
}

func TestOnCompactionWritesOnlyWhatTheGateAccepts(t *testing.T) {
	service, _ := reviewService(t)

	llm := &fakeLLM{answers: []string{`{"proposals":[` +
		`{"type":"decision","key":"cache-ttl","title":"TTL кеша час","claim":"Кеш живёт час.","why":"Дольше - устаревшие данные.","impact":"Агент ставит TTL один час."},` +
		`{"type":"gotcha","key":"no-impact","title":"Без impact","claim":"Запись без влияния."}` +
		`]}`}}

	if err := service.OnCompaction(context.Background(), llm, "user: обсудили кеш", "сессия о кеше"); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 1 || inbox[0].Record.ID != "decision-cache-ttl" {
		t.Fatalf("Inbox() = %+v, want one accepted proposal", inbox)
	}
	if inbox[0].Record.Origin != OriginAgent {
		t.Fatalf("Origin = %s, want agent", inbox[0].Record.Origin)
	}
}

func TestOnCompactionStopsAtTheCaptureLimit(t *testing.T) {
	service, _ := reviewService(t)
	service.cfg.Write.MaxCaptureOnCompaction = 2

	var answers strings.Builder
	answers.WriteString(`{"proposals":[`)
	for i := 0; i < 4; i++ {
		if i > 0 {
			answers.WriteString(",")
		}
		answers.WriteString(`{"type":"decision","key":"capture-` + string(rune('a'+i)) + `",` +
			`"title":"Захват номер","claim":"Знание номер.","why":"Причина.","impact":"Действие."}`)
	}
	answers.WriteString("]}")

	llm := &fakeLLM{answers: []string{answers.String()}}
	if err := service.OnCompaction(context.Background(), llm, "user: диалог", "сводка"); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}

	inbox, err := service.Inbox(context.Background())
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(inbox) != 2 {
		t.Fatalf("Inbox() holds %d records, want the cap of 2", len(inbox))
	}
}

func TestOnCompactionWithoutAModelIsANoop(t *testing.T) {
	service, _ := reviewService(t)

	if err := service.OnCompaction(context.Background(), nil, "user: диалог", "сводка"); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}
	if err := service.OnCompaction(context.Background(), &fakeLLM{}, "  ", ""); err != nil {
		t.Fatalf("OnCompaction() error = %v", err)
	}
}

func TestParseSuggestionsReadsThroughTheFence(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		count int
	}{
		{
			name:  "bare JSON",
			text:  `{"suggestions":[{"id":"a","action":"promote"}]}`,
			count: 1,
		},
		{
			name:  "a markdown fence around the JSON",
			text:  "Вот мой ответ:\n```json\n{\"suggestions\":[{\"id\":\"a\",\"action\":\"discard\"}]}\n```",
			count: 1,
		},
		{
			name:  "prose before and after",
			text:  `Итог: {"suggestions":[]} - конец.`,
			count: 0,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			items, err := parseSuggestions(test.text)
			if err != nil {
				t.Fatalf("parseSuggestions() error = %v", err)
			}
			if len(items) != test.count {
				t.Fatalf("parseSuggestions() = %d items, want %d", len(items), test.count)
			}
		})
	}
}

func TestParseSuggestionsRefusesProseWithoutAnObject(t *testing.T) {
	if _, err := parseSuggestions("никакого JSON здесь нет"); err == nil {
		t.Fatal("parseSuggestions() error = nil, want a refusal")
	}
}

// TestConsolidatorMetricsCountTheRun pins what a run leaves in the recorder:
// the counters are the number a review screen and Prometheus both read.
func TestConsolidatorMetricsCountTheRun(t *testing.T) {
	service, _ := reviewService(t)
	fillInbox(t, service, 1)

	recorder := obs.NewCounters()
	service.rec = recorder

	llm := &fakeLLM{answers: []string{`{"suggestions":[{"id":"decision-migrations-immutable-a","action":"promote"}]}`}}
	if _, err := service.Consolidate(context.Background(), llm); err != nil {
		t.Fatalf("Consolidate() error = %v", err)
	}

	stats := recorder.Stats()
	if stats.Consolidations["ok"] != 1 {
		t.Fatalf("Consolidations = %+v, want one ok run", stats.Consolidations)
	}
	if stats.Suggestions[SuggestPromote] != 1 {
		t.Fatalf("Suggestions = %+v, want one promote", stats.Suggestions)
	}
	if stats.ConsolidationTokensIn != 10 || stats.ConsolidationTokensOut != 5 {
		t.Fatalf("tokens = %d in, %d out, want what the fake answered",
			stats.ConsolidationTokensIn, stats.ConsolidationTokensOut)
	}
}

func rememberNote(t *testing.T, service *Service, key string) string {
	t.Helper()
	proposal := goodProposal()
	proposal.Key = key
	if _, violations, err := service.Remember(context.Background(), proposal); err != nil || len(violations) > 0 {
		t.Fatalf("Remember() error = %v, violations = %+v", err, violations)
	}
	return proposal.ID()
}

func TestConsolidateNotesWritesSuggestionsAndSkipsAdvised(t *testing.T) {
	service, _ := reviewService(t)
	dup := rememberNote(t, service, "dup-note")
	keep := rememberNote(t, service, "keep-note")

	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + dup + `","action":"merge_into","target":"` + keep + `","reason":"дубль"},` +
			`{"id":"` + keep + `","action":"keep","reason":"актуальна"}]}`,
	}}
	report, err := service.ConsolidateNotes(context.Background(), llm)
	if err != nil {
		t.Fatalf("ConsolidateNotes() error = %v", err)
	}
	if report.Scanned != 2 || report.Suggested != 2 {
		t.Fatalf("ConsolidateNotes() = %+v, want 2 scanned and 2 suggested", report)
	}
	if report.ByAction[SuggestMergeInto] != 1 || report.ByAction[SuggestKeep] != 1 {
		t.Fatalf("ByAction = %+v, want one merge_into and one keep", report.ByAction)
	}
	stored, err := service.store.Get(dup)
	// The notes run applies the suggestion at once: dup is superseded.
	if err != nil {
		t.Fatalf("Get(%s) error = %v", dup, err)
	}
	if stored.Status != StatusSuperseded || stored.SupersededBy != keep {
		t.Fatalf("Get(%s) = status %s superseded_by %s, want superseded by %s", dup, stored.Status, stored.SupersededBy, keep)
	}
	if len(report.Changes) != 2 || !report.Changes[0].Applied || !report.Changes[1].Applied {
		t.Fatalf("Changes = %+v, want both applied", report.Changes)
	}
	// A second run sees the kept note again (it has no pending suggestion) and
	// asks the model for nothing new.
	llm2 := &fakeLLM{answers: []string{`{"suggestions":[]}`}}
	if report, err := service.ConsolidateNotes(context.Background(), llm2); err != nil || report.Scanned != 1 {
		t.Fatalf("second ConsolidateNotes() = %+v, %v, want one scanned", report, err)
	}
}

func TestConsolidateNotesDropsBadSuggestions(t *testing.T) {
	service, _ := reviewService(t)
	note := rememberNote(t, service, "only-note")

	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + note + `","action":"promote"},` +
			`{"id":"` + note + `","action":"merge_into","target":"` + note + `"},` +
			`{"id":"` + note + `","action":"archive","reason":"устарела"}]}`,
	}}
	report, err := service.ConsolidateNotes(context.Background(), llm)
	if err != nil {
		t.Fatalf("ConsolidateNotes() error = %v", err)
	}
	if report.Suggested != 1 || report.ByAction[SuggestArchive] != 1 {
		t.Fatalf("ConsolidateNotes() = %+v, want one archive", report)
	}
	if _, err := service.store.GetFrom(TierNotes, note); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetFrom(notes, %s) error = %v, want the record archived at once", note, err)
	}
}

func TestApplySuggestionSupersedesDuplicateAndArchives(t *testing.T) {
	service, _ := reviewService(t)
	dup := rememberNote(t, service, "dup-apply")
	target := rememberNote(t, service, "target-apply")
	stale := rememberNote(t, service, "stale-apply")

	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + dup + `","action":"merge_into","target":"` + target + `"},` +
			`{"id":"` + stale + `","action":"archive"}]}`,
	}}
	if _, err := service.ConsolidateNotes(context.Background(), llm); err != nil {
		t.Fatalf("ConsolidateNotes() error = %v", err)
	}

	// The notes run applies at once: dup is superseded, stale is archived.
	stored, err := service.store.Get(dup)
	if err != nil {
		t.Fatalf("Get(%s) error = %v", dup, err)
	}
	if stored.Status != StatusSuperseded || stored.SupersededBy != target {
		t.Fatalf("Get(%s) = status %s superseded_by %s, want superseded by %s", dup, stored.Status, stored.SupersededBy, target)
	}
	if _, err := service.store.GetFrom(TierNotes, stale); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetFrom(notes, %s) error = %v, want the record in archive", stale, err)
	}
	if err := service.ApplySuggestion(context.Background(), target); err == nil {
		t.Fatal("ApplySuggestion() on a record without a suggestion = nil, want an error")
	}
}

func TestConsolidateNotesWritesRunLog(t *testing.T) {
	service, _ := reviewService(t)
	dup := rememberNote(t, service, "dup-log")
	keep := rememberNote(t, service, "keep-log")
	llm := &fakeLLM{answers: []string{
		`{"suggestions":[` +
			`{"id":"` + dup + `","action":"merge_into","target":"` + keep + `","reason":"дубль"},` +
			`{"id":"` + keep + `","action":"keep","reason":"актуальна"}]}`,
	}}
	if _, err := service.ConsolidateNotes(context.Background(), llm); err != nil {
		t.Fatalf("ConsolidateNotes() error = %v", err)
	}
	data, err := os.ReadFile(filepath.Join(service.store.Root(), "consolidations.log"))
	if err != nil {
		t.Fatalf("ReadFile(consolidations.log) error = %v", err)
	}
	if !strings.Contains(string(data), "консолидация notes") ||
		!strings.Contains(string(data), "merge_into: "+dup+" -> "+keep) ||
		!strings.Contains(string(data), "(применено)") {
		t.Fatalf("consolidations.log = %q, want a formatted run block", data)
	}
}
