package anchor

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func newFile(t *testing.T, content string) string {
	t.Helper()

	dir := t.TempDir()
	path := filepath.Join(dir, "file.txt")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("seeding the file: %v", err)
	}

	return path
}

func readBack(t *testing.T, path string) string {
	t.Helper()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}

	return string(raw)
}

func anchorsOf(t *testing.T, registry *Registry, path string, count int) []string {
	t.Helper()

	rows, err := registry.Serve(path, 1, count)
	if err != nil {
		t.Fatalf("serving lines: %v", err)
	}

	out := make([]string, len(rows))
	for index, row := range rows {
		out[index], _ = AnchorOf(row)
	}

	return out
}

func TestServeRowsShape(t *testing.T) {
	path := newFile(t, "alpha\nbeta\ngamma\n")
	registry := NewRegistry()

	rows, err := registry.Serve(path, 1, 3)
	if err != nil {
		t.Fatalf("Serve: %v", err)
	}

	for index, row := range rows {
		number, rest, found := strings.Cut(row, NumSep)
		if !found {
			t.Fatalf("row %d has no number separator: %q", index, row)
		}
		if number != strconv.Itoa(index+1) {
			t.Fatalf("row %d number = %q, want %q", index, number, strconv.Itoa(index+1))
		}
		anchor, content, found := strings.Cut(rest, Sep)
		if !found {
			t.Fatalf("row %d has no separator: %q", index, row)
		}
		if _, ok := IndexOfAnchor(anchor); !ok {
			t.Fatalf("row %d has a malformed anchor: %q", index, row)
		}
		if content != []string{"alpha", "beta", "gamma"}[index] {
			t.Fatalf("row %d content = %q", index, content)
		}
	}
}

func TestReplaceWritesText(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 3)

	result, err := registry.Replace(path, anchors[1], anchors[1], "TWO\n")
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}

	if got := readBack(t, path); got != "one\nTWO\nthree\n" {
		t.Fatalf("content = %q", got)
	}
	if result.Added != 1 || result.Removed != 1 {
		t.Fatalf("delta = +%d -%d, want +1 -1", result.Added, result.Removed)
	}
}

