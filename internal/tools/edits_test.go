package tools_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/tools"
)

// keptHandlePattern matches the handle a refusal names for a kept text.
var keptHandlePattern = regexp.MustCompile(`kept as (d\d+)`)

// editFixture seeds a file and returns the tools that work on it, sharing one
// anchor registry the way the app wires them.
func editFixture(t *testing.T, content string) (string, *anchor.Registry, map[string]tools.Tool) {
	t.Helper()

	root := t.TempDir()
	path := filepath.Join(root, "code.go")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("seeding the file: %v", err)
	}

	registry := anchor.NewRegistry()
	drafts := tools.NewDrafts()

	return root, registry, map[string]tools.Tool{
		"read":             tools.NewRead(root, registry),
		"grep":             tools.NewGrep(root, "", registry),
		"find":             tools.NewFind(root, ""),
		"edit":             tools.NewReplace(root, registry).WithDrafts(drafts),
		"replace_match":    tools.NewReplaceMatch(root, registry),
		"insert":           tools.NewInsert(root, registry).WithDrafts(drafts),
		"undo_last_change": tools.NewUndo(root, registry),
		"write":            tools.NewWrite(root, registry).WithDrafts(drafts),
	}
}

func call(t *testing.T, tool tools.Tool, args string) tools.Result {
	t.Helper()

	result, err := tool.Execute(context.Background(), json.RawMessage(args), nil)
	if err != nil {
		t.Fatalf("Execute(%s) error = %v", tool.Name(), err)
	}

	return result
}

// anchorsOf reads a file through the read tool and returns its anchors.
func anchorsOf(t *testing.T, read tools.Tool) []string {
	t.Helper()

	result := call(t, read, `{"path":"code.go"}`)
	if result.IsError {
		t.Fatalf("read failed: %s", result.Content)
	}

	body := result.Content
	if index := strings.Index(body, "\n["); index >= 0 {
		body = body[:index]
	}

	lines := strings.Split(body, "\n")
	anchors := make([]string, 0, len(lines))
	for _, line := range lines {
		handle, found := anchor.AnchorOf(line)
		if !found {
			t.Fatalf("row without an anchor: %q", line)
		}
		anchors = append(anchors, handle)
	}

	return anchors
}

func quoteArgs(fields map[string]any) string {
	raw, err := json.Marshal(fields)
	if err != nil {
		panic(err)
	}

	return string(raw)
}

func content(t *testing.T, root string) string {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(root, "code.go"))
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}

	return string(raw)
}

func TestEditToolsReplace(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "package a\n\nfunc run() {}\n")
	anchors := anchorsOf(t, toolset["read"])

	result := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "code.go",
		"remove_from": anchors[2],
		"remove_to":   anchors[2],
		"text":        "func walk() {}\n",
	}))
	if result.IsError {
		t.Fatalf("replace failed: %s", result.Content)
	}
	if !strings.Contains(result.Content, "Successfully replaced") {
		t.Fatalf("content = %q", result.Content)
	}

	want := "package a\n\nfunc walk() {}\n"
	if got := content(t, root); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestEditToolsLineNumberFallback(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntwo\nthree\n")
	// Read first so the lines are served; the fallback still requires the
	// served check, so an unread line would be refused.
	_ = anchorsOf(t, toolset["read"])

	// Line number as a string.
	result := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "code.go",
		"remove_from": "2",
		"remove_to":   "2",
		"text":        "TWO\n",
	}))
	if result.IsError {
		t.Fatalf("edit by line-number string failed: %s", result.Content)
	}
	if got := content(t, root); got != "one\nTWO\nthree\n" {
		t.Fatalf("content = %q", got)
	}

	// Line number as a JSON number, for insert.
	inserted := call(t, toolset["insert"], quoteArgs(map[string]any{
		"path":      "code.go",
		"anchor":    1,
		"direction": "after",
		"text":      "middle\n",
	}))
	if inserted.IsError {
		t.Fatalf("insert by line-number integer failed: %s", inserted.Content)
	}
	if got := content(t, root); got != "one\nmiddle\nTWO\nthree\n" {
		t.Fatalf("content = %q", got)
	}
}

