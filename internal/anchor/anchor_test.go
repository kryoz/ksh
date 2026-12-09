package anchor

import "testing"

// TestHash32 pins XXH32 against vectors produced by the reference hasher.
// Anchors depend on these values, so a regression here silently renames every
// line in every file.
func TestHash32(t *testing.T) {
	cases := []struct {
		input string
		want  uint32
	}{
		{"", 0x02cc5d05},
		{"a", 0x550d7456},
		{"abc", 0x32d153ff},
		{"hello world", 0xcebb6622},
		{"Be terse.", 0xc31803bd},
		{"package main\n\nimport \"fmt\"", 0x8f79addd},
		{string(make([]byte, 16)), 0x8e022b3a},
		{"the quick brown fox jumps over the lazy dog", 0x66716377},
		{"package main\n\nimport (\n\t\"fmt\"\n)\n\nfunc main() { fmt.Println(\"hi\") }\n", 0x581067ae},
	}

	for _, tc := range cases {
		got := Hash32([]byte(tc.input), 0)
		if got != tc.want {
			t.Errorf("Hash32(%q) = %#x, want %#x", tc.input, got, tc.want)
		}
	}
}

func TestCanon(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  string
	}{
		{"trims trailing spaces", "let's go   ", "let's go"},
		{"trims tabs", "x\t\t", "x"},
		{"drops carriage returns", "a\rb\r\nc", "ab\nc"},
		{"keeps leading space", "  indented", "  indented"},
		{"empty", "", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Canon(tc.input); got != tc.want {
				t.Errorf("Canon(%q) = %q, want %q", tc.input, got, tc.want)
			}
		})
	}
}

func TestCanonTruncatesAtRuneBoundary(t *testing.T) {
	long := "x" + string(make([]byte, MaxHashSourceBytes))
	got := Canon(long)

	if len(got) > MaxHashSourceBytes {
		t.Fatalf("Canon length %d exceeds the %d byte cap", len(got), MaxHashSourceBytes)
	}
	if got[len(got)-1] == 'x' {
		t.Fatal("expected the long run of x to be cut")
	}

	multibyte := "é"
	for range MaxHashSourceBytes {
		multibyte += "é"
	}
	cut := Canon(multibyte)
	if len(cut) > MaxHashSourceBytes {
		t.Fatalf("truncation exceeded the cap: %d", len(cut))
	}
	for _, r := range cut {
		if r == '\uFFFD' {
			t.Fatal("truncation split a rune")
		}
	}
}

func TestAnchorAtRoundTrip(t *testing.T) {
	for _, index := range []int{0, 1, 25, 26, 27, 1000, Space - 1} {
		anchor := AnchorAt(index)
		if len(anchor) != AnchorLen {
			t.Fatalf("AnchorAt(%d) = %q, want %d letters", index, anchor, AnchorLen)
		}
		back, ok := IndexOfAnchor(anchor)
		if !ok || back != index {
			t.Fatalf("IndexOfAnchor(%q) = %d, %v; want %d", anchor, back, ok, index)
		}
	}

	if _, ok := IndexOfAnchor("abcde"); !ok {
		t.Fatal("a five-letter anchor must parse")
	}
	for _, bad := range []string{"", "abcd", "abcdef", "abcde1", "ABCDE", "abcde "} {
		if _, ok := IndexOfAnchor(bad); ok {
			t.Errorf("IndexOfAnchor(%q) accepted a malformed anchor", bad)
		}
	}
}

func TestAllocateUniqueAndStable(t *testing.T) {
	lines := []string{"alpha", "beta", "alpha", "gamma", "beta"}

	first := Allocate(lines)
	seen := map[string]int{}
	for index, anchor := range first.Anchors() {
		if line, dup := seen[anchor]; dup {
			t.Fatalf("anchor %q shared by lines %d and %d", anchor, line, index+1)
		}
		seen[anchor] = index + 1
	}

	second := Allocate(lines)
	for index := range first.Anchors() {
		if first.Anchors()[index] != second.Anchors()[index] {
			t.Fatalf("allocation is not deterministic at line %d", index+1)
		}
	}

	if _, ok := first.Resolve("zzzzz"); ok {
		t.Fatal("resolving an unknown anchor must fail")
	}
}

func TestAllocateIdenticalLinesDiffer(t *testing.T) {
	alloc := Allocate([]string{"same", "same", "same"})
	anchors := map[string]bool{}
	for _, anchor := range alloc.Anchors() {
		if anchors[anchor] {
			t.Fatal("repeated lines must get distinct anchors")
		}
		anchors[anchor] = true
	}
}

