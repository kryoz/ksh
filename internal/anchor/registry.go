package anchor

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Registry is the session's anchor state: which lines were served, with which
// content, plus one undo slot per file. It is the right to edit: an anchor may
// be used only where it was shown, and only while the line still matches.
type Registry struct {
	mu    sync.Mutex
	files map[string]*state
}

// state is one file as the registry last saw it.
type state struct {
	doc     *Document
	alloc   *Allocation
	served  map[string]string
	cached  string
	modTime time.Time
	size    int64
	mode    os.FileMode
	undo    *undoEntry
}

// undoEntry is the single undo slot of a file.
type undoEntry struct {
	before *Document
	after  string
}

// Result reports one applied edit.
type Result struct {
	Path     string
	Added    int
	Removed  int
	Diff     []string
	Warnings []string
	// Rows are anchored rows of the whole file, served by a write so the model
	// can edit what it just wrote without reading it back first.
	Rows []string
}

// NewRegistry returns an empty registry.
func NewRegistry() *Registry {
	return &Registry{files: make(map[string]*state)}
}

// load reads the file and refreshes its anchors. Anchors are reused only when
// the content is unchanged, so an external edit shifts them and stale handles
// stop resolving, which is the point.
func (r *Registry) load(path string) (*state, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	raw, info, err := ReadText(path)
	if err != nil {
		return nil, err
	}

	current := ContentChecksum(raw)
	existing, found := r.files[path]
	if found && existing.cached == current {
		existing.modTime = info.ModTime()
		existing.size = info.Size()
		return existing, nil
	}

	doc := ParseDocument(raw)
	next := &state{
		doc:     doc,
		alloc:   Allocate(doc.Lines),
		served:  map[string]string{},
		cached:  current,
		modTime: info.ModTime(),
		size:    info.Size(),
		mode:    info.Mode(),
	}
	if found {
		next.served = existing.served
		next.undo = existing.undo
	}
	r.files[path] = next

	return next, nil
}

// Serve marks the inclusive line range as shown and returns its rows.
func (r *Registry) Serve(path string, from, to int) ([]string, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return r.serveLocked(current, from, to), nil
}

// serveLocked marks lines served and renders them.
func (r *Registry) serveLocked(current *state, from, to int) []string {
	lines := current.alloc.Lines()
	if from < 1 {
		from = 1
	}
	if to > len(lines) {
		to = len(lines)
	}

	rows := make([]string, 0, max(to-from+1, 0))
	for line := from; line <= to; line++ {
		anchor := current.alloc.Anchors()[line-1]
		current.served[anchor] = LineChecksum(lines[line-1])
		rows = append(rows, anchor+Sep+lines[line-1])
	}

	return rows
}

