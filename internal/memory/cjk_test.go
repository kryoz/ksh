package memory

import (
	"context"
	"slices"
	"testing"
)

func TestGateCJKDetectionAcrossScripts(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	tests := []struct {
		name  string
		text  string
		wantC bool
	}{
		{name: "clean Russian prose", text: "Миграции, уже накатанные на окружения, неизменяемы."},
		{name: "Latin identifier outside code spans", text: "Функция applyMigrations неизменяема."},
		{name: "Han in prose", text: "Миграции 中文 неизменяемы.", wantC: true},
		{name: "Hiragana in prose", text: "Миграции かな неизменяемы.", wantC: true},
		{name: "Katakana in prose", text: "Миграции カナ неизменяемы.", wantC: true},
		{name: "Hangul in prose", text: "Миграции 한글 неизменяемы.", wantC: true},
		{name: "ideographic punctuation", text: "Миграции、неизменяемы.", wantC: true},
		{name: "fullwidth punctuation", text: "Миграции，неизменяемы.", wantC: true},
		{name: "CJK inside code spans", text: "Функция `迁移` и `かな` неизменяема."},
		{name: "unterminated span does not hide CJK", text: "Функция `applyMigrations 中文", wantC: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			proposal := goodProposal()
			proposal.Claim = test.text

			found := false
			for _, violation := range gate.Check(proposal) {
				if violation.Rule == RuleCJK && violation.Field == "claim" {
					found = true
					if violation.Message == "" {
						t.Error("CJK violation carries no message")
					}
				}
			}
			if found != test.wantC {
				t.Fatalf("RuleCJK on claim = %v, want %v", found, test.wantC)
			}
		})
	}
}

func TestGateCJKNamesEveryProseField(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	proposal := goodProposal()
	proposal.Claim = "Миграции 中文 неизменяемы."
	proposal.Why = "Иначе かな расходится с реальной схемой."
	proposal.Impact = "Агент 한글 создаёт новую миграцию."

	violations := gate.Check(proposal)
	var fields []string
	for _, violation := range violations {
		if violation.Rule == RuleCJK {
			fields = append(fields, violation.Field)
		}
	}
	if want := []string{"claim", "why", "impact"}; !slices.Equal(fields, want) {
		t.Fatalf("CJK fields = %q, want %q (all violations: %+v)", fields, want, violations)
	}
}

func TestGateCJKLeavesLabelsAndStructuredFieldsAlone(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))

	proposal := goodProposal()
	proposal.Title = "中文 迁移"
	proposal.Body = "Пример: かな без backtick"
	proposal.Type = TypeAttempt
	proposal.Problem = "Пробовали 中文 ускорить сборку."
	proposal.Outcome = OutcomeWorked

	for _, violation := range gate.Check(proposal) {
		if violation.Rule == RuleCJK {
			t.Fatalf("unexpected CJK violation on %s: %s", violation.Field, violation.Message)
		}
	}
}

func TestCJKRefusalStartsARevisionRound(t *testing.T) {
	service, _ := reviewService(t)
	ctx := context.Background()

	proposal := goodProposal()
	proposal.Claim = "Миграции 中文 неизменяемы."

	violations, err := service.Propose(ctx, "tool", proposal)
	if err != nil {
		t.Fatalf("Propose() error = %v", err)
	}
	if len(violations) != 1 || violations[0].Rule != RuleCJK || violations[0].Field != "claim" {
		t.Fatalf("Propose() = %+v, want one RuleCJK on claim", violations)
	}
	items, err := service.Inbox(ctx)
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("Inbox() has %d items after a CJK refusal, want none", len(items))
	}

	// The extra revision turn: the author removes the CJK and resubmits.
	proposal.Claim = "Миграции неизменяемы."
	violations, err = service.Propose(ctx, "tool", proposal)
	if err != nil {
		t.Fatalf("Propose() after revision error = %v", err)
	}
	if len(violations) != 0 {
		t.Fatalf("Propose() after revision = %+v, want no violation", violations)
	}
	items, err = service.Inbox(ctx)
	if err != nil {
		t.Fatalf("Inbox() error = %v", err)
	}
	if len(items) != 1 || items[0].Record.Claim != proposal.Claim {
		t.Fatalf("Inbox() = %+v, want the revised claim", items)
	}

	// /remember and promote go through the same Gate.
	proposal.Impact = "Агент かな создаёт новую миграцию."
	_, violations, err = service.Remember(ctx, proposal)
	if err != nil {
		t.Fatalf("Remember() error = %v", err)
	}
	if len(violations) != 1 || violations[0].Rule != RuleCJK || violations[0].Field != "impact" {
		t.Fatalf("Remember() = %+v, want one RuleCJK on impact", violations)
	}
}
