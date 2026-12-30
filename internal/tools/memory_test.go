package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

// memoryStub is the memory the tools are pointed at: it answers with the hits a
// test scripted and remembers what the tool reported.
type memoryStub struct {
	hits       []MemoryHit
	record     MemoryRecord
	err        error
	used       []string
	violations []MemoryViolation
	proposed   []MemoryProposal
}

func (s *memoryStub) Search(context.Context, string, int) ([]MemoryHit, error) {
	return s.hits, s.err
}

func (s *memoryStub) Get(context.Context, string) (MemoryRecord, error) {
	return s.record, s.err
}

func (s *memoryStub) Propose(_ context.Context, p MemoryProposal) ([]MemoryViolation, error) {
	s.proposed = append(s.proposed, p)

	return s.violations, s.err
}

func (s *memoryStub) Used(via string) {
	s.used = append(s.used, via)
}

func TestMemorySearchReturnsOneLinePerRecord(t *testing.T) {
	stub := &memoryStub{hits: []MemoryHit{
		{ID: "decision-migrations", Title: "Миграции неизменяемы", Path: "notes/decision/decision-migrations.md"},
		{ID: "gotcha-redis", Title: "Кеш Redis", Stale: "source changed", Path: "notes/gotcha/gotcha-redis.md"},
	}}

	result, err := NewMemorySearch(stub).Execute(context.Background(),
		json.RawMessage(`{"query":"кеш"}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute returned an error: %s", result.Content)
	}
	for _, want := range []string{"decision-migrations", "gotcha-redis", "possibly stale: source changed"} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("the result lost %q:\n%s", want, result.Content)
		}
	}
}

func TestMemorySearchOfNothing(t *testing.T) {
	result, err := NewMemorySearch(&memoryStub{}).Execute(context.Background(),
		json.RawMessage(`{"query":"ничего"}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if result.IsError {
		t.Fatalf("an empty memory is not an error: %s", result.Content)
	}
}

func TestMemorySearchRefusesAnEmptyQuery(t *testing.T) {
	result, err := NewMemorySearch(&memoryStub{}).Execute(context.Background(),
		json.RawMessage(`{"query":"   "}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if !result.IsError {
		t.Fatal("an empty query was accepted")
	}
}

func TestMemorySearchRefusesMalformedArguments(t *testing.T) {
	result, err := NewMemorySearch(&memoryStub{}).Execute(context.Background(),
		json.RawMessage(`{"query":`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if !result.IsError {
		t.Fatal("malformed arguments were accepted")
	}
}

func TestMemoryGetReturnsTheWholeRecord(t *testing.T) {
	stub := &memoryStub{record: MemoryRecord{
		ID:     "decision-migrations",
		Title:  "Миграции неизменяемы",
		Claim:  "Применённые миграции правке не подлежат.",
		Why:    "Они уже накатаны на окружениях.",
		Impact: "Создать новую миграцию вместо правки старой.",
		Type:   "decision",
		Status: "active",
		Origin: "agent",
		Path:   "notes/decision/decision-migrations.md",
	}}

	result, err := NewMemoryGet(stub).Execute(context.Background(),
		json.RawMessage(`{"id":"decision-migrations"}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute returned an error: %s", result.Content)
	}
	for _, want := range []string{"decision-migrations", "правке не подлежат", "Создать новую миграцию", "notes/decision/"} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("the record lost %q:\n%s", want, result.Content)
		}
	}
	if len(stub.used) != 1 || stub.used[0] != "get" {
		t.Errorf("used = %v, want the read reported", stub.used)
	}
}

func TestMemoryGetRefusesAnEmptyID(t *testing.T) {
	result, err := NewMemoryGet(&memoryStub{}).Execute(context.Background(),
		json.RawMessage(`{"id":""}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if !result.IsError {
		t.Fatal("an empty identifier was accepted")
	}
}

func TestMemoryGetReportsAMissingRecord(t *testing.T) {
	stub := &memoryStub{err: errors.New("memory: record not found")}

	result, err := NewMemoryGet(stub).Execute(context.Background(),
		json.RawMessage(`{"id":"decision-nope"}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if !result.IsError {
		t.Fatal("a missing record was not reported")
	}
	if len(stub.used) != 0 {
		t.Errorf("a record that was not read was reported as used: %v", stub.used)
	}
}

// TestMemoryToolsAreReadOnly pins the second acceptance criterion: the model has
// no tool that writes a record, so it cannot reach the memory but through the
// Gate and a review.
func TestMemoryToolsAreReadOnly(t *testing.T) {
	registry := NewRegistry(NewMemorySearch(&memoryStub{}), NewMemoryGet(&memoryStub{}))

	for _, name := range registry.Names() {
		switch name {
		case "memory_search", "memory_get":
		default:
			t.Errorf("the memory exposes %q, want only the two readers", name)
		}
	}
}

// TestMemoryProposePassesWhyThrough pins the why of a decision: it is parsed
// from the arguments and reaches the source, so the Gate does not refuse a
// proposal whose reason was given.
func TestMemoryProposePassesWhyThrough(t *testing.T) {
	stub := &memoryStub{}
	result, err := NewMemoryPropose(stub).Execute(context.Background(),
		json.RawMessage(`{"type":"decision","key":"fallback-model","title":"Модель по умолчанию","claim":"Без ключа работает основная модель.","why":"Пустой ключ не должен выключать автоматику.","impact":"Агент не задаёт consolidate.model зря."}`), nil)
	if err != nil {
		t.Fatalf("Execute error = %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute returned an error: %s", result.Content)
	}
	if len(stub.proposed) != 1 {
		t.Fatalf("proposed = %d, want one", len(stub.proposed))
	}
	if stub.proposed[0].Why != "Пустой ключ не должен выключать автоматику." {
		t.Fatalf("Why = %q, want the reason from the arguments", stub.proposed[0].Why)
	}
}