func TestResolveAnchorLine(t *testing.T) {
	lines := []string{"one", "two", "three"}
	alloc := Allocate(lines)

	for index, anchor := range alloc.Anchors() {
		line, ok := alloc.Resolve(anchor)
		if !ok || line != index+1 {
			t.Fatalf("Resolve(%q) = %d, %v; want %d", anchor, line, ok, index+1)
		}
	}
}

func TestParseDocumentEndings(t *testing.T) {
	cases := []struct {
		name     string
		raw      string
		lines    []string
		seps     []Ending
		rendered string
	}{
		{"lf", "a\nb\n", []string{"a", "b"}, []Ending{"\n", "\n"}, "a\nb\n"},
		{"crlf", "a\r\nb\r\n", []string{"a", "b"}, []Ending{"\r\n", "\r\n"}, "a\r\nb\r\n"},
		{"no trailing newline", "a\nb", []string{"a", "b"}, []Ending{"\n", ""}, "a\nb"},
		{"empty", "", []string{""}, []Ending{""}, ""},
		{"blank line", "a\n\nb", []string{"a", "", "b"}, []Ending{"\n", "\n", ""}, "a\n\nb"},
		{"cr only", "a\rb", []string{"a", "b"}, []Ending{"\r", ""}, "a\rb"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doc := ParseDocument(tc.raw)
			if len(doc.Lines) != len(tc.lines) {
				t.Fatalf("lines = %q, want %q", doc.Lines, tc.lines)
			}
			for index := range tc.lines {
				if doc.Lines[index] != tc.lines[index] || doc.Seps[index] != tc.seps[index] {
					t.Fatalf("line %d = %q/%q, want %q/%q", index, doc.Lines[index], doc.Seps[index], tc.lines[index], tc.seps[index])
				}
			}
			if got := doc.Render(); got != tc.rendered {
				t.Fatalf("Render() = %q, want %q", got, tc.rendered)
			}
		})
	}
}

func TestParseDocumentKeepsBOM(t *testing.T) {
	doc := ParseDocument(BOM + "x\n")
	if doc.BOM != BOM {
		t.Fatalf("BOM = %q, want the mark", doc.BOM)
	}
	if doc.Lines[0] != "x" {
		t.Fatalf("lines = %q, want the mark stripped from the text", doc.Lines)
	}
	if doc.Render() != BOM+"x\n" {
		t.Fatalf("Render() = %q, want the mark restored", doc.Render())
	}
}

func TestParseTextLines(t *testing.T) {
	cases := []struct {
		text   string
		lines  []string
		ending bool
	}{
		{"", nil, false},
		{"\n", []string{""}, true},
		{"a\n", []string{"a"}, true},
		{"a", []string{"a"}, false},
		{"a\nb\n", []string{"a", "b"}, true},
		{"a\nb", []string{"a", "b"}, false},
		{"a\n\n", []string{"a", ""}, true},
	}

	for _, tc := range cases {
		got := ParseTextLines(tc.text)
		if got.Ending != tc.ending {
			t.Errorf("ParseTextLines(%q).Ending = %v, want %v", tc.text, got.Ending, tc.ending)
		}
		if len(got.Lines) != len(tc.lines) {
			t.Errorf("ParseTextLines(%q) = %q, want %q", tc.text, got.Lines, tc.lines)
			continue
		}
		for index := range tc.lines {
			if got.Lines[index] != tc.lines[index] {
				t.Errorf("ParseTextLines(%q)[%d] = %q, want %q", tc.text, index, got.Lines[index], tc.lines[index])
			}
		}
	}
}

func TestChangedRange(t *testing.T) {
	cases := []struct {
		name                         string
		before, after                []string
		first, lastBefore, lastAfter int
	}{
		{"identical", []string{"a", "b"}, []string{"a", "b"}, 0, 0, 0},
		{"one line changed", []string{"a", "b", "c"}, []string{"a", "B", "c"}, 2, 2, 2},
		{"line added", []string{"a", "c"}, []string{"a", "b", "c"}, 2, 1, 2},
		{"appended", []string{"a"}, []string{"a", "b"}, 2, 1, 2},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			first, lastBefore, lastAfter := changedRange(tc.before, tc.after)
			if first != tc.first || lastBefore != tc.lastBefore || lastAfter != tc.lastAfter {
				t.Fatalf("changedRange = %d,%d,%d; want %d,%d,%d",
					first, lastBefore, lastAfter, tc.first, tc.lastBefore, tc.lastAfter)
			}
		})
	}
}

