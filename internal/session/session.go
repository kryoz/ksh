// Package session stores a conversation as an append-only JSONL tree, where
// every entry points at its parent and the current entry selects the branch.
package session

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/provider"
)

// Entry types stored in a session file.
const (
	EntryMessage     = "message"
	EntryModelChange = "model_change"
	EntryCompaction  = "compaction"
	EntrySessionInfo = "session_info"
	EntryCustom      = "entry"
)

// sessionExt is the file extension that marks a session file of a family.
const sessionExt = ".jsonl"

// maxLineBytes bounds one line of a session file. A message carries its
// images base64-encoded, so the bound sits above the protocol record limit
// that caps what a client can put into one message.
const maxLineBytes = 64 << 20

// interruptedResult stands in for a tool call whose result was never
// recorded, which is what a run cut short after the model asked for tools
// leaves behind.
const interruptedResult = "[interrupted: no result was recorded for this call]"

// Entry is one line of a session file.
type Entry struct {
	ID      string          `json:"id"`
	Parent  string          `json:"parent,omitempty"`
	TS      time.Time       `json:"ts"`
	Type    string          `json:"type"`
	Payload json.RawMessage `json:"payload,omitempty"`
}

// Compaction is the payload of EntryCompaction: a summary that stands in for
// messages before Boundary. Older entries stay in the file, per the
// append-only invariant.
type Compaction struct {
	Summary  string `json:"summary"`
	Boundary string `json:"boundary"`
}

// ModelChange is the payload of EntryModelChange.
type ModelChange struct {
	Model string `json:"model"`
}

// Session is an open session file with its in-memory tree index. Every
// method takes mu: the agent loop appends on its own goroutine while the
// transport loop switches models or reads the history on another, and two
// appends racing on current would split the tree.
type Session struct {
	path    string
	entries []*Entry
	byID    map[string]*Entry
	current *Entry
	file    *os.File

	mu sync.Mutex
}

// Open loads the session at path when the file exists and stays unbound when it
// does not: a run that never writes an entry must not leave an empty file
// behind, so the file appears with the first Append. An existing file is opened
// for appending: a second process on the same file then adds lines instead of
// writing over them at an offset it read a moment ago.
func Open(path string) (*Session, error) {
	sess := &Session{
		path:    path,
		byID:    map[string]*Entry{},
		current: nil,
	}
	info, err := os.Stat(path)
	switch {
	case err == nil && info.IsDir():
		return nil, fmt.Errorf("opening session file: %s is a directory", filepath.Base(path))
	case err == nil:
		if err := sess.bind(false); err != nil {
			return nil, err
		}
	case errors.Is(err, os.ErrNotExist):
		// Unbound: the file of this session is written by its first entry.
	default:
		return nil, fmt.Errorf("reading session file: %w", err)
	}

	if err := sess.load(); err != nil {
		_ = sess.Close()

		return nil, err
	}

	return sess, nil
}

// bind opens the backing file for appending. create is set only by the first
// entry of an unbound session, which is the moment the file comes to life.
func (s *Session) bind(create bool) error {
	flags := os.O_RDWR | os.O_APPEND
	if create {
		flags |= os.O_CREATE
	}
	file, err := os.OpenFile(s.path, flags, 0o600)
	if err != nil {
		return fmt.Errorf("opening session file: %w", err)
	}
	s.file = file

	return nil
}

// ensure is the lazy half of Open: an unbound session has no file, so the first
// write makes the directory and the file. It runs under mu, where appends are
// serialized, so one file is opened once.
func (s *Session) ensure() error {
	if s.file != nil {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("creating session directory: %w", err)
	}

	return s.bind(true)
}

// Path returns the file backing this session.
func (s *Session) Path() string {
	return s.path
}

// Latest returns the newest session file of a family: the files in dir whose
// name starts with prefix. Newest means last modified, with the name as the
// tie-break so two files written in the same second resolve the same way on
// every run. found is false when the family is empty.
func Latest(dir, prefix string) (path string, found bool, err error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return "", false, nil
		}

		return "", false, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	type candidate struct {
		path    string
		modTime time.Time
	}
	var newest candidate

	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return "", false, fmt.Errorf("reading session info for %s: %w", name, statErr)
		}
		candidatePath := filepath.Join(dir, name)
		if newest.path == "" || info.ModTime().After(newest.modTime) ||
			(info.ModTime().Equal(newest.modTime) && name > filepath.Base(newest.path)) {
			newest = candidate{path: candidatePath, modTime: info.ModTime()}
		}
	}

	return newest.path, newest.path != "", nil
}

