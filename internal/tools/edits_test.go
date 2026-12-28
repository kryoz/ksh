package tools_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/tools"
)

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

	return root, registry, map[string]tools.Tool{
		"read":             tools.NewRead(root, registry),
		"edit":             tools.NewReplace(root, registry),
		"replace_match":    tools.NewReplaceMatch(root, registry),
		"insert":           tools.NewInsert(root, registry),
		"undo_last_change": tools.NewUndo(root, registry),
		"write":            tools.NewWrite(root, registry),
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
	undone := call(t, toolset["undo_last_change"], `{"path":"code.go"}`)
	if undone.IsError {
		t.Fatalf("undo failed: %s", undone.Content)
	}
	if got := content(t, root); got != "one\ntwo\n" {
		t.Fatalf("after undo content = %q", got)
	}
	_ = latest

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
