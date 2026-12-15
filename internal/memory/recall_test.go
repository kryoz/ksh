package memory

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/kryoz/ksh/internal/prompt"
)

func hit(id, title string) Hit {
	return Hit{Record: Record{ID: id, Title: title, Type: TypeDecision, Status: StatusActive}}
}

// TestInjectionStaysInsideTheBudgetIsTheSixthAcceptanceCriterion: no data, how
// ever long, makes the block larger than the budget it was given.
func TestInjectionStaysInsideTheBudget(t *testing.T) {
	hits := make([]Hit, 0, 64)
	for index := range 64 {
		hits = append(hits, hit("decision-rule-"+string(rune('a'+index%26))+string(rune('a'+index/26)),
			strings.Repeat("длинный заголовок записи о convention проекта. ", 20)))
	}

	for _, budget := range []int{50, 200, 1500, 8000} {
		injection := renderRecalled(hits, budget, 8)
		if got := prompt.EstimateTokens(injection.Text); got > budget {
			t.Errorf("budget %d: the block costs %d tokens", budget, got)
		}
		if injection.Tokens != prompt.EstimateTokens(injection.Text) {
			t.Errorf("budget %d: the reported size %d is not the size of the block", budget, injection.Tokens)
		}
	}
}

func TestInjectionOfATinyBudgetIsEmpty(t *testing.T) {
	injection := renderRecalled([]Hit{hit("decision-x", "Заголовок")}, 4, 8)
	if injection.Text != "" {
		t.Fatalf("a budget of 4 tokens produced %q", injection.Text)
	}
}

func TestInjectionNamesTheRecordsItCarries(t *testing.T) {
	injection := renderRecalled([]Hit{
		hit("decision-migrations-immutable", "Применённые миграции не редактируем"),
		{Record: Record{ID: "gotcha-redis-ttl", Title: "Кеш Redis", Type: TypeGotcha, Status: StatusActive}, Stale: "source changed"},
	}, 1500, 8)

	if len(injection.Records) != 2 {
		t.Fatalf("the block carries %+v", injection.Records)
	}
	if !strings.Contains(injection.Text, "decision-migrations-immutable") {
		t.Errorf("the block does not name the first record:\n%s", injection.Text)
	}
	if !strings.Contains(injection.Text, "possibly stale: source changed") {
		t.Errorf("the block does not mark the stale record:\n%s", injection.Text)
	}
	if !strings.HasPrefix(injection.Text, openTag) || !strings.HasSuffix(injection.Text, closeTag) {
		t.Errorf("the block is not wrapped:\n%s", injection.Text)
	}
	if !strings.Contains(injection.Text, caution) {
		t.Errorf("the block does not say what it is:\n%s", injection.Text)
	}
	if injection.Records[1].Path != "notes/gotcha/gotcha-redis-ttl.md" {
		t.Errorf("path = %q", injection.Records[1].Path)
	}
}

func TestSnapshotCarriesTheCoreTheBlockCarriesTheRecords(t *testing.T) {
	snapshot := renderCoreSnapshot("ядро проекта")
	if !strings.Contains(snapshot, "[core]") || !strings.Contains(snapshot, "ядро проекта") {
		t.Fatalf("the snapshot lost the core:\n%s", snapshot)
	}
	if !strings.HasPrefix(snapshot, openTag) || !strings.HasSuffix(snapshot, closeTag) {
		t.Fatalf("the snapshot is not wrapped:\n%s", snapshot)
	}

	injection := renderRecalled([]Hit{hit("decision-x", "Заголовок")}, 1500, 8)
	if !strings.Contains(injection.Text, "[recalled]") {
		t.Fatalf("the block does not mark what it recalled:\n%s", injection.Text)
	}
	if strings.Contains(injection.Text, "[core]") {
		t.Fatalf("the block carries the core the snapshot already holds:\n%s", injection.Text)
	}
}

func TestInjectionOfAnEmptyMemoryIsEmpty(t *testing.T) {
	injection := renderRecalled(nil, 1500, 8)
	if injection.Text != "" || len(injection.Records) != 0 {
		t.Fatalf("an empty memory produced %q", injection.Text)
	}
}

func TestInjectionStopsAtMaxHits(t *testing.T) {
	hits := make([]Hit, 0, 16)
	for range 16 {
		hits = append(hits, hit("decision-rule", "Правило проекта"))
	}

	injection := renderRecalled(hits, 100000, 3)
	if len(injection.Records) != 3 {
		t.Fatalf("the block carries %d records, want 3", len(injection.Records))
	}
}

func TestFitCoreCutsAtALineBoundary(t *testing.T) {
	core := strings.Repeat("одна строка ядра памяти\n", 400)

	trimmed := fitCore(core, 40)
	if strings.Count(trimmed, "\n") == 0 {
		t.Fatalf("the cut left one line: %q", trimmed)
	}
	if !strings.HasSuffix(strings.TrimSpace(trimmed), "ядра памяти") {
		t.Errorf("the cut ends mid-word: %q", trimmed)
	}
}

func TestFitCoreMarksACoreOverTheLimit(t *testing.T) {
	trimmed := fitCore(strings.Repeat("x", coreLimit*2), 100000)
	if !strings.Contains(trimmed, "обрезано") {
		t.Errorf("a core over the limit is cut without a word about it: %q", trimmed)
	}
	if len(trimmed) > coreLimit+64 {
		t.Errorf("the cut core is %d bytes, want at most the limit", len(trimmed))
	}
}

// TestFitCoreNeverSplitsACharacter pins the cut: the core is Russian text, and
// a limit counted in bytes lands in the middle of a multi-byte rune far more
// often than not. A block with a broken character in it is a bug, not a cut.
func TestFitCoreNeverSplitsACharacter(t *testing.T) {
	// Every rune here is two bytes, so the byte limit of the cut almost never
	// lands on a rune boundary.
	trimmed := fitCore(strings.Repeat("аб", coreLimit), 1_000_000)
	if !utf8.ValidString(trimmed) {
		t.Fatal("the cut of a Russian core produced invalid UTF-8")
	}
	if !strings.Contains(trimmed, "обрезано") {
		t.Errorf("the cut core lost the word about the cut: %q", trimmed)
	}
}

func TestCutBytesKeepsWholeRunes(t *testing.T) {
	text := strings.Repeat("а", 100) // two bytes a rune
	for cut := 0; cut <= len(text); cut++ {
		got := cutBytes(text, cut)
		if !utf8.ValidString(got) {
			t.Fatalf("cutBytes at %d produced invalid UTF-8", cut)
		}
		if len(got)%2 != 0 {
			t.Fatalf("cutBytes at %d kept %d bytes, want a whole number of runes", cut, len(got))
		}
	}
}
