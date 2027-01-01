package memory

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gateRoot is a project root with one file a source may name.
func gateRoot(t *testing.T) string {
	t.Helper()

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("# проект\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	return root
}

// goodProposal is a proposal that passes every rule: the baseline a test breaks
// one field of at a time.
func goodProposal() Proposal {
	return Proposal{
		Type:   TypeDecision,
		Key:    "migrations-immutable",
		Title:  "Применённые миграции не редактируем",
		Claim:  "Миграции, уже накатанные на окружения, неизменяемы.",
		Why:    "На окружениях они уже применены, правка расходится с реальной схемой.",
		Impact: "Агент создаёт новую миграцию вместо правки старой.",
		Origin: OriginAgent,
	}
}

func TestGateAcceptsAProposalThatSaysEverything(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	if violations := gate.Check(goodProposal()); len(violations) != 0 {
		t.Fatalf("Check = %+v, want no violation", violations)
	}
}

func TestGateRefusesOneFieldAtATime(t *testing.T) {
	root := gateRoot(t)
	gate := NewGate(DefaultGateConfig(), root)

	tests := []struct {
		name      string
		breakIt   func(p *Proposal)
		wantRule  string
		wantField string
	}{
		{
			name:      "unknown type",
			breakIt:   func(p *Proposal) { p.Type = Type("note") },
			wantRule:  RuleType,
			wantField: "type",
		},
		{
			name:      "empty key",
			breakIt:   func(p *Proposal) { p.Key = "" },
			wantRule:  RuleKeyEmpty,
			wantField: "key",
		},
		{
			name:      "key over the limit",
			breakIt:   func(p *Proposal) { p.Key = strings.Repeat("a", keyMaxChars+1) },
			wantRule:  RuleKeyLong,
			wantField: "key",
		},
		{
			name:      "key in another alphabet",
			breakIt:   func(p *Proposal) { p.Key = "Миграции" },
			wantRule:  RuleKeyShape,
			wantField: "key",
		},
		{
			name:      "no title",
			breakIt:   func(p *Proposal) { p.Title = "" },
			wantRule:  RuleTitleRequired,
			wantField: "title",
		},
		{
			name:      "no claim",
			breakIt:   func(p *Proposal) { p.Claim = "" },
			wantRule:  RuleClaimRequired,
			wantField: "claim",
		},
		{
			name: "claim over the limit",
			breakIt: func(p *Proposal) {
				p.Claim = strings.Repeat("м", DefaultGateConfig().ClaimMaxChars+1)
			},
			wantRule:  RuleClaimLong,
			wantField: "claim",
		},
		{
			name:      "no impact",
			breakIt:   func(p *Proposal) { p.Impact = "" },
			wantRule:  RuleImpactRequired,
			wantField: "impact",
		},
		{
			name:      "no sources for a convention",
			breakIt:   func(p *Proposal) { p.Type = TypeConvention },
			wantRule:  RuleSourcesRequired,
			wantField: "sources",
		},
		{
			name:      "a source that is not on the disk",
			breakIt:   func(p *Proposal) { p.Sources = []Source{{Path: "no/such/file.go"}} },
			wantRule:  RuleSourceMissing,
			wantField: "sources.0.path",
		},
		{
			name:      "an attempt without a problem",
			breakIt:   func(p *Proposal) { p.Type = TypeAttempt; p.Problem = "" },
			wantRule:  RuleProblemRequired,
			wantField: "problem",
		},
		{
			name: "an attempt without a known outcome",
			breakIt: func(p *Proposal) {
				p.Type = TypeAttempt
				p.Problem = "Пробовали ускорить сборку."
				p.Outcome = "как-то так"
			},
			wantRule:  RuleOutcomeRequired,
			wantField: "outcome",
		},
		{
			name: "a token in the claim",
			breakIt: func(p *Proposal) {
				p.Claim = "Ключ api_key = abcdef123456 лежит в конфиге."
			},
			wantRule:  RuleSecret,
			wantField: "claim",
		},
		{
			name: "a claim in another language",
			breakIt: func(p *Proposal) {
				p.Claim = "Applied migrations are immutable and must never be edited."
			},
			wantRule:  RuleLanguage,
			wantField: "claim",
		},
		{
			name: "accidental CJK in the claim",
			breakIt: func(p *Proposal) {
				p.Claim = "Миграции 中文 неизменяемы."
			},
			wantRule:  RuleCJK,
			wantField: "claim",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proposal := goodProposal()
			test.breakIt(&proposal)

			violations := gate.Check(proposal)
			if len(violations) == 0 {
				t.Fatalf("Check accepted %+v, want a refusal", proposal)
			}

			found := false
			for _, violation := range violations {
				if violation.Rule == test.wantRule && violation.Field == test.wantField {
					found = true
				}
				if violation.Message == "" {
					t.Errorf("violation %s carries no message", violation.Rule)
				}
			}
			if !found {
				t.Fatalf("Check = %+v, want a %s on %s", violations, test.wantRule, test.wantField)
			}
		})
	}
}

