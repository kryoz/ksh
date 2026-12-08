// Package session stores a conversation as an append-only JSONL tree, where
// every entry points at its parent and the current entry selects the branch.
package session

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// Session is an open session file with its in-memory tree index.
type Session struct {
	path    string
	entries []*Entry
	byID    map[string]*Entry
	current *Entry
	file    *os.File
}

// Open loads the session at path, creating the file when it is absent.
func Open(path string) (*Session, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("creating session directory: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("opening session file: %w", err)
	}

	sess := &Session{
		path:    path,
		byID:    map[string]*Entry{},
		current: nil,
		file:    file,
	}
	if err := sess.load(); err != nil {
		_ = file.Close()
		return nil, err
	}
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("seeking session file: %w", err)
	}
	return sess, nil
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

// Close flushes and closes the backing file.
func (s *Session) Close() error {
	if err := s.file.Close(); err != nil {
		return fmt.Errorf("closing session file: %w", err)
	}
	return nil
}

// Current returns the deepest entry of the active branch, or nil when empty.
func (s *Session) Current() *Entry {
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
func (s *Session) Messages() []provider.Message {
	branch := s.Branch()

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
		messages = append(messages, msg)
	}
	return messages
}

// Model returns the most recent model id on the active branch.
func (s *Session) Model() string {
	model := ""
	for _, entry := range s.Branch() {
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
	entry, ok := s.byID[id]
	if !ok {
		return nil, fmt.Errorf("session entry %q not found", id)
	}
	s.current = entry
	return entry, nil
}

func (s *Session) load() error {
	file, err := os.Open(s.path)
	if err != nil {
		return fmt.Errorf("reading session file: %w", err)
	}
	defer func() { _ = file.Close() }()

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 64*1024), 32<<20)
	line := 0
	for scanner.Scan() {
		line++
		trimmed := scanner.Bytes()
		if len(trimmed) == 0 {
			continue
		}
		var entry Entry
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return fmt.Errorf("parsing session file line %d: %w", line, err)
		}
		if entry.ID == "" {
			return fmt.Errorf("parsing session file line %d: entry has no id", line)
		}
		s.index(&entry)
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("reading session file: %w", err)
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