func TestEditToolsRefuseUnreadRange(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntwo\nthree\n")
	anchors := anchorsOf(t, toolset["read"])

	if err := os.WriteFile(filepath.Join(root, "code.go"), []byte("one\nTWO\nthree\n"), 0o644); err != nil {
		t.Fatalf("external edit: %v", err)
	}
	// The file changed on disk, so the handles shown before no longer match.
	result := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "code.go",
		"remove_from": anchors[1],
		"remove_to":   anchors[1],
		"text":        "TWO\n",
	}))
	if !result.IsError {
		t.Fatalf("replace of a stale anchor succeeded: %s", result.Content)
	}
	if !strings.Contains(result.Content, "E_STALE_ANCHOR") {
		t.Fatalf("content = %q, want E_STALE_ANCHOR", result.Content)
	}
}

func TestEditToolsReplaceMatch(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "alpha := 1\nbeta := 2\n")
	anchors := anchorsOf(t, toolset["read"])

	result := call(t, toolset["replace_match"], quoteArgs(map[string]any{
		"path":         "code.go",
		"replace_from": anchors[0],
		"replace_to":   anchors[1],
		"match":        ":=",
		"replacement":  "=",
	}))
	if result.IsError {
		t.Fatalf("replace_match failed: %s", result.Content)
	}

	want := "alpha = 1\nbeta = 2\n"
	if got := content(t, root); got != want {
		t.Fatalf("content = %q, want %q", got, want)
	}
}

func TestEditToolsReplaceMatchIsolation(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "func runner() {}\n")
	anchors := anchorsOf(t, toolset["read"])

	result := call(t, toolset["replace_match"], quoteArgs(map[string]any{
		"path":         "code.go",
		"replace_from": anchors[0],
		"replace_to":   anchors[0],
		"match":        "run",
		"replacement":  "walk",
	}))
	if !result.IsError {
		t.Fatalf("an embedded match must be refused: %s", result.Content)
	}
	if !strings.Contains(result.Content, "E_MATCH_NOT_ISOLATED") {
		t.Fatalf("content = %q, want E_MATCH_NOT_ISOLATED", result.Content)
	}
	if strings.Contains(content(t, root), "walk") {
		t.Fatal("a refused match must not write")
	}

	allowed := call(t, toolset["replace_match"], quoteArgs(map[string]any{
		"path":               "code.go",
		"replace_from":       anchors[0],
		"replace_to":         anchors[0],
		"match":              "run",
		"replacement":        "walk",
		"allowEmbeddedMatch": true,
	}))
	if allowed.IsError {
		t.Fatalf("allowEmbeddedMatch: %s", allowed.Content)
	}
}

func TestEditToolsInsertAndUndo(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntwo\n")
	anchors := anchorsOf(t, toolset["read"])

	inserted := call(t, toolset["insert"], quoteArgs(map[string]any{
		"path":      "code.go",
		"anchor":    anchors[0],
		"direction": "after",
		"text":      "middle\n",
	}))
	if inserted.IsError {
		t.Fatalf("insert failed: %s", inserted.Content)
	}
	if got := content(t, root); got != "one\nmiddle\ntwo\n" {
		t.Fatalf("content = %q", got)
	}
	// The insert served the changed region, so its anchors are usable again.
	latest := anchorsOf(t, toolset["read"])
	if len(latest) != 3 {
		t.Fatalf("read after insert served %d anchors, want 3", len(latest))
	}
	undone := call(t, toolset["undo_last_change"], `{"path":"code.go"}`)
	if undone.IsError {
		t.Fatalf("undo failed: %s", undone.Content)
	}
	if got := content(t, root); got != "one\ntwo\n" {
		t.Fatalf("after undo content = %q", got)
	}

	none := call(t, toolset["undo_last_change"], `{"path":"code.go"}`)
	if !none.IsError || !strings.Contains(none.Content, "E_UNDO_NONE") {
		t.Fatalf("second undo = %q, want E_UNDO_NONE", none.Content)
	}
}

func TestEditToolsWriteCreates(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "seed\n")

	result := call(t, toolset["write"], quoteArgs(map[string]any{
		"path":    "new.go",
		"content": "package b\n",
	}))
	if result.IsError {
		t.Fatalf("write failed: %s", result.Content)
	}

	raw, err := os.ReadFile(filepath.Join(root, "new.go"))
	if err != nil {
		t.Fatalf("created file: %v", err)
	}
	if string(raw) != "package b\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