func TestReplacePreservesEndingsAndBOM(t *testing.T) {
	cases := []struct {
		name    string
		content string
		want    string
	}{
		{"crlf", "one\r\ntwo\r\n", "one\r\nTWO\r\n"},
		{"no trailing newline", "one\ntwo", "one\nTWO\n"},
		{"bom", BOM + "one\ntwo\n", BOM + "one\nTWO\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newFile(t, tc.content)
			registry := NewRegistry()
			anchors := anchorsOf(t, registry, path, 2)

			if _, err := registry.Replace(path, anchors[1], anchors[1], "TWO\n"); err != nil {
				t.Fatalf("Replace: %v", err)
			}
			if got := readBack(t, path); got != tc.want {
				t.Fatalf("content = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReplaceDeletion(t *testing.T) {
	cases := []struct {
		name  string
		from  int
		to    int
		want  string
		start string
	}{
		{"middle line", 2, 2, "one\nthree\n", "one\ntwo\nthree\n"},
		{"range", 1, 2, "three\n", "one\ntwo\nthree\n"},
		{"last line", 3, 3, "one\ntwo\n", "one\ntwo\nthree\n"},
		{"whole file", 1, 3, "", "one\ntwo\nthree\n"},
		{"last line without newline", 2, 2, "one\n", "one\ntwo"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newFile(t, tc.start)
			registry := NewRegistry()
			anchors := anchorsOf(t, registry, path, strings.Count(tc.start, "\n")+1)

			if _, err := registry.Replace(path, anchors[tc.from-1], anchors[tc.to-1], ""); err != nil {
				t.Fatalf("Replace: %v", err)
			}
			if got := readBack(t, path); got != tc.want {
				t.Fatalf("content = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestReplaceRefusesUnreadRange(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\nfour\n")
	registry := NewRegistry()

	anchors := anchorsOf(t, registry, path, 4)

	if err := os.WriteFile(path, []byte("one\ntwo\nCHANGED\nfour\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}

	_, err := registry.Replace(path, anchors[0], anchors[3], "x\n")
	if err == nil {
		t.Fatal("expected the edit of a range with an unseen line to be refused")
	}
	if !strings.Contains(err.Error(), "E_RANGE_STALE") {
		t.Fatalf("error = %v, want E_RANGE_STALE", err)
	}
}

func TestReplaceRefusesStaleAnchor(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 3)

	if _, err := registry.Replace(path, anchors[1], anchors[1], "TWO\n"); err != nil {
		t.Fatalf("first replace: %v", err)
	}

	_, err := registry.Replace(path, anchors[1], anchors[1], "TWO AGAIN\n")
	if err == nil {
		t.Fatal("expected a stale anchor to be refused")
	}
	if !strings.Contains(err.Error(), "E_STALE_ANCHOR") {
		t.Fatalf("error = %v, want E_STALE_ANCHOR", err)
	}
}

func TestReplaceRefusesExternalEdit(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 3)

	if err := os.WriteFile(path, []byte("one\nTWO\nthree\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}

	_, err := registry.Replace(path, anchors[1], anchors[1], "TWO\n")
	if err == nil {
		t.Fatal("expected the anchor of an externally changed line to be refused")
	}
	if !strings.Contains(err.Error(), "E_STALE_ANCHOR") && !strings.Contains(err.Error(), "E_RANGE_STALE") {
		t.Fatalf("error = %v, want a stale refusal", err)
	}
}

func TestReplaceNoop(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	result, err := registry.Replace(path, anchors[0], anchors[0], "one\n")
	if err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if !strings.Contains(strings.Join(result.Warnings, "\n"), "noop") {
		t.Fatalf("warnings = %v, want a noop classification", result.Warnings)
	}
	if got := readBack(t, path); got != "one\ntwo\n" {
		t.Fatalf("content = %q, want it untouched", got)
	}
}

func TestReplaceRejectsNUL(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	_, err := registry.Replace(path, anchors[0], anchors[0], "a\x00b\n")
	if err == nil || !strings.Contains(err.Error(), "E_BAD_SHAPE") {
		t.Fatalf("error = %v, want E_BAD_SHAPE for NUL", err)
	}
}

func TestReplaceMatch(t *testing.T) {
	path := newFile(t, "run(ctx)\nrun(ctx) again\nother\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	if _, err := registry.ReplaceMatch(path, anchors[0], anchors[1], "run", "walk", false); err != nil {
		t.Fatalf("ReplaceMatch: %v", err)
	}

	want := "walk(ctx)\nwalk(ctx) again\nother\n"
	if got := readBack(t, path); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestReplaceMatchIsolation(t *testing.T) {
	cases := []struct {
		name    string
		line    string
		match   string
		replace string
		want    string
		refused bool
	}{
		{name: "partial identifier", line: "func run(ctx context.Context) {}", match: "un", replace: "X", refused: true},
		{name: "whole word", line: "run(ctx)", match: "run", replace: "walk", want: "walk(ctx)\n"},
		{name: "prose after a word", line: "Relay Nine. salvage what is left.", match: ". salvage", replace: ". Salvage", want: "Relay Nine. Salvage what is left.\n"},
		{name: "punctuation inside a token", line: "foo.bar", match: ".", replace: "::", want: "foo::bar\n"},
		{name: "splits identifier on the right", line: "foobar", match: "foo", replace: "baz", refused: true},
		{name: "punctuation before a word", line: "x = a.b", match: "a.", replace: "c.", want: "x = c.b\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newFile(t, tc.line+"\n")
			registry := NewRegistry()
			anchors := anchorsOf(t, registry, path, 1)

			_, err := registry.ReplaceMatch(path, anchors[0], anchors[0], tc.match, tc.replace, false)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "E_MATCH_NOT_ISOLATED") {
					t.Fatalf("error = %v, want E_MATCH_NOT_ISOLATED", err)
				}
				if got := readBack(t, path); got != tc.line+"\n" {
					t.Fatalf("a refused match must not write, content = %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("ReplaceMatch: %v", err)
			}
			if got := readBack(t, path); got != tc.want {
				t.Fatalf("content = %q, want %q", got, tc.want)
			}
		})
	}

	path := newFile(t, "func run(ctx context.Context) {}\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 1)
	result, err := registry.ReplaceMatch(path, anchors[0], anchors[0], "un", "X", true)
	if err != nil {
		t.Fatalf("allowEmbeddedMatch: %v", err)
	}
	if result.Added != 1 {
		t.Fatalf("added = %d, want 1", result.Added)
	}
}

func TestReplaceMatchNotFound(t *testing.T) {
	path := newFile(t, "alpha\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 1)

	_, err := registry.ReplaceMatch(path, anchors[0], anchors[0], "zzz", "x", false)
	if err == nil || !strings.Contains(err.Error(), "E_SUBSTRING_NOT_FOUND") {
		t.Fatalf("error = %v, want E_SUBSTRING_NOT_FOUND", err)
	}
}

func TestReplaceMatchShape(t *testing.T) {
	path := newFile(t, "alpha\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 1)

	_, err := registry.ReplaceMatch(path, anchors[0], anchors[0], "a\nb", "x", false)
	if err == nil || !strings.Contains(err.Error(), "E_BAD_SHAPE") {
		t.Fatalf("error = %v, want E_BAD_SHAPE", err)
	}

	if _, err := registry.ReplaceMatch(path, anchors[0], anchors[0], "alpha\n", "beta", false); err != nil {
		t.Fatalf("a trailing newline on the match is accepted: %v", err)
	}
	if got := readBack(t, path); got != "beta\n" {
		t.Fatalf("content = %q, want the match replaced", got)
	}
}

func TestInsert(t *testing.T) {
	cases := []struct {
		name      string
		direction string
		want      string
	}{
		{"after", "after", "one\nbeta\ntwo\n"},
		{"before", "before", "beta\none\ntwo\n"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newFile(t, "one\ntwo\n")
			registry := NewRegistry()
			anchors := anchorsOf(t, registry, path, 2)

			if _, err := registry.Insert(path, anchors[0], tc.direction, "beta\n"); err != nil {
				t.Fatalf("Insert: %v", err)
			}
			if got := readBack(t, path); got != tc.want {
				t.Fatalf("content = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestInsertEmptyTextWritesBlankLine(t *testing.T) {
	path := newFile(t, "one\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 1)

	if _, err := registry.Insert(path, anchors[0], "after", ""); err != nil {
		t.Fatalf("Insert: %v", err)
	}
	if got := readBack(t, path); got != "one\n\n" {
		t.Fatalf("content = %q, want a blank line after the anchor", got)
	}
}

func TestInsertRejectsDirection(t *testing.T) {
	path := newFile(t, "one\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 1)

	_, err := registry.Insert(path, anchors[0], "sideways", "x\n")
	if err == nil || !strings.Contains(err.Error(), "E_BAD_SHAPE") {
		t.Fatalf("error = %v, want E_BAD_SHAPE", err)
	}
}

func TestInsertRefusesWithoutRightToEdit(t *testing.T) {
	cases := []struct {
		name   string
		served int
		target int
		edit   string
		codes  []string
	}{
		{name: "anchor never served", served: 1, target: 3, codes: []string{"E_RANGE_STALE"}},
		{name: "anchor stale after an external edit", served: 3, target: 2, edit: "one\nTWO\nthree\n", codes: []string{"E_RANGE_STALE", "E_STALE_ANCHOR"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := newFile(t, "one\ntwo\nthree\n")
			registry := NewRegistry()
			anchors := anchorsOf(t, registry, path, tc.served)
			if tc.served < tc.target {
				raw, _, err := ReadText(path)
				if err != nil {
					t.Fatalf("reading: %v", err)
				}
				anchors = Allocate(ParseDocument(raw).Lines).Anchors()
			}
			if tc.edit != "" {
				if err := os.WriteFile(path, []byte(tc.edit), 0o644); err != nil {
					t.Fatalf("external edit: %v", err)
				}
			}

			_, err := registry.Insert(path, anchors[tc.target-1], "after", "x\n")
			if err == nil {
				t.Fatal("expected the insert to be refused")
			}
			if !mentionsAny(err.Error(), tc.codes) {
				t.Fatalf("error = %v, want one of %v", err, tc.codes)
			}
			want := "one\ntwo\nthree\n"
			if tc.edit != "" {
				want = tc.edit
			}
			if got := readBack(t, path); got != want {
				t.Fatalf("content = %q, want the file untouched", got)
			}
		})
	}
}

func mentionsAny(text string, codes []string) bool {
	for _, code := range codes {
		if strings.Contains(text, code) {
			return true
		}
	}
	return false
}

func TestUndo(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	if _, err := registry.Replace(path, anchors[0], anchors[1], "single\n"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	result, err := registry.Undo(path)
	if err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if got := readBack(t, path); got != "one\ntwo\n" {
		t.Fatalf("content = %q, want the original", got)
	}
	if result.Added == 0 {
		t.Fatal("undo must report the restored lines")
	}

	_, err = registry.Undo(path)
	if err == nil || !strings.Contains(err.Error(), "E_UNDO_NONE") {
		t.Fatalf("error = %v, want E_UNDO_NONE", err)
	}
}

func TestUndoRefusesAfterExternalEdit(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	if _, err := registry.Replace(path, anchors[0], anchors[0], "ONE\n"); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	if err := os.WriteFile(path, []byte("ONE\nsomeone else\ntwo\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}

	_, err := registry.Undo(path)
	if err == nil || !strings.Contains(err.Error(), "E_UNDO_STALE") {
		t.Fatalf("error = %v, want E_UNDO_STALE", err)
	}
}

func TestWriteCreatesAndReplaces(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "new.txt")
	registry := NewRegistry()

	if _, err := registry.Write(path, "created\n", 0); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := readBack(t, path); got != "created\n" {
		t.Fatalf("content = %q", got)
	}

	if _, err := registry.Write(path, "replaced\n", 0); err != nil {
		t.Fatalf("Write over: %v", err)
	}
	if got := readBack(t, path); got != "replaced\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestWriteRejectsNUL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "new.txt")
	registry := NewRegistry()

	_, err := registry.Write(path, "a\x00b\n", 0)
	if err == nil || !strings.Contains(err.Error(), "E_BAD_SHAPE") {
		t.Fatalf("error = %v, want E_BAD_SHAPE", err)
	}
}

func TestReadTextGates(t *testing.T) {
	dir := t.TempDir()
	directory := filepath.Join(dir, "sub")
	if err := os.Mkdir(directory, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	binary := filepath.Join(dir, "bin")
	if err := os.WriteFile(binary, []byte("a\x00b"), 0o644); err != nil {
		t.Fatalf("seed binary: %v", err)
	}
	png := filepath.Join(dir, "pic.png")
	if err := os.WriteFile(png, []byte{0x89, 'P', 'N', 'G', 1, 2, 3}, 0o644); err != nil {
		t.Fatalf("seed png: %v", err)
	}

	cases := []struct {
		path string
		code string
	}{
		{directory, "E_NOT_TEXT"},
		{binary, "E_NOT_TEXT"},
		{png, "E_NOT_TEXT"},
		{filepath.Join(dir, "missing.txt"), "E_NOT_FOUND"},
	}

	for _, tc := range cases {
		_, _, err := ReadText(tc.path)
		if err == nil {
			t.Fatalf("ReadText(%s) succeeded, want a refusal", tc.path)
		}
		if !strings.Contains(err.Error(), tc.code) {
			t.Fatalf("ReadText(%s) error = %v, want %s", tc.path, err, tc.code)
		}
	}
}

func TestServedAnchorsSurviveReRead(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 2)

	second, err := registry.Serve(path, 1, 2)
	if err != nil {
		t.Fatalf("second Serve: %v", err)
	}
	for index, row := range second {
		got, _ := AnchorOf(row)
		if got != anchors[index] {
			t.Fatalf("anchor changed between reads: %q vs %q", got, anchors[index])
		}
	}
}

func TestStaleAnchorCarriesRelocatedRow(t *testing.T) {
	path := newFile(t, "dup\nsolo\ndup\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 3)

	// Removing the first duplicate frees its base anchor, so the second
	// duplicate's probed anchor goes stale while the content survives.
	if err := os.WriteFile(path, []byte("solo\ndup\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}

	_, err := registry.Insert(path, anchors[2], "after", "x\n")
	if err == nil || !strings.Contains(err.Error(), "E_STALE_ANCHOR") {
		t.Fatalf("error = %v, want E_STALE_ANCHOR", err)
	}
	if got := readBack(t, path); got != "solo\ndup\n" {
		t.Fatalf("content = %q, want the refusal to write nothing", got)
	}

	rows := strings.Split(err.Error(), "\n\n")
	fresh, ok := AnchorOf(rows[len(rows)-1])
	if !ok {
		t.Fatalf("refusal carries no relocated row: %v", err)
	}
	if fresh == anchors[2] {
		t.Fatal("the relocated row must carry a fresh anchor")
	}

	if _, err := registry.Insert(path, fresh, "after", "x\n"); err != nil {
		t.Fatalf("retry with the relocated anchor: %v", err)
	}
	if got := readBack(t, path); got != "solo\ndup\nx\n" {
		t.Fatalf("content = %q, want the retry to succeed without a read", got)
	}
}

func TestStaleAnchorWithAmbiguousMatches(t *testing.T) {
	path := newFile(t, "dup\ndup\ndup\ndup\ndup\nsolo\n")
	registry := NewRegistry()
	anchors := anchorsOf(t, registry, path, 6)

	// Removing the first duplicate makes the last duplicate's anchor stale,
	// and its content stays ambiguous: more matches than MaxStaleMatches.
	if err := os.WriteFile(path, []byte("dup\ndup\ndup\ndup\nsolo\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}

	_, err := registry.Insert(path, anchors[4], "after", "x\n")
	if err == nil || !strings.Contains(err.Error(), "E_STALE_ANCHOR") {
		t.Fatalf("error = %v, want E_STALE_ANCHOR", err)
	}
	if strings.Contains(err.Error(), "retry with the fresh anchor") {
		t.Fatalf("error = %v, want no relocated rows for ambiguous content", err)
	}
	if got := readBack(t, path); got != "dup\ndup\ndup\ndup\nsolo\n" {
		t.Fatalf("content = %q, want the refusal to write nothing", got)
	}
}

func TestStaleAnchorNeverServed(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	anchorsOf(t, registry, path, 2)

	_, err := registry.Insert(path, "zzzzz", "after", "x\n")
	if err == nil || !strings.Contains(err.Error(), "E_STALE_ANCHOR") {
		t.Fatalf("error = %v, want E_STALE_ANCHOR", err)
	}
	if !strings.Contains(err.Error(), "never served") {
		t.Fatalf("error = %v, want the never-served wording", err)
	}
}

func TestRangeStaleRefusalServesItsRows(t *testing.T) {
	path := newFile(t, "alpha\nbravo\ncharlie\ndelta\necho\nfoxtrot\n")
	registry := NewRegistry()

	view, err := registry.FileView(path, nil)
	if err != nil {
		t.Fatalf("FileView: %v", err)
	}
	anchors := view.Anchors
	if _, err := registry.Serve(path, 1, 3); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	_, err = registry.Replace(path, anchors[0], anchors[5], "single\n")
	if err == nil || !strings.Contains(err.Error(), "E_RANGE_STALE") {
		t.Fatalf("error = %v, want E_RANGE_STALE", err)
	}
	if !strings.Contains(err.Error(), "was not served for this path") {
		t.Fatalf("error = %v, want the per-path wording in the refusal", err)
	}
	if !strings.Contains(err.Error(), "no read needed") {
		t.Fatalf("error = %v, want the no-read hint when all stale rows are shown", err)
	}
	if got := readBack(t, path); got != "alpha\nbravo\ncharlie\ndelta\necho\nfoxtrot\n" {
		t.Fatalf("content = %q, want the refusal to write nothing", got)
	}

	if _, err := registry.Replace(path, anchors[0], anchors[5], "single\n"); err != nil {
		t.Fatalf("retry with the served anchors: %v", err)
	}
	if got := readBack(t, path); got != "single\n" {
		t.Fatalf("content = %q, want the retry to succeed without a read", got)
	}
}

func TestReplaceByLineNumberFallback(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\n")
	registry := NewRegistry()
	if _, err := registry.Serve(path, 1, 3); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := registry.Replace(path, "2", "2", "TWO\n"); err != nil {
		t.Fatalf("Replace by line number: %v", err)
	}
	if got := readBack(t, path); got != "one\nTWO\nthree\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestReplaceByLineNumberRefusesUnshownAndOutOfRange(t *testing.T) {
	path := newFile(t, "one\ntwo\nthree\nfour\n")
	registry := NewRegistry()
	if _, err := registry.Serve(path, 1, 2); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := registry.Replace(path, "3", "3", "THREE\n"); err == nil || !strings.Contains(err.Error(), "E_RANGE_STALE") {
		t.Fatalf("unshown line: error = %v, want E_RANGE_STALE", err)
	}
	if _, err := registry.Replace(path, "99", "99", "x\n"); err == nil || !strings.Contains(err.Error(), "E_BAD_REF") {
		t.Fatalf("out of range: error = %v, want E_BAD_REF", err)
	}
	if _, err := registry.Replace(path, "0", "0", "x\n"); err == nil || !strings.Contains(err.Error(), "E_BAD_REF") {
		t.Fatalf("zero line: error = %v, want E_BAD_REF", err)
	}
}

func TestInsertByLineNumberFallback(t *testing.T) {
	path := newFile(t, "one\ntwo\n")
	registry := NewRegistry()
	if _, err := registry.Serve(path, 1, 2); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := registry.Insert(path, "1", "after", "middle\n"); err != nil {
		t.Fatalf("Insert by line number: %v", err)
	}
	if got := readBack(t, path); got != "one\nmiddle\ntwo\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestReplaceMatchByLineNumberFallback(t *testing.T) {
	path := newFile(t, "run(ctx)\nrun(ctx) again\nother\n")
	registry := NewRegistry()
	if _, err := registry.Serve(path, 1, 2); err != nil {
		t.Fatalf("Serve: %v", err)
	}
	if _, err := registry.ReplaceMatch(path, "1", "2", "run", "walk", false); err != nil {
		t.Fatalf("ReplaceMatch by line number: %v", err)
	}
	if got := readBack(t, path); got != "walk(ctx)\nwalk(ctx) again\nother\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestRangeStaleRefusalNamesTheUnshownTail(t *testing.T) {
	var lines []string
	for index := 1; index <= MaxRangeStaleLines+10; index++ {
		lines = append(lines, fmt.Sprintf("line%03d", index))
	}
	path := newFile(t, strings.Join(lines, "\n")+"\n")
	registry := NewRegistry()

	view, err := registry.FileView(path, nil)
	if err != nil {
		t.Fatalf("FileView: %v", err)
	}
	anchors := view.Anchors
	if _, err := registry.Serve(path, 1, 1); err != nil {
		t.Fatalf("Serve: %v", err)
	}

	_, err = registry.Replace(path, anchors[0], anchors[len(anchors)-1], "single\n")
	if err == nil || !strings.Contains(err.Error(), "E_RANGE_STALE") {
		t.Fatalf("error = %v, want E_RANGE_STALE", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("%d stale line(s) beyond line %d", 9, MaxRangeStaleLines+1)) {
		t.Fatalf("error = %v, want the unshown-tail note", err)
	}
	if strings.Contains(err.Error(), "no read needed") {
		t.Fatalf("error = %v, want no blanket no-read hint when stale lines are unshown", err)
	}
}

func TestFileViewMakesHitLinesEditable(t *testing.T) {
	t.Parallel()

	path := newFile(t, "one\ntarget\ntwo\n")
	registry := NewRegistry()

	view, err := registry.FileView(path, []int{2})
	if err != nil {
		t.Fatalf("FileView() error = %v", err)
	}
	anchor := view.AnchorAt(2)
	if anchor == "" {
		t.Fatal("the hit line carries no anchor")
	}
	if _, err := registry.Replace(path, anchor, anchor, "found\n"); err != nil {
		t.Fatalf("Replace() of a search hit error = %v", err)
	}
	if got := readBack(t, path); got != "one\nfound\ntwo\n" {
		t.Fatalf("content = %q, want the hit replaced without a read", got)
	}
}