// TestGateReportsEveryViolation pins the answer of the Gate: a writer that
// learns the rules one at a time writes the same record five times.
func TestGateReportsEveryViolation(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	proposal := goodProposal()
	proposal.Title = ""
	proposal.Impact = ""

	violations := gate.Check(proposal)
	if len(violations) != 2 {
		t.Fatalf("Check = %+v, want two violations", violations)
	}
}

// TestGateLanguageIgnoresCodeSpans pins the rule that lets a Russian record name
// an identifier: a code span is not the language of the record.
func TestGateLanguageIgnoresCodeSpans(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	proposal := goodProposal()
	proposal.Claim = "Функция `applyMigrations` в пакете `internal/db` неизменяема."

	if violations := gate.Check(proposal); len(violations) != 0 {
		t.Fatalf("Check = %+v, want no violation", violations)
	}
}

func TestGateLanguageDoesNotCheckTitle(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))
	tests := []struct {
		name  string
		title string
	}{
		{name: "technical terms", title: "Кеш Redis"},
		{name: "no Cyrillic", title: "Fix memory title validator"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proposal := goodProposal()
			proposal.Title = test.title
			if violations := gate.Check(proposal); len(violations) != 0 {
				t.Fatalf("Check = %+v, want no violation", violations)
			}
		})
	}
}

// TestGateHashesFillsTheSourceHash pins what makes a record detectably stale:
// the hash of the file as it is at the moment of writing.
func TestGateHashesFillsTheSourceHash(t *testing.T) {
	root := gateRoot(t)
	gate := NewGate(DefaultGateConfig(), root)

	proposal := goodProposal()
	proposal.Type = TypePointer
	proposal.Sources = []Source{{Path: "README.md"}, {Path: "no/such/file.go"}}

	hashed := gate.Hashes(proposal)
	if len(hashed.Sources) != 2 {
		t.Fatalf("Hashes returned %d sources, want two", len(hashed.Sources))
	}
	if hashed.Sources[0].Hash == "" {
		t.Fatal("Hashes left the hash of an existing file empty")
	}
	if hashed.Sources[1].Hash != "" {
		t.Fatalf("Hashes hashed a file that is not on the disk: %q", hashed.Sources[1].Hash)
	}
}

func TestProposalIDIsTheTypeAndTheKey(t *testing.T) {
	proposal := goodProposal()
	if got := proposal.ID(); got != "decision-migrations-immutable" {
		t.Fatalf("ID() = %q", got)
	}
}

// TestWitnessesLiveInTheContentOfTheSource pins the extraction: the
// identifiers a record names in code spans and the content of the source
// actually carries, sorted and deduplicated. Names too short to mean
// anything, numbers and names the file never had are not witnesses.
func TestWitnessesLiveInTheContentOfTheSource(t *testing.T) {
	content := []byte("func edit(ctx) { reviewStale(); E_STALE_ANCHOR; anchor }\nfunc mem() {}")

	tests := []struct {
		name string
		text string
		want []string
	}{
		{
			name: "identifiers of code spans that live in the content",
			text: "Правка через `edit` и `reviewStale`, идентификатор `E_STALE_ANCHOR`.",
			want: []string{"E_STALE_ANCHOR", "edit", "reviewStale"},
		},
		{
			name: "a name the file never carried is not a witness",
			text: "Модуль `analysis` правит токены.",
			want: nil,
		},
		{
			name: "a short name and a number say nothing",
			text: "Команда `mem`, версия `1.2`.",
			want: nil,
		},
		{
			name: "an unterminated span is punctuation",
			text: "Правка через `replace и reviewStale",
			want: nil,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := witnesses(test.text, content); !slices.Equal(got, test.want) {
				t.Fatalf("witnesses() = %q, want %q", got, test.want)
			}
		})
	}
}