func TestWriteRefusesOutsideTheRoot(t *testing.T) {
	t.Parallel()

	_, _, toolset := editFixture(t, "seed\n")
	outside := filepath.Join(filepath.Dir(filepath.Clean(os.TempDir())), "ksh-outside")

	result := call(t, toolset["write"], quoteArgs(map[string]any{
		"path":    filepath.Join(outside, "victim.txt"),
		"content": "written\n",
	}))
	if !result.IsError || !strings.Contains(result.Content, "outside the project root") {
		t.Fatalf("write = %+v, want the escape refused", result)
	}
	if _, err := os.Stat(filepath.Join(outside, "victim.txt")); !os.IsNotExist(err) {
		t.Fatalf("file outside the root was written: %v", err)
	}
}

func TestEditToolsRejectMissingArguments(t *testing.T) {
	t.Parallel()

	_, _, toolset := editFixture(t, "one\n")

	cases := []struct {
		tool string
		args string
	}{
		{"edit", `{"path":"code.go","remove_from":"aaaaa"}`},
		{"replace_match", `{"path":"code.go","replace_from":"aaaaa","replace_to":"aaaaa"}`},
		{"insert", `{"path":"code.go","anchor":"aaaaa"}`},
		{"undo_last_change", `{}`},
		{"write", `{"content":"x"}`},
	}
	// Fields each call is missing, per tool.
	missingFields := map[string][]string{
		"edit":             {"remove_to"},
		"replace_match":    {"match"},
		"insert":           {"direction"},
		"undo_last_change": {"path"},
		"write":            {"path"},
	}

	for _, tc := range cases {
		result := call(t, toolset[tc.tool], tc.args)
		if !result.IsError {
			t.Fatalf("%s accepted a malformed call: %s", tc.tool, result.Content)
		}
		// The refusal has to name the schema fields: "argument 2" cannot be
		// mapped back to what the model sent, and it retries blind.
		for _, name := range missingFields[tc.tool] {
			if !strings.Contains(result.Content, name) {
				t.Fatalf("%s content = %q, want it to name %q", tc.tool, result.Content, name)
			}
		}
		if !strings.Contains(result.Content, "E_BAD_SHAPE") && !strings.Contains(result.Content, "E_BAD_REF") {
			t.Fatalf("%s content = %q, want a protocol code", tc.tool, result.Content)
		}
	}
}

// TestWriteServesAnchorsOfWhatItWrote pins the write contract: the file is
// editable in the call after the write, with no read in between.
func TestWriteServesAnchorsOfWhatItWrote(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "seed\n")

	written := call(t, toolset["write"], quoteArgs(map[string]any{
		"path":    "pkg/new.go",
		"content": "package new\n\nfunc A() {}\n",
	}))
	if written.IsError {
		t.Fatalf("write failed: %s", written.Content)
	}
	if !strings.Contains(written.Content, "Anchors of the written file:") {
		t.Fatalf("write content = %q, want the served anchors", written.Content)
	}
	// The parent directory is created by the write, not by the user.
	if _, err := os.Stat(filepath.Join(root, "pkg", "new.go")); err != nil {
		t.Fatalf("write into a missing directory: %v", err)
	}

	body := written.Content
	start := strings.Index(body, "Anchors of the written file:\n") + len("Anchors of the written file:\n")
	first := strings.Split(body[start:], "\n")[0]
	handle, found := anchor.AnchorOf(first)
	if !found {
		t.Fatalf("served row = %q, want an anchor gutter", first)
	}

	edited := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "pkg/new.go",
		"remove_from": handle,
		"remove_to":   handle,
		"text":        "package new\n",
	}))
	if edited.IsError {
		t.Fatalf("replace after write = %q, want the served anchor to be usable", edited.Content)
	}
	raw, err := os.ReadFile(filepath.Join(root, "pkg", "new.go"))
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if string(raw) != "package new\n\nfunc A() {}\n" {
		t.Fatalf("content = %q", string(raw))
	}
}

