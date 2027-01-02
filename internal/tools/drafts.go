package tools

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"
)

// A retry of a failed write call names the text instead of resending it, so
// the store keeps the last few texts for the minutes a correction takes.
const (
	draftTTL      = 10 * time.Minute
	draftMax      = 8
	draftMinBytes = 512
	draftMaxBytes = 1 << 20
)

// Drafts keeps the bulk text of recent failed write calls under a short handle.
// One store serves the write tools of one project and dies with it.
type Drafts struct {
	mu      sync.Mutex
	now     func() time.Time
	seq     int
	entries []keptText
}

// keptText is one stored text with the handle its retry names.
type keptText struct {
	handle string
	text   string
	at     time.Time
}

// NewDrafts returns an empty store. A nil store keeps nothing, which turns the
// reuse off for a tool that never got one.
func NewDrafts() *Drafts {
	return &Drafts{now: time.Now}
}

// keep stores a text worth keeping and returns its handle; texts outside the
// size window are not worth a handle and report false.
func (d *Drafts) keep(text string) (string, bool) {
	if d == nil || len(text) <= draftMinBytes || len(text) > draftMaxBytes {
		return "", false
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.prune()
	d.seq++
	handle := "d" + strconv.Itoa(d.seq)
	d.entries = append(d.entries, keptText{handle: handle, text: text, at: d.clock()})
	for len(d.entries) > draftMax {
		d.entries = d.entries[1:]
	}

	return handle, true
}

// lookup returns the text one handle names, reporting false once it expired or
// was never kept.
func (d *Drafts) lookup(handle string) (string, bool) {
	if d == nil || handle == "" {
		return "", false
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	d.prune()
	for _, entry := range d.entries {
		if entry.handle == handle {
			return entry.text, true
		}
	}

	return "", false
}

// fail turns one refusal into the message the model retries from: a text worth
// keeping gets a handle, and the message names the field that reuses it.
func (d *Drafts) fail(text, field, handle, message string) string {
	if d == nil || text == "" {
		return message
	}
	if _, ok := d.lookup(handle); !ok {
		kept, ok := d.keep(text)
		if !ok {
			return message
		}

		handle = kept
	}

	return fmt.Sprintf("%s\nThe text is kept as %s: retry with %q: %q instead of resending it.",
		message, handle, field+"_from", handle)
}

// prune drops the texts past their lifetime; the caller holds the lock.
func (d *Drafts) prune() {
	cutoff := d.clock().Add(-draftTTL)
	kept := d.entries[:0]
	for _, entry := range d.entries {
		if !entry.at.Before(cutoff) {
			kept = append(kept, entry)
		}
	}
	d.entries = kept
}

// clock reads the store's time, which tests replace.
func (d *Drafts) clock() time.Time {
	if d.now == nil {
		return time.Now()
	}

	return d.now()
}

// resolveText returns the bulk text of one write call, taken from a kept draft
// when the call names one instead of resending it.
func resolveText(drafts *Drafts, field, text, from string) (string, error) {
	from = strings.TrimSpace(from)
	if text != "" && from != "" {
		return "", fmt.Errorf("[E_BAD_SHAPE] give either %s or %s_from, not both", field, field)
	}
	if from == "" {
		return text, nil
	}

	kept, ok := drafts.lookup(from)
	if !ok {
		return "", fmt.Errorf("[E_BAD_REF] no kept %s under %q: it expired or was never kept, resend it", field, from)
	}

	return kept, nil
}