func TestIsIsolated(t *testing.T) {
	cases := []struct {
		name   string
		line   string
		needle string
		want   bool
	}{
		{"word edge", "func run(ctx context.Context)", "run", true},
		{"inside identifier", "func run(ctx context.Context)", "un", false},
		{"punctuation edge", "value = cfg.Timeout", "Timeout", true},
		{"dot edge", "x.foo()", "foo", true},
		{"cjk is prose", "脚本bun run", "bun", true},
		{"underscore continues", "max_size = 1", "size", false},
		{"dollar continues", "total$sum", "sum", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isIsolated(tc.line, tc.needle); got != tc.want {
				t.Fatalf("isIsolated(%q, %q) = %v, want %v", tc.line, tc.needle, got, tc.want)
			}
		})
	}
}

func TestRowFormat(t *testing.T) {
	cases := []struct {
		name        string
		row         string
		wantAnchor  string
		wantContent string
		wantOK      bool
	}{
		{"numbered row", "7:abcde│package main", "abcde", "package main", true},
		{"context row", "7-abcde│package main", "abcde", "package main", true},
		{"bare anchor row", "abcde│package main", "abcde", "package main", true},
		{"added diff row", "+7:abcde│package main", "abcde", "package main", true},
		{"removed diff row", "-12:abcde│package main", "abcde", "package main", true},
		{"empty content", "1:abcde│", "abcde", "", true},
		{"anchor alone", "abcde", "abcde", "", true},
		{"numbered anchor alone", "12:abcde", "abcde", "", true},
		{"plain text", "x = 1", "", "", false},
		{"numbered plain text", "1:24", "", "", false},
		{"malformed anchor", "1:ABCde│x", "", "", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotAnchor, gotOK := AnchorOf(tc.row)
			if gotAnchor != tc.wantAnchor || gotOK != tc.wantOK {
				t.Errorf("AnchorOf(%q) = %q, %v, want %q, %v", tc.row, gotAnchor, gotOK, tc.wantAnchor, tc.wantOK)
			}

			gotContent, gotOK := RowContent(tc.row)
			if gotContent != tc.wantContent || gotOK != tc.wantOK {
				t.Errorf("RowContent(%q) = %q, %v, want %q, %v", tc.row, gotContent, gotOK, tc.wantContent, tc.wantOK)
			}
		})
	}

	if got := Row(7, "abcde", "x"); got != "7:abcde│x" {
		t.Errorf("Row = %q, want %q", got, "7:abcde│x")
	}
	if got := RowNumbered(7, "-", "abcde", "x"); got != "7-abcde│x" {
		t.Errorf("RowNumbered = %q, want %q", got, "7-abcde│x")
	}
}

func TestStripRowPrefix(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"abcde", "abcde"},
		{"  abcde  ", "abcde"},
		{"abcde│content", "abcde"},
		{"+abcde│content", "abcde"},
		{"-abcde│content", "abcde"},
		{"\"abcde\"", "abcde"},
		{"not an anchor", "not an anchor"},
		{"", ""},
	}

	for _, tc := range cases {
		if got := StripRowPrefix(tc.in); got != tc.want {
			t.Errorf("StripRowPrefix(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDetectEnding(t *testing.T) {
	cases := []struct {
		content string
		want    Ending
	}{
		{"a\nb\n", EndingLF},
		{"a\r\nb\r\n", EndingCRLF},
		{"a\rb", EndingCR},
		{"no newlines", EndingLF},
		{"", EndingLF},
	}

	for _, tc := range cases {
		if got := DetectEnding(tc.content); got != tc.want {
			t.Errorf("DetectEnding(%q) = %q, want %q", tc.content, got, tc.want)
		}
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		size int64
		head []byte
		code string
	}{
		{"text", 10, []byte("package main"), ""},
		{"nul", 10, []byte("a\x00b"), "E_NOT_TEXT"},
		{"png", 10, []byte{0x89, 'P', 'N', 'G', 0, 0, 0, 0}, "E_NOT_TEXT"},
		{"utf16 le", 10, []byte{0xFF, 0xFE, 'a', 0}, "E_NOT_TEXT"},
		{"utf32 be", 10, []byte{0, 0, 0xFE, 0xFF}, "E_NOT_TEXT"},
		{"too large", MaxFileBytes + 1, []byte("x"), "E_FILE_TOO_LARGE"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := Classify("f", tc.size, tc.head)
			if tc.code == "" {
				if err != nil {
					t.Fatalf("Classify = %v, want text", err)
				}
				return
			}
			kind, ok := err.(*KindError)
			if !ok {
				t.Fatalf("Classify = %v, want a %s error", err, tc.code)
			}
			if kind.Code != tc.code {
				t.Fatalf("code = %s, want %s", kind.Code, tc.code)
			}
		})
	}
}