// TestWriteRefusesPastedAnchors keeps a model from burying the anchor gutter in
// the file it writes: the rows it was shown are not content.
func TestWriteRefusesPastedAnchors(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntwo\n")

	anchors := anchorsOf(t, toolset["read"])
	pasted := anchors[0] + "│one\nplain line\n"

	result := call(t, toolset["write"], quoteArgs(map[string]any{
		"path":    "code.go",
		"content": pasted,
	}))
	if !result.IsError || !strings.Contains(result.Content, "E_WRITE_HASH_ECHO") {
		t.Fatalf("write = %+v, want E_WRITE_HASH_ECHO", result)
	}

	raw, err := os.ReadFile(filepath.Join(root, "code.go"))
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if string(raw) != "one\ntwo\n" {
		t.Fatalf("content = %q, want the refused write to touch nothing", string(raw))
	}
}

// TestWriteServesNoAnchorsForAForeignFile pins that the echo guard is per file:
// an anchor of another file is plain text here.
func TestWriteServesNoAnchorsForAForeignFile(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntwo\n")

	anchors := anchorsOf(t, toolset["read"])

	result := call(t, toolset["write"], quoteArgs(map[string]any{
		"path":    "other.go",
		"content": anchors[0] + "│one\n",
	}))
	if result.IsError {
		t.Fatalf("write to another file = %q, want it accepted", result.Content)
	}
	if _, err := os.Stat(filepath.Join(root, "other.go")); err != nil {
		t.Fatalf("written file: %v", err)
	}
}

// TestWriteLimitsTheEchoedRows pins the write echo against the paging tools:
// a long file comes back with at most the requested rows, and the rest is
// named so the model reads it instead of guessing.
func TestWriteLimitsTheEchoedRows(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "seed\n")

	cases := []struct {
		name       string
		args       map[string]any
		wantRows   int
		wantHidden string
	}{
		{name: "default", args: map[string]any{}, wantRows: 120, wantHidden: "[380 more lines were written;"},
		{name: "explicit limit", args: map[string]any{"limit": 5}, wantRows: 5, wantHidden: "[495 more lines were written;"},
		{name: "limit above the cap", args: map[string]any{"limit": 1000}, wantRows: 400, wantHidden: "[100 more lines were written;"},
	}

	content := strings.Repeat("line\n", 500)

	for _, tc := range cases {
		fields := map[string]any{"path": "long.go", "content": content}
		for name, value := range tc.args {
			fields[name] = value
		}

		result := call(t, toolset["write"], quoteArgs(fields))
		if result.IsError {
			t.Fatalf("%s: write failed: %s", tc.name, result.Content)
		}

		start := strings.Index(result.Content, "Anchors of the written file:\n")
		if start < 0 {
			t.Fatalf("%s: content = %q, want the served anchors", tc.name, result.Content)
		}
		rows := strings.Split(result.Content[start+len("Anchors of the written file:\n"):], "\n")
		if len(rows) != tc.wantRows+1 {
			t.Fatalf("%s: echoed %d rows, want %d", tc.name, len(rows)-1, tc.wantRows)
		}
		if !strings.Contains(rows[len(rows)-1], tc.wantHidden) {
			t.Fatalf("%s: last row = %q, want the hidden-lines notice %q", tc.name, rows[len(rows)-1], tc.wantHidden)
		}
	}

	// The cap serves rows, it does not write fewer: the file is complete.
	raw, err := os.ReadFile(filepath.Join(root, "long.go"))
	if err != nil {
		t.Fatalf("reading back: %v", err)
	}
	if string(raw) != content {
		t.Fatalf("content was cut by the echo limit")
	}
}

