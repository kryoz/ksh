package advisor

import (
	"strings"
	"sync"
	"unicode"
)

// emptyPhrases are notes with nothing actionable: an advisor that reports
// them is not reviewing, it is filling the channel. Compared after
// normalization, so case and punctuation do not matter.
var emptyPhrases = map[string]bool{
	"stop": true, "done": true, "lgtm": true, "no issue": true,
	"no issues": true, "nothing to add": true, "looks good": true,
	"good": true, "ok": true, "fine": true, "all good": true,
	"nothing": true, "no concerns": true, "approve": true,
	"approved": true, "no problem": true, "looks fine": true,
	"nothing wrong": true, "all fine": true,
}

// Guard is the emission filter of one advisor lifetime: it drops repeats at
// equal or lower severity, empty phrases and notes over the per-review
// budget. The seen set persists across reviews of a session; the budget
// resets on every review.
type Guard struct {
	// mu guards seen and accepted: the watcher resets the budget while the
	// tool goroutine of the review checks notes.
	mu       sync.Mutex
	maxNotes int
	seen     map[string]int
	accepted int
}

// NewGuard returns a guard for one advisor lifetime.
func NewGuard(maxNotesPerUpdate int) *Guard {
	return &Guard{maxNotes: maxNotesPerUpdate, seen: make(map[string]int)}
}

// ResetReview starts the budget of one review: the seen set stays, so a note
// raised in an earlier review is still a repeat.
func (g *Guard) ResetReview() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.accepted = 0
}

// Check filters one note. The second return is the ack for a dropped note;
// an accepted note returns ok=true and an empty ack.
func (g *Guard) Check(note, severity string) (bool, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	normalized := normalizeNote(note)
	if normalized == "" {
		return false, "Dropped: nothing actionable."
	}
	if emptyPhrases[normalized] {
		return false, "Dropped: nothing actionable."
	}
	if prev, ok := g.seen[normalized]; ok && SeverityRank(severity) <= prev {
		return false, "Dropped: already raised."
	}
	if severity != SeverityBlocker && g.accepted >= g.maxNotes {
		return false, "Dropped: this update's advice budget is spent."
	}
	g.seen[normalized] = SeverityRank(severity)
	if severity != SeverityBlocker {
		g.accepted++
	}
	return true, ""
}

// normalizeNote lowercases, collapses whitespace and drops punctuation, so
// "Looks good!" and "looks good" dedup against each other.
func normalizeNote(note string) string {
	var b strings.Builder
	prevSpace := true
	for _, r := range strings.ToLower(note) {
		if unicode.IsPunct(r) || unicode.IsSymbol(r) {
			continue
		}
		if unicode.IsSpace(r) {
			if !prevSpace {
				b.WriteByte(' ')
				prevSpace = true
			}
			continue
		}
		b.WriteRune(r)
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}
