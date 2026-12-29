package memory

import (
	"path/filepath"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/session"
)

func TestGateSessionRefShape(t *testing.T) {
	gate := NewGate(DefaultGateConfig(), gateRoot(t))
	for _, test := range []struct {
		name          string
		ref           string
		wantViolation bool
	}{
		{name: "empty", ref: "", wantViolation: false},
		{name: "entry id", ref: "proj-20260101-120000.000.db#1700000000000000000-abc123", wantViolation: false},
		{name: "no hash", ref: "proj.db", wantViolation: true},
		{name: "numeric handle", ref: "proj.db#12", wantViolation: true},
		{name: "path", ref: "sessions/proj.db#1700000000000000000-abc123", wantViolation: true},
		{name: "jsonl", ref: "proj.jsonl#1700000000000000000-abc123", wantViolation: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			p := goodProposal()
			p.SessionRef = test.ref
			has := false
			for _, v := range gate.Check(p) {
				if v.Rule == RuleSessionRef {
					has = true
				}
			}
			if has != test.wantViolation {
				t.Fatalf("Check with session_ref %q: has RuleSessionRef = %v, want %v", test.ref, has, test.wantViolation)
			}
		})
	}
}

// TestEntryIDPatternMatchesSessionIDs pins the id shape the Gate expects to
// the ids the session store actually writes, so the two cannot drift apart.
func TestEntryIDPatternMatchesSessionIDs(t *testing.T) {
	dir := t.TempDir()
	sess, err := session.Open(filepath.Join(dir, "proj.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	entry, err := sess.AppendMessage(provider.Message{Role: provider.RoleUser, Content: "fact"})
	if err != nil {
		t.Fatalf("AppendMessage() error = %v", err)
	}
	_ = sess.Close()

	if !entryIDPattern.MatchString(entry.ID) {
		t.Fatalf("entry id %q does not match entryIDPattern", entry.ID)
	}
}

func TestRecordSessionRefRoundTrip(t *testing.T) {
	r := Record{
		ID:         "decision-test",
		Title:      "Тест",
		Claim:      "Суть.",
		Impact:     "Эффект.",
		Type:       TypeDecision,
		Status:     StatusActive,
		Origin:     OriginAgent,
		SessionRef: "proj-20260101-120000.000.db#1700000000000000000-abc123",
	}
	data, err := Render(r)
	if err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	parsed, err := Parse(data)
	if err != nil {
		t.Fatalf("Parse() error = %v", err)
	}
	if parsed.SessionRef != r.SessionRef {
		t.Fatalf("SessionRef = %q, want %q", parsed.SessionRef, r.SessionRef)
	}
	if parsed.Problem != r.Problem || parsed.Title != r.Title {
		t.Fatalf("roundtrip lost fields: %+v", parsed)
	}
}