// firstTextRunes caps the title a picker shows for one session.
const firstTextRunes = 70

// Summary is one session file of a family, described for a picker: the client
// shows the list, the path is the handle a later resume_session command uses.
type Summary struct {
	Path       string    `json:"path"`
	Name       string    `json:"name"`
	ModifiedAt time.Time `json:"modified_at"`
	Messages   int       `json:"messages"`
	FirstText  string    `json:"first_text,omitempty"`
	Model      string    `json:"model,omitempty"`
	Active     bool      `json:"active,omitempty"`
}

// List describes every session file of a family, newest first, which is the
// order a picker wants. Reading a file is best effort: a session that cannot
// be parsed is reported with what is known about it, because a broken history
// is still a history the user may want to see and delete.
func List(dir, prefix, activePath string) ([]Summary, error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return nil, nil
		}

		return nil, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	summaries := make([]Summary, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		info, statErr := entry.Info()
		if statErr != nil {
			return nil, fmt.Errorf("reading session info for %s: %w", name, statErr)
		}

		path := filepath.Join(dir, name)
		summary := Summary{Path: path, Name: name, ModifiedAt: info.ModTime()}
		if opened, openErr := Open(path); openErr == nil {
			summary.Messages, summary.FirstText, summary.Model = describe(opened)
			_ = opened.Close()
		}
		summary.Active = sameFile(path, activePath)
		summaries = append(summaries, summary)
	}

	sort.Slice(summaries, func(i, j int) bool {
		if !summaries[i].ModifiedAt.Equal(summaries[j].ModifiedAt) {
			return summaries[i].ModifiedAt.After(summaries[j].ModifiedAt)
		}

		return summaries[i].Name > summaries[j].Name
	})

	return summaries, nil
}

// describe reports what a picker shows about one session: how many messages it
// holds, the first user line as its title, and the model it last used.
func describe(s *Session) (messages int, firstText, model string) {
	for _, msg := range s.Messages() {
		if msg.Role == provider.RoleUser {
			messages++
			if firstText == "" {
				firstText = oneLine(msg.Content, firstTextRunes)
			}
		}
	}

	return messages, firstText, s.Model()
}

// oneLine flattens text to a single line of at most limit runes.
func oneLine(text string, limit int) string {
	flattened := strings.Join(strings.Fields(strings.ReplaceAll(text, "\n", " ")), " ")
	runes := []rune(flattened)
	if len(runes) > limit {
		return string(runes[:limit]) + "..."
	}

	return flattened
}

// sameFile compares two paths as the same file, tolerating an empty side.
func sameFile(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	absA, errA := filepath.Abs(a)
	absB, errB := filepath.Abs(b)

	return errA == nil && errB == nil && absA == absB
}

// FamilyPath resolves a path a client named into one file of the project's
// session family, refusing anything outside it: the path arrives from a client,
// and the agent must not be steered into an arbitrary file of the session
// directory.
func FamilyPath(dir, prefix, path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolving session path: %w", err)
	}
	if filepath.Dir(abs) != dir || !strings.HasPrefix(filepath.Base(abs), prefix) || !strings.HasSuffix(abs, sessionExt) {
		return "", fmt.Errorf("session %s does not belong to the family %s", filepath.Base(abs), prefix)
	}

	return abs, nil
}

// Delete removes one session file of a family, named by path. The open session
// is refused: its file is held by the running agent, and an unlinked file keeps
// taking writes a reader will never see.
func Delete(dir, prefix, path, activePath string) (string, error) {
	abs, err := FamilyPath(dir, prefix, path)
	if err != nil {
		return "", err
	}
	if sameFile(abs, activePath) {
		return "", fmt.Errorf("session %s is the open session: open another one before deleting it",
			filepath.Base(abs))
	}
	if err := os.Remove(abs); err != nil {
		return "", fmt.Errorf("deleting session %s: %w", filepath.Base(abs), err)
	}

	return abs, nil
}

// DeleteAll removes every session file of a family except the open one, and
// reports how many files went.
func DeleteAll(dir, prefix, activePath string) (int, error) {
	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		if os.IsNotExist(readErr) {
			return 0, nil
		}

		return 0, fmt.Errorf("listing sessions in %s: %w", dir, readErr)
	}

	removed := 0
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, sessionExt) {
			continue
		}
		path := filepath.Join(dir, name)
		if sameFile(path, activePath) {
			continue
		}
		if err := os.Remove(path); err != nil {
			return removed, fmt.Errorf("deleting session %s: %w", name, err)
		}
		removed++
	}

	return removed, nil
}