// ServeAnchors marks specific anchors served, which is how search hits become
// editable without a separate read.
func (r *Registry) ServeAnchors(path string, anchors []string) error {
	current, err := r.load(path)
	if err != nil {
		return err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	lines := current.alloc.Lines()
	for _, anchor := range anchors {
		line, ok := current.alloc.Resolve(anchor)
		if !ok {
			continue
		}
		current.served[anchor] = LineChecksum(lines[line-1])
	}

	return nil
}

// Lines reports how many lines the file has, loading it if needed.
func (r *Registry) Lines(path string) (int, error) {
	current, err := r.load(path)
	if err != nil {
		return 0, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return len(current.doc.Lines), nil
}

// LineOf resolves a served anchor to its line number, for tools that accept an
// anchor where a number would also do.
func (r *Registry) LineOf(path, reference string) (int, error) {
	current, err := r.load(path)
	if err != nil {
		return 0, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	return r.Resolve(current, reference)
}

// FileView is a loaded file's lines and anchors, with selected lines marked
// served so they can be edited without a separate read.
type FileView struct {
	Lines   []string
	Anchors []string
}

// AnchorAt returns the anchor of a 1-based line, empty when out of range.
func (v *FileView) AnchorAt(line int) string {
	if line < 1 || line > len(v.Anchors) {
		return ""
	}

	return v.Anchors[line-1]
}

// RowAt renders one served row, clipped to the search display limit. The
// anchor covers the whole line, so a clipped line stays editable.
func (v *FileView) RowAt(line int) string {
	anchor := v.AnchorAt(line)
	if anchor == "" {
		return ""
	}

	return anchor + Sep + Clip(v.Lines[line-1], MaxGrepLineBytes)
}

// FileView loads a file, marks the given 1-based lines served, and returns its
// view. Search uses it so that a hit is editable straight away.
func (r *Registry) FileView(path string, lines []int) (*FileView, error) {
	current, err := r.load(path)
	if err != nil {
		return nil, err
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	for _, line := range lines {
		if line < 1 || line > len(current.doc.Lines) {
			continue
		}
		anchor := current.alloc.Anchors()[line-1]
		current.served[anchor] = LineChecksum(current.doc.Lines[line-1])
	}

	return &FileView{Lines: current.doc.Lines, Anchors: current.alloc.Anchors()}, nil
}

// Resolve turns an anchor reference into a line number, refusing anything
// that is not a served-shaped handle.
func (r *Registry) Resolve(current *state, reference string) (int, error) {
	anchor := StripRowPrefix(reference)
	if _, ok := IndexOfAnchor(anchor); !ok {
		return 0, protocolError("E_BAD_REF", "Invalid anchor %q. Use the anchor alone (e.g. \"abcde\") with no line numbers or trailing content; anchors come from a read or grep row and are exactly 5 lowercase letters.", reference)
	}

	line, ok := current.alloc.Resolve(anchor)
	if ok {
		return line, nil
	}

	lines := current.alloc.Lines()
	context := current.alloc.Rows(max(line-2, 1), min(line+2, len(lines)))
	return 0, &StaleError{Anchors: []string{anchor}, Path: "", Context: context}
}

// StripRowPrefix tolerates the ways a model echoes a row back: a bare
// "anchor|", a numbered row, a diff preview row.
func StripRowPrefix(reference string) string {
	trimmed := trimSpace(reference)
	if trimmed == "" {
		return trimmed
	}

	if first := trimmed[0]; first == '"' || first == '\'' {
		if last := trimmed[len(trimmed)-1]; last == first && len(trimmed) >= 2 {
			trimmed = trimSpace(trimmed[1 : len(trimmed)-1])
		}
	}

	if candidate, ok := anchorFromRow(trimmed); ok {
		return candidate
	}

	return trimmed
}

// anchorFromRow extracts the anchor from a row that carries one.
func anchorFromRow(row string) (string, bool) {
	for len(row) > 0 && (row[0] == '+' || row[0] == '-' || isLetter(row[0])) {
		if row[0] == '+' || row[0] == '-' {
			row = row[1:]
			continue
		}
		break
	}

	if len(row) < AnchorLen+len(Sep) {
		return "", false
	}
	candidate := row[:AnchorLen]
	if _, ok := IndexOfAnchor(candidate); !ok {
		return "", false
	}
	if row[AnchorLen:AnchorLen+len(Sep)] != Sep {
		return "", false
	}

	return candidate, true
}

func isLetter(b byte) bool {
	return b >= 'a' && b <= 'z'
}

func trimSpace(s string) string {
	start, end := 0, len(s)
	for start < end && isSpace(s[start]) {
		start++
	}
	for end > start && isSpace(s[end-1]) {
		end--
	}
	return s[start:end]
}

func isSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\v' || b == '\f'
}

// writeAtomic replaces the file, preserving its permission bits, and refuses
// to clobber a file that moved underneath the edit.
func writeAtomic(path string, content string, previous *state) error {
	info, statErr := os.Stat(path)
	if statErr != nil && !os.IsNotExist(statErr) {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Checking %s: %v", path, statErr)}
	}

	mode := os.FileMode(0o644)
	if statErr == nil {
		mode = info.Mode().Perm()
		if previous != nil && (!info.ModTime().Equal(previous.modTime) || info.Size() != previous.size) {
			return &KindError{
				Code:    "E_PATH_CHANGED",
				Message: fmt.Sprintf("Path %s changed after it was read. Nothing was written; read it again and retry.", path),
			}
		}
	}

	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0o755); err != nil {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Creating %s: %v", directory, err)}
	}
	temp, err := os.CreateTemp(directory, ".ksh-tmp-*")
	if err != nil {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Creating a temporary file in %s: %v", directory, err)}
	}

	name := temp.Name()
	defer func() { _ = os.Remove(name) }()

	if _, err := temp.WriteString(content); err != nil {
		_ = temp.Close()
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Writing %s: %v", name, err)}
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Flushing %s: %v", name, err)}
	}
	if err := temp.Close(); err != nil {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Closing %s: %v", name, err)}
	}
	if err := os.Chmod(name, mode); err != nil {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Setting mode on %s: %v", name, err)}
	}
	if err := os.Rename(name, path); err != nil {
		return &KindError{Code: "E_ACCESS", Message: fmt.Sprintf("Replacing %s: %v", path, err)}
	}

	return syncDir(directory)
}

// syncDir flushes the directory entry so a rename survives a crash.
func syncDir(directory string) error {
	handle, err := os.Open(directory)
	if err != nil {
		return nil
	}
	defer func() { _ = handle.Close() }()

	_ = handle.Sync()

	return nil
}
