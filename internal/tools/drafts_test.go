package tools

import (
	"strings"
	"testing"
	"time"
)

func TestDrafts(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("kept text line\n", 40)
	small := "tiny"

	tests := []struct {
		name string
		run  func(t *testing.T, d *Drafts, advance func(time.Duration))
	}{
		{
			name: "keeps a large text and returns it by handle",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				handle, ok := d.keep(big)
				if !ok || handle != "d1" {
					t.Fatalf("keep = %q, %v; want d1, true", handle, ok)
				}
				got, ok := d.lookup(handle)
				if !ok || got != big {
					t.Fatalf("lookup = %q, %v; want the kept text", got, ok)
				}
			},
		},
		{
			name: "refuses a short text",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				if handle, ok := d.keep(small); ok {
					t.Fatalf("keep(%q) = %q, true; want it refused", small, handle)
				}
			},
		},
		{
			name: "keeps only texts strictly over the byte threshold",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				if handle, ok := d.keep(strings.Repeat("x", draftMinBytes)); ok {
					t.Fatalf("keep at the threshold = %q, true; want it refused", handle)
				}
				handle, ok := d.keep(strings.Repeat("x", draftMinBytes+1))
				if !ok || handle != "d1" {
					t.Fatalf("keep above the threshold = %q, %v; want d1, true", handle, ok)
				}
			},
		},
		{
			name: "refuses a text above the size cap",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				if handle, ok := d.keep(strings.Repeat("x", draftMaxBytes+1)); ok {
					t.Fatalf("keep above the cap = %q, true; want it refused", handle)
				}
			},
		},
		{
			name: "forgets a text past its lifetime",
			run: func(t *testing.T, d *Drafts, advance func(time.Duration)) {
				handle, _ := d.keep(big)
				advance(draftTTL + time.Second)
				if got, ok := d.lookup(handle); ok {
					t.Fatalf("lookup after the lifetime = %q, true; want false", got)
				}
			},
		},
		{
			name: "keeps the newest texts only",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				first := ""
				for i := 0; i < draftMax+1; i++ {
					handle, ok := d.keep(strings.Repeat("x", draftMinBytes+1+i))
					if !ok {
						t.Fatalf("keep #%d refused", i)
					}
					if i == 0 {
						first = handle
					}
				}
				if _, ok := d.lookup(first); ok {
					t.Fatalf("the oldest handle %q still resolves past the cap", first)
				}
			},
		},
		{
			name: "never reuses a handle",
			run: func(t *testing.T, d *Drafts, advance func(time.Duration)) {
				first, _ := d.keep(big)
				advance(draftTTL + time.Second)
				second, ok := d.keep(big)
				if !ok || second == first {
					t.Fatalf("second handle = %q (first %q); want a fresh one", second, first)
				}
			},
		},
		{
			name: "a nil store keeps nothing",
			run: func(t *testing.T, _ *Drafts, _ func(time.Duration)) {
				var d *Drafts
				if handle, ok := d.keep(big); ok {
					t.Fatalf("keep on a nil store = %q, true; want false", handle)
				}
				if got, ok := d.lookup("d1"); ok {
					t.Fatalf("lookup on a nil store = %q, true; want false", got)
				}
			},
		},
		{
			name: "fail names the field that reuses the text",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				message := d.fail(big, "content", "", "boom")
				if !strings.Contains(message, `"content_from": "d1"`) {
					t.Fatalf("message = %q, want the content_from handle", message)
				}
			},
		},
		{
			name: "fail leaves a short text alone",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				if message := d.fail(small, "text", "", "boom"); message != "boom" {
					t.Fatalf("message = %q, want it unchanged", message)
				}
			},
		},
		{
			name: "fail keeps the handle of a named text",
			run: func(t *testing.T, d *Drafts, _ func(time.Duration)) {
				handle, _ := d.keep(big)
				message := d.fail(big, "text", handle, "boom")
				if !strings.Contains(message, `"text_from": "`+handle+`"`) {
					t.Fatalf("message = %q, want the same handle", message)
				}
				if _, ok := d.lookup("d2"); ok {
					t.Fatalf("a retried handle stored a second copy")
				}
			},
		},
		{
			name: "fail refreshes an expired handle",
			run: func(t *testing.T, d *Drafts, advance func(time.Duration)) {
				old, _ := d.keep(big)
				advance(draftTTL + time.Second)
				message := d.fail(big, "text", old, "boom")
				if !strings.Contains(message, `"text_from": "d2"`) {
					t.Fatalf("message = %q, want a fresh handle", message)
				}
				if got, ok := d.lookup("d2"); !ok || got != big {
					t.Fatalf("lookup of the refreshed handle = %q, %v; want the text", got, ok)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			now := time.Now()
			d := NewDrafts()
			d.now = func() time.Time { return now }
			tt.run(t, d, func(step time.Duration) { now = now.Add(step) })
		})
	}
}

func TestResolveText(t *testing.T) {
	t.Parallel()

	big := strings.Repeat("kept text line\n", 40)

	drafts := NewDrafts()
	handle, _ := drafts.keep(big)

	tests := []struct {
		name    string
		drafts  *Drafts
		text    string
		from    string
		want    string
		wantErr string
	}{
		{name: "inline text passes through", drafts: drafts, text: "inline", want: "inline"},
		{name: "a handle resolves the kept text", drafts: drafts, from: handle, want: big},
		{name: "a padded handle resolves too", drafts: drafts, from: " " + handle + " ", want: big},
		{name: "both fields are refused", drafts: drafts, text: "inline", from: handle, wantErr: "E_BAD_SHAPE"},
		{name: "an unknown handle is refused", drafts: drafts, from: "d7", wantErr: "E_BAD_REF"},
		{name: "no store refuses a handle", drafts: nil, from: handle, wantErr: "E_BAD_REF"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := resolveText(tt.drafts, "text", tt.text, tt.from)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("resolveText error = %v, want %s", err, tt.wantErr)
				}

				return
			}
			if err != nil {
				t.Fatalf("resolveText error = %v", err)
			}
			if got != tt.want {
				t.Fatalf("resolveText = %q, want %q", got, tt.want)
			}
		})
	}
}