// Close flushes and closes the backing file. A session that was never written
// to has no file, and closing one is a no-op.
func (s *Session) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.file == nil {
		return nil
	}
	if err := s.file.Close(); err != nil {
		return fmt.Errorf("closing session file: %w", err)
	}

	return nil
}

// Current returns the deepest entry of the active branch, or nil when empty.
func (s *Session) Current() *Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.current
}

// Append writes one entry as a child of the current entry and makes it current.
func (s *Session) Append(typ string, payload any) (*Entry, error) {
	raw, err := encodePayload(payload)
	if err != nil {
		return nil, err
	}
	entry := &Entry{
		ID:      newID(),
		TS:      time.Now().UTC(),
		Type:    typ,
		Payload: raw,
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.ensure(); err != nil {
		return nil, err
	}

	if s.current != nil {
		entry.Parent = s.current.ID
	}
	line, err := json.Marshal(entry)
	if err != nil {
		return nil, fmt.Errorf("encoding session entry: %w", err)
	}
	line = append(line, '\n')
	if _, err := s.file.Write(line); err != nil {
		return nil, fmt.Errorf("writing session entry: %w", err)
	}
	if err := s.file.Sync(); err != nil {
		return nil, fmt.Errorf("syncing session file: %w", err)
	}

	s.index(entry)
	return entry, nil
}

// AppendMessage stores one conversation message.
func (s *Session) AppendMessage(msg provider.Message) (*Entry, error) {
	return s.Append(EntryMessage, msg)
}

// Branch returns the active branch from root to current, oldest first.
func (s *Session) Branch() []*Entry {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.branch()
}

// branch is Branch without the lock, for the methods that already hold it.
func (s *Session) branch() []*Entry {
	var reversed []*Entry
	for node := s.current; node != nil; {
		reversed = append(reversed, node)
		node = s.byID[node.Parent]
	}
	branch := make([]*Entry, 0, len(reversed))
	for i := len(reversed) - 1; i >= 0; i-- {
		branch = append(branch, reversed[i])
	}
	return branch
}

// Messages returns the model-visible conversation of the active branch. A
// compaction entry truncates history: its summary is returned in place of
// everything before its boundary.
// Every message carries the time its entry was written, which is what a client
// names a message by; a stand-in result of a cut short run carries none.
func (s *Session) Messages() []provider.Message {
	s.mu.Lock()
	defer s.mu.Unlock()

	branch := s.branch()

	start := 0
	var summary provider.Message
	for _, entry := range branch {
		if entry.Type != EntryCompaction {
			continue
		}
		var compaction Compaction
		if err := json.Unmarshal(entry.Payload, &compaction); err != nil {
			continue
		}
		boundary, found := indexOfEntry(branch, compaction.Boundary)
		if !found {
			continue
		}
		start = boundary
		summary = provider.Message{Role: provider.RoleUser, Content: compaction.Summary}
		summary.TS = &entry.TS
	}

	messages := make([]provider.Message, 0, len(branch))
	if start > 0 {
		messages = append(messages, summary)
	}
	for _, entry := range branch[start:] {
		if entry.Type != EntryMessage {
			continue
		}
		var msg provider.Message
		if err := json.Unmarshal(entry.Payload, &msg); err != nil {
			continue
		}
		msg.TS = &entry.TS
		messages = append(messages, msg)
	}
	return completeToolCalls(messages)
}

// Model returns the most recent model id on the active branch.
func (s *Session) Model() string {
	s.mu.Lock()
	defer s.mu.Unlock()

	model := ""
	for _, entry := range s.branch() {
		if entry.Type != EntryModelChange {
			continue
		}
		var change ModelChange
		if err := json.Unmarshal(entry.Payload, &change); err == nil && change.Model != "" {
			model = change.Model
		}
	}
	return model
}

// Navigate moves the active branch to the given entry and returns it.
func (s *Session) Navigate(id string) (*Entry, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entry, ok := s.byID[id]
	if !ok {
		return nil, fmt.Errorf("session entry %q not found", id)
	}
	s.current = entry
	return entry, nil
}

// load indexes every line of the file. A crash between a write and its sync
// can leave a torn line at the very end; it is cut off, because a session
// that cannot be opened loses everything before that line as well. A final
// line that is complete but lacks its terminator is kept and terminated, so
// the next append does not glue itself onto it.
func (s *Session) load() error {
	if s.file == nil {
		return nil // unbound: there is no file to index yet
	}
	file, err := os.Open(s.path)
	if err != nil {
		return fmt.Errorf("reading session file: %w", err)
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineBytes)
	scanner.Split(splitLines)
	line := 0
	var offset int64
	for scanner.Scan() {
		raw := scanner.Bytes()
		line++
		offset += int64(len(raw))
		if len(bytes.TrimSpace(raw)) == 0 {
			continue
		}

		var entry Entry
		if err := json.Unmarshal(raw, &entry); err != nil || entry.ID == "" {
			if !bytes.HasSuffix(raw, []byte("\n")) {
				return s.cutTail(offset - int64(len(raw)))
			}
			if err != nil {
				return fmt.Errorf("parsing session file line %d: %w", line, err)
			}
			return fmt.Errorf("parsing session file line %d: entry has no id", line)
		}
		s.index(&entry)
		if !bytes.HasSuffix(raw, []byte("\n")) {
			if _, err := s.file.WriteString("\n"); err != nil {
				return fmt.Errorf("terminating session file: %w", err)
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading session file: %w", err)
	}
	return nil
}

// cutTail removes the torn last line, so the next append starts on a fresh
// line instead of extending the fragment.
func (s *Session) cutTail(offset int64) error {
	if err := s.file.Truncate(offset); err != nil {
		return fmt.Errorf("cutting the torn tail of session file: %w", err)
	}
	if err := s.file.Sync(); err != nil {
		return fmt.Errorf("syncing session file: %w", err)
	}
	return nil
}

func (s *Session) index(entry *Entry) {
	s.entries = append(s.entries, entry)
	s.byID[entry.ID] = entry
	s.current = entry
}

// indexOfEntry returns the position of id within branch.
func indexOfEntry(branch []*Entry, id string) (int, bool) {
	for i, entry := range branch {
		if entry.ID == id {
			return i, true
		}
	}
	return 0, false
}

// completeToolCalls makes the history one an endpoint accepts: every tool
// call is answered and no tool result is orphaned. A run cut short after
// the model asked for tools leaves calls without results, and an endpoint
// rejects the whole request for them. The file is not touched: the repair
// is on the model-visible copy only.
func completeToolCalls(messages []provider.Message) []provider.Message {
	out := make([]provider.Message, 0, len(messages))
	for i := 0; i < len(messages); i++ {
		msg := messages[i]
		if len(msg.ToolCalls) == 0 {
			if msg.Role != provider.RoleTool {
				out = append(out, msg)
			}
			continue
		}

		wanted := make(map[string]bool, len(msg.ToolCalls))
		for _, call := range msg.ToolCalls {
			wanted[call.ID] = true
		}
		answered := make(map[string]bool, len(msg.ToolCalls))
		var results []provider.Message
		j := i + 1
		for ; j < len(messages) && messages[j].Role == provider.RoleTool; j++ {
			id := messages[j].ToolCallID
			if !wanted[id] || answered[id] {
				continue
			}
			answered[id] = true
			results = append(results, messages[j])
		}

		out = append(out, msg)
		out = append(out, results...)
		for _, call := range msg.ToolCalls {
			if !answered[call.ID] {
				out = append(out, provider.Message{
					Role:       provider.RoleTool,
					ToolCallID: call.ID,
					Name:       call.Name,
					Content:    interruptedResult,
				})
			}
		}
		i = j - 1
	}
	return out
}

// splitLines yields lines with their terminator, so the byte offset of
// every line is exact and a final line without one is recognizable.
func splitLines(data []byte, atEOF bool) (int, []byte, error) {
	if atEOF && len(data) > 0 {
		return len(data), data, nil
	}
	if i := bytes.IndexByte(data, '\n'); i >= 0 {
		return i + 1, data[:i+1], nil
	}
	return 0, nil, nil
}

func encodePayload(payload any) (json.RawMessage, error) {
	if payload == nil {
		return nil, nil
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encoding session payload: %w", err)
	}
	return raw, nil
}

// newID returns a sortable, collision-resistant entry identifier.
func newID() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%d", time.Now().UnixNano())
	}
	return fmt.Sprintf("%d-%s", time.Now().UnixNano(), hex.EncodeToString(buf[:]))
}