func TestFindListsFilesByGlob(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "package main\n")
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	for _, path := range []string{"README.md", "notes/a.md", "notes/b.txt"} {
		if err := os.WriteFile(filepath.Join(root, path), []byte("seed\n"), 0o600); err != nil {
			t.Fatalf("WriteFile(%s) error = %v", path, err)
		}
	}

	cases := []struct {
		name    string
		args    string
		want    []string
		wantErr bool
	}{
		{
			name: "pattern without a slash matches any depth",
			args: `{"pattern":"*.md"}`,
			want: []string{"README.md", "notes/a.md"},
		},
		{
			name: "path narrows the search",
			args: `{"pattern":"*.md","path":"notes"}`,
			want: []string{"notes/a.md"},
		},
		{
			name: "limit truncates and says so",
			args: `{"pattern":"*.md","limit":1}`,
			want: []string{"README.md", "(1 more results not listed"},
		},
		{
			name: "no matches is a plain answer",
			args: `{"pattern":"*.rs"}`,
			want: []string{"No matching files."},
		},
		{
			name:    "a missing pattern is refused",
			args:    `{}`,
			wantErr: true,
		},
		{
			name:    "a path outside the root is refused",
			args:    `{"pattern":"*.md","path":"../outside"}`,
			wantErr: true,
		},
		{
			name:    "malformed arguments are refused",
			args:    `{`,
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result := call(t, toolset["find"], tc.args)
			if tc.wantErr {
				if !result.IsError {
					t.Fatalf("Execute(%s) = %q, want an error result", tc.args, result.Content)
				}

				return
			}
			if result.IsError {
				t.Fatalf("Execute(%s) error = %q", tc.args, result.Content)
			}
			for _, want := range tc.want {
				if !strings.Contains(result.Content, want) {
					t.Fatalf("Execute(%s) = %q, want %q", tc.args, result.Content, want)
				}
			}
		})
	}
}

func TestGrepHitsAreEditableWithoutRead(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "one\ntarget\ntwo\n")

	hits := call(t, toolset["grep"], `{"pattern":"target"}`)
	if hits.IsError {
		t.Fatalf("grep failed: %s", hits.Content)
	}
	if !strings.Contains(hits.Content, "=== code.go ===\n") {
		t.Fatalf("grep header = %q, want a path relative to the project root", hits.Content)
	}
	var anchorRef string
	for _, row := range strings.Split(hits.Content, "\n") {
		if strings.Contains(row, "target") {
			if ref, ok := anchor.AnchorOf(row); ok {
				anchorRef = ref

				break
			}
		}
	}
	if anchorRef == "" {
		t.Fatalf("no anchor found in grep output %q", hits.Content)
	}

	edited := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "code.go",
		"remove_from": anchorRef,
		"remove_to":   anchorRef,
		"text":        "found\n",
	}))
	if edited.IsError {
		t.Fatalf("editing a grep hit failed: %s", edited.Content)
	}
	if got := content(t, root); got != "one\nfound\ntwo\n" {
		t.Fatalf("content = %q, want the hit replaced without a read", got)
	}
}

