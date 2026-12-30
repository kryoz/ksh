package memory

import (
	"fmt"
	"strings"
	"time"
)

// InboxItem is one proposal waiting for a human.
type InboxItem struct {
	Record Record
	// Path is the file the proposal lives in, relative to the memory root.
	Path string
	// UpdateOf names the record this proposal would replace, "" for a new one.
	UpdateOf string
	// Diff is the change against the record it would replace. A human reviews a
	// change of a record, not a second record about the same thing.
	Diff string
	// Age is how long the proposal has waited.
	Age time.Duration
	// Suggestion is the advice the consolidator left, nil while it has none.
	Suggestion *Suggestion
}

// Edits are the fields a human may change before a proposal is accepted. The
// identifier and the origin are not among them: they are what the review is
// about, and a record that changed its mind about its own author is not the
// record that was reviewed.
type Edits struct {
	Title  string
	Claim  string
	Why    string
	Impact string
	Body   string
}

// apply writes the edits over a record, leaving an empty edit alone: a human
// who cleared a field meant to clear it, and a field the form never sent is not
// a field the human touched.
func (e Edits) apply(r Record) Record {
	if e.Title != "" {
		r.Title = e.Title
	}
	if e.Claim != "" {
		r.Claim = e.Claim
	}
	if e.Why != "" {
		r.Why = e.Why
	}
	if e.Impact != "" {
		r.Impact = e.Impact
	}
	if e.Body != "" {
		r.Body = e.Body
	}

	return r
}

// diffRecords is the change one record makes to another, as a human reads it.
// It is a plain text diff of the fields that carry meaning, not of the file:
// the frontmatter syntax is noise at a review.
func diffRecords(old, next Record) string {
	var out strings.Builder

	for _, field := range []struct {
		name          string
		before, after string
	}{
		{"title", old.Title, next.Title},
		{"claim", old.Claim, next.Claim},
		{"why", old.Why, next.Why},
		{"impact", old.Impact, next.Impact},
		{"problem", old.Problem, next.Problem},
		{"outcome", old.Outcome, next.Outcome},
		{"body", old.Body, next.Body},
	} {
		if field.before == field.after {
			continue
		}
		fmt.Fprintf(&out, "- %s: %s\n", field.name, oneLine(field.before))
		fmt.Fprintf(&out, "+ %s: %s\n", field.name, oneLine(field.after))
	}

	if len(old.Sources) != len(next.Sources) {
		fmt.Fprintf(&out, "~ sources: %d -> %d\n", len(old.Sources), len(next.Sources))
	}

	return out.String()
}

// oneLine collapses a field to one line, so a diff of a record is a diff and
// not a wall of text.
func oneLine(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return "(пусто)"
	}

	return strings.Join(strings.Fields(trimmed), " ")
}

// HumanAge is how long something has waited, in the units a review reads. A
// review is a human screen, so the number is in minutes, hours and days and not
// in seconds.
func HumanAge(d time.Duration) string {
	switch {
	case d <= 0:
		return "только что"
	case d < time.Hour:
		return fmt.Sprintf("%d мин", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d ч", int(d.Hours()))
	default:
		return fmt.Sprintf("%d дн", int(d.Hours()/24))
	}
}

// Share is part over whole, in the percent a review reads. A whole of zero is
// not a zero percent: it is a number nobody has earned yet, and the screen says
// so instead of showing a clean zero.
func Share(part, whole int) string {
	if whole <= 0 {
		return "нет данных"
	}

	return fmt.Sprintf("%d %%", part*100/whole)
}

// Milliseconds is a duration in the units a latency is read in.
func Milliseconds(d time.Duration) string {
	return fmt.Sprintf("%.1f мс", float64(d.Microseconds())/1000)
}

// Tokens is a count of tokens in the units a budget is read in.
func Tokens(n float64) string {
	return fmt.Sprintf("%.0f ток.", n)
}
