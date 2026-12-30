package advisor

import "testing"

func TestGuard(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		notes   []string
		sev     string
		wantOK  bool
		wantAck string
	}{
		{name: "accepts real note", notes: []string{"check the failing test"}, sev: "nit", wantOK: true},
		{name: "drops empty phrase", notes: []string{"lgtm"}, sev: "nit", wantOK: false, wantAck: "Dropped: nothing actionable."},
		{name: "drops punctuation variant", notes: []string{"Looks good!"}, sev: "nit", wantOK: false, wantAck: "Dropped: nothing actionable."},
		{name: "drops empty", notes: []string{"   "}, sev: "nit", wantOK: false, wantAck: "Dropped: nothing actionable."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			g := NewGuard(4)
			for _, note := range tc.notes {
				ok, ack := g.Check(note, tc.sev)
				if ok != tc.wantOK || ack != tc.wantAck {
					t.Fatalf("Check(%q, %q) = %v, %q; want %v, %q", note, tc.sev, ok, ack, tc.wantOK, tc.wantAck)
				}
			}
		})
	}
}

func TestGuardDedupAndEscalation(t *testing.T) {
	t.Parallel()
	g := NewGuard(4)
	if ok, _ := g.Check("run the tests before claiming done", "nit"); !ok {
		t.Fatal("first note dropped")
	}
	if ok, ack := g.Check("Run the tests before claiming done!", "nit"); ok || ack != "Dropped: already raised." {
		t.Fatalf("repeat = %v, %q", ok, ack)
	}
	if ok, _ := g.Check("run the tests before claiming done", "concern"); !ok {
		t.Fatal("escalation nit to concern dropped")
	}
	if ok, _ := g.Check("run the tests before claiming done", "blocker"); !ok {
		t.Fatal("escalation concern to blocker dropped")
	}
	if ok, _ := g.Check("run the tests before claiming done", "nit"); ok {
		t.Fatal("lower severity after blocker accepted")
	}
}

func TestGuardBudget(t *testing.T) {
	t.Parallel()
	g := NewGuard(2)
	for _, note := range []string{"first issue", "second issue"} {
		if ok, _ := g.Check(note, "nit"); !ok {
			t.Fatalf("note %q dropped", note)
		}
	}
	if ok, ack := g.Check("third issue", "nit"); ok || ack != "Dropped: this update's advice budget is spent." {
		t.Fatalf("over budget = %v, %q", ok, ack)
	}
	if ok, _ := g.Check("a real blocker", "blocker"); !ok {
		t.Fatal("blocker over budget dropped")
	}
	g.ResetReview()
	if ok, _ := g.Check("third issue", "nit"); !ok {
		t.Fatal("note dropped after ResetReview")
	}
}