func TestGrepPathArgKeepsRootRelativeHeadersAndServableHits(t *testing.T) {
	t.Parallel()

	root, _, toolset := editFixture(t, "package main\n")
	if err := os.MkdirAll(filepath.Join(root, "notes"), 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	path := filepath.Join(root, "notes", "a.md")
	if err := os.WriteFile(path, []byte("first\ntarget\nlast\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	hits := call(t, toolset["grep"], `{"pattern":"target","path":"notes"}`)
	if hits.IsError {
		t.Fatalf("grep failed: %s", hits.Content)
	}
	if !strings.Contains(hits.Content, "=== notes/a.md ===\n") {
		t.Fatalf("grep output = %q, want the header relative to the project root", hits.Content)
	}
	var anchorRef string
	for _, row := range strings.Split(hits.Content, "\n") {
		if strings.Contains(row, "target") {
			if ref, ok := anchor.AnchorOf(row); ok {
				anchorRef = ref

				break
			}
		}
	}
	if anchorRef == "" {
		t.Fatalf("no anchor found in grep output %q", hits.Content)
	}
	edited := call(t, toolset["edit"], quoteArgs(map[string]any{
		"path":        "notes/a.md",
		"remove_from": anchorRef,
		"remove_to":   anchorRef,
		"text":        "hit\n",
	}))
	if edited.IsError {
		t.Fatalf("editing a grep hit failed: %s", edited.Content)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile() error = %v", err)
	}
	if string(raw) != "first\nhit\nlast\n" {
		t.Fatalf("content = %q, want the hit replaced", string(raw))
	}
}

// keptHandle pulls the draft handle one refusal names.
func keptHandle(t *testing.T, message string) string {
	t.Helper()

	match := keptHandlePattern.FindStringSubmatch(message)
	if match == nil {
		t.Fatalf("refusal names no kept text: %q", message)
	}

	return match[1]
}

// TestEditToolsKeepFailedText covers the retry a failed call leads to: the text
// is kept under a handle and the corrective call names it instead of resending.
func TestEditToolsKeepFailedText(t *testing.T) {
	t.Parallel()

	big := "kept line of text\n" + strings.Repeat("padding line of the kept text\n", 30)

	tests := []struct {
		name string
		run  func(t *testing.T, root string, toolset map[string]tools.Tool)
	}{
		{
			name: "edit retry reuses the kept text",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				failed := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": "zzzzz",
					"remove_to":   "zzzzz",
					"text":        big,
				}))
				if !failed.IsError {
					t.Fatalf("edit with an unknown anchor succeeded: %s", failed.Content)
				}

				retried := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": anchors[0],
					"remove_to":   anchors[0],
					"text_from":   keptHandle(t, failed.Content),
				}))
				if retried.IsError {
					t.Fatalf("retry failed: %s", retried.Content)
				}
				if got := content(t, root); got != big+"two\nthree\n" {
					t.Fatalf("content = %q, want the kept text in place of line one", got)
				}
			},
		},
		{
			name: "insert retry reuses the kept text",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				failed := call(t, toolset["insert"], quoteArgs(map[string]any{
					"path":      "code.go",
					"anchor":    "zzzzz",
					"direction": "after",
					"text":      big,
				}))
				if !failed.IsError {
					t.Fatalf("insert with an unknown anchor succeeded: %s", failed.Content)
				}

				retried := call(t, toolset["insert"], quoteArgs(map[string]any{
					"path":      "code.go",
					"anchor":    anchors[0],
					"direction": "after",
					"text_from": keptHandle(t, failed.Content),
				}))
				if retried.IsError {
					t.Fatalf("retry failed: %s", retried.Content)
				}
				if got := content(t, root); got != "one\n"+big+"two\nthree\n" {
					t.Fatalf("content = %q, want the kept text after line one", got)
				}
			},
		},
		{
			name: "write retry reuses the kept content",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				failed := call(t, toolset["write"], quoteArgs(map[string]any{
					"path":    "../outside.go",
					"content": big,
				}))
				if !failed.IsError {
					t.Fatalf("write outside the project succeeded: %s", failed.Content)
				}
				if !strings.Contains(failed.Content, `"content_from"`) {
					t.Fatalf("refusal does not name content_from: %q", failed.Content)
				}

				retried := call(t, toolset["write"], quoteArgs(map[string]any{
					"path":         "out.go",
					"content_from": keptHandle(t, failed.Content),
				}))
				if retried.IsError {
					t.Fatalf("retry failed: %s", retried.Content)
				}
				raw, err := os.ReadFile(filepath.Join(root, "out.go"))
				if err != nil {
					t.Fatalf("reading back: %v", err)
				}
				if string(raw) != big {
					t.Fatalf("written content = %q, want the kept text", string(raw))
				}
			},
		},
		{
			name: "a write without content is refused",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				before := content(t, root)
				result := call(t, toolset["write"], quoteArgs(map[string]any{"path": "code.go"}))
				if !result.IsError || !strings.Contains(result.Content, "missing content") {
					t.Fatalf("write without content = %q, want E_BAD_SHAPE", result.Content)
				}
				if got := content(t, root); got != before {
					t.Fatalf("content = %q, want the file untouched", got)
				}
			},
		},
		{
			name: "an unknown handle is refused",
			run: func(t *testing.T, _ string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": anchors[0],
					"remove_to":   anchors[0],
					"text_from":   "d99",
				}))
				if !result.IsError || !strings.Contains(result.Content, "d99") {
					t.Fatalf("edit with an unknown handle = %q, want a refusal naming it", result.Content)
				}
			},
		},
		{
			name: "text and text_from together are refused",
			run: func(t *testing.T, _ string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				failed := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": "zzzzz",
					"remove_to":   "zzzzz",
					"text":        big,
				}))
				handle := keptHandle(t, failed.Content)

				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": anchors[0],
					"remove_to":   anchors[0],
					"text":        "small\n",
					"text_from":   handle,
				}))
				if !result.IsError || !strings.Contains(result.Content, "E_BAD_SHAPE") {
					t.Fatalf("edit with both fields = %q, want E_BAD_SHAPE", result.Content)
				}
			},
		},
		{
			name: "a short text gets no handle",
			run: func(t *testing.T, _ string, toolset map[string]tools.Tool) {
				failed := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": "zzzzz",
					"remove_to":   "zzzzz",
					"text":        "short\n",
				}))
				if !failed.IsError {
					t.Fatalf("edit with an unknown anchor succeeded: %s", failed.Content)
				}
				if strings.Contains(failed.Content, "text_from") {
					t.Fatalf("refusal of a short text names a handle: %q", failed.Content)
				}
			},
		},
		{
			name: "edit without text or delete_range is refused",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				before := content(t, root)
				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": anchors[0],
					"remove_to":   anchors[0],
				}))
				if !result.IsError || !strings.Contains(result.Content, "missing text") {
					t.Fatalf("edit without text = %q, want E_BAD_SHAPE", result.Content)
				}
				if got := content(t, root); got != before {
					t.Fatalf("content = %q, want the range untouched", got)
				}
			},
		},
		{
			name: "insert without text is refused",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				before := content(t, root)
				result := call(t, toolset["insert"], quoteArgs(map[string]any{
					"path":      "code.go",
					"anchor":    anchors[0],
					"direction": "after",
				}))
				if !result.IsError || !strings.Contains(result.Content, "missing text") {
					t.Fatalf("insert without text = %q, want E_BAD_SHAPE", result.Content)
				}
				if got := content(t, root); got != before {
					t.Fatalf("content = %q, want the file untouched", got)
				}
			},
		},
		{
			name: "delete_range deletes the range explicitly",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":         "code.go",
					"remove_from":  anchors[0],
					"remove_to":    anchors[0],
					"delete_range": true,
				}))
				if result.IsError {
					t.Fatalf("explicit deletion failed: %s", result.Content)
				}
				if got := content(t, root); got != "two\nthree\n" {
					t.Fatalf("content = %q, want line one deleted", got)
				}
			},
		},
		{
			name: "delete_range with text is refused without a draft hint",
			run: func(t *testing.T, _ string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":         "code.go",
					"remove_from":  anchors[0],
					"remove_to":    anchors[0],
					"text":         big,
					"delete_range": true,
				}))
				if !result.IsError || !strings.Contains(result.Content, "E_BAD_SHAPE") {
					t.Fatalf("delete_range with text = %q, want E_BAD_SHAPE", result.Content)
				}
				if strings.Contains(result.Content, "text_from") {
					t.Fatalf("delete_range conflict names a handle: %q", result.Content)
				}
			},
		},
		{
			name: "a field conflict gets no draft hint",
			run: func(t *testing.T, _ string, toolset map[string]tools.Tool) {
				anchors := anchorsOf(t, toolset["read"])
				result := call(t, toolset["edit"], quoteArgs(map[string]any{
					"path":        "code.go",
					"remove_from": anchors[0],
					"remove_to":   anchors[0],
					"text":        big,
					"text_from":   "d1",
				}))
				if !result.IsError || !strings.Contains(result.Content, "E_BAD_SHAPE") {
					t.Fatalf("edit with both fields = %q, want E_BAD_SHAPE", result.Content)
				}
				if strings.Contains(result.Content, "kept as") {
					t.Fatalf("field conflict stored a draft: %q", result.Content)
				}

				write := call(t, toolset["write"], quoteArgs(map[string]any{
					"path":         "out.go",
					"content":      big,
					"content_from": "d1",
				}))
				if !write.IsError || !strings.Contains(write.Content, "E_BAD_SHAPE") {
					t.Fatalf("write with both fields = %q, want E_BAD_SHAPE", write.Content)
				}
				if strings.Contains(write.Content, "kept as") {
					t.Fatalf("write field conflict stored a draft: %q", write.Content)
				}
			},
		},
		{
			name: "blank content is refused by write",
			run: func(t *testing.T, root string, toolset map[string]tools.Tool) {
				before := content(t, root)
				result := call(t, toolset["write"], quoteArgs(map[string]any{
					"path":    "code.go",
					"content": "  \n\t \n",
				}))
				if !result.IsError || !strings.Contains(result.Content, "missing content") {
					t.Fatalf("blank write = %q, want E_BAD_SHAPE", result.Content)
				}
				if got := content(t, root); got != before {
					t.Fatalf("content = %q, want the file untouched", got)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			root, _, toolset := editFixture(t, "one\ntwo\nthree\n")
			tt.run(t, root, toolset)
		})
	}
}
