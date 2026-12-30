package blackhole

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/kryoz/ksh/internal/session"
)

// Modes of what a recall query searches.
const (
	// ModeAll is the whole transcript, tool calls included.
	ModeAll = "all"
	// ModeFile searches the content a write call stored.
	ModeFile = "file"
	// ModeTouched aggregates the files the session touched, by path.
	// ModeTouched aggregates the files the session touched, by path.
	ModeTouched = "touched"
	// ModeSessions searches every session of the current session's family.
	ModeSessions = "sessions"
)

// Bounds of one recall response.
const (
	// pageSize is how many hits one page carries.
	pageSize = 5
	// recentEntries is what a query-less recall lists.
	recentEntries = 25
	// expandFloorChars is the smallest body one expanded entry may get: below it
	// the entry is a header and nothing else.
	expandFloorChars = 2000
	// expandEntryOverhead is the fixed cost of an expanded block beyond its
	// body: the header, the truncation marker, the join. Reserved so the block
	// of one entry stays inside the budget it was given.
	expandEntryOverhead = 200
	// drillPageLines is how many lines one drill-down page shows.
	drillPageLines = 30
)

// Query is one recall request. Text carries the search terms, an entry handle
// like #12, a drill-down like #12:text:30, and the tokens page:N and mode:file.
type Query struct {
	Text string
	Mode string
	Page int
}

// drill is a resolved drill-down request: which entry, which payload, which
// window of lines.
type drill struct {
	index  int
	kind   string
	offset int
	limit  int
	full   bool
}

// ParseQuery splits the tokens a model writes into the query out of the search
// text, so one string carries the whole request.
func ParseQuery(text string, page int) Query {
	query := Query{Mode: ModeAll, Page: page}
	words := make([]string, 0, len(strings.Fields(text)))
	for _, word := range strings.Fields(text) {
		switch {
		case strings.HasPrefix(word, "page:"):
			if n, err := strconv.Atoi(strings.TrimPrefix(word, "page:")); err == nil && n > 0 {
				query.Page = n
			}
		case strings.HasPrefix(word, "mode:"):
			switch mode := strings.TrimPrefix(word, "mode:"); mode {
			case ModeAll, ModeFile, ModeTouched, ModeSessions:
				query.Mode = mode
			default:
				words = append(words, word)
			}
		default:
			words = append(words, word)
		}
	}
	query.Text = strings.Join(words, " ")
	if query.Page < 1 {
		query.Page = 1
	}

	return query
}

// Recall answers one query over the raw session history: the entries a
// compaction folded away stay in the file, so recall reads them and the summary
// is not the only copy of the past.
func (f *Feature) Recall(q Query) (string, error) {
	sess := f.session()
	if sess == nil {
		return "", fmt.Errorf("recalling the session: no session is open")
	}
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Mode == "" {
		q.Mode = ModeAll
	}
	budget := f.cfg.RecallMaxChars
	if ref, ok := parseSessionHandle(q.Text); ok {
		return f.recallByRef(sess, ref, budget)
	}

	// A text search over the whole family goes through every session of the
	// current session's family; drill-downs and entry handles stay on the
	// current session.
	if q.Mode == ModeSessions && q.Text != "" {
		if _, ok := parseDrill(q.Text); !ok {
			if _, ok := parseIndex(q.Text); !ok {
				return f.searchSessions(q, budget)
			}
		}
	}

	// A plain text search goes through the FTS5 index when it is enabled; a
	// drill-down, an entry handle, mode:touched and a query-less recall stay
	// on the in-memory path, and any index failure falls through to it.
	if q.Text != "" && q.Mode != ModeTouched && q.Mode != ModeSessions && f.cfg.IndexEnabled {
		if _, ok := parseDrill(q.Text); !ok {
			if _, ok := parseIndex(q.Text); !ok {
				if hits, ok := f.indexedHits(sess, q); ok {
					return renderSearchResults(hits, q, budget), nil
				}
			}
		}
	}

	history, err := Load(sess)
	if err != nil {
		return "", err
	}
	entries := history.Entries
	if len(entries) == 0 {
		return "The session holds no entries yet.", nil
	}
	if drill, ok := parseDrill(q.Text); ok {
		return f.drill(entries, drill, budget)
	}
	if index, ok := parseIndex(q.Text); ok {
		return f.expand(entries, index, budget)
	}
	if q.Mode == ModeTouched {
		return touchedFiles(entries, q.Page, budget), nil
	}
	if q.Text == "" {
		return f.recent(entries, budget), nil
	}

	return f.search(entries, q, budget), nil
}

// searchSessions searches every main session of the current project database
// and merges the hits, newest session first on ties. A session that cannot be
// opened or read is skipped, so one broken session does not hide the rest.
func (f *Feature) searchSessions(q Query, budget int) (string, error) {
	sess := f.session()
	if sess == nil {
		return "", fmt.Errorf("recalling the session: no session is open")
	}
	summaries, err := session.List(sess.DBPath(), sess.Handle())
	if err != nil {
		return "", err
	}
	var all []hit
	for _, sum := range summaries {
		other, err := session.Open(sum.Path)
		if err != nil {
			continue
		}
		hits := f.searchOne(other, q)
		_ = other.Close()
		label := filepath.Base(sum.Path)
		for i := range hits {
			hits[i].Session = label
		}
		all = append(all, hits...)
	}
	sortHits(all)
	return renderSearchResults(all, q, budget), nil
}

// searchOne answers a text query over one session, through its FTS5 index
// when enabled and the in-memory search otherwise.
func (f *Feature) searchOne(sess *session.Session, q Query) []hit {
	if f.cfg.IndexEnabled {
		if hits, ok := f.indexedHits(sess, q); ok {
			return hits
		}
	}
	history, err := Load(sess)
	if err != nil || len(history.Entries) == 0 {
		return nil
	}
	return searchEntries(history.Entries, q.Text, ModeAll)
}

// parseDrill reads #N:text, #N:path and their paging suffixes. It is anchored at
// the start of the query, so a mention of "#42:auth.go" inside a sentence stays
// a search term and never reads as a drill-down.
func parseDrill(text string) (drill, bool) {
	head, rest, found := strings.Cut(strings.TrimSpace(text), ":")
	if !found {
		return drill{}, false
	}
	index, ok := parseIndex(head)
	if !ok {
		return drill{}, false
	}
	kind, tail, _ := strings.Cut(rest, ":")
	if kind != "text" && kind != "path" && kind != "file" {
		return drill{}, false
	}
	request := drill{index: index, kind: kind, limit: drillPageLines}
	// The first number is the offset and the second the limit, and each is read
	// once: a zero offset is the answer the caller asked for, not a slot left
	// empty for the limit to fill.
	offsetSet := false
	for _, part := range strings.Split(tail, ":") {
		if part == "" {
			continue
		}
		if part == "full" {
			request.full, request.limit = true, 0

			continue
		}
		number, err := strconv.Atoi(part)
		if err != nil || number < 0 {
			return drill{}, false
		}
		if !offsetSet {
			request.offset, offsetSet = number, true

			continue
		}
		if number > 0 {
			request.limit = number
		}
	}

	return request, true
}

// parseIndex reads the entry handle #N.
func parseIndex(text string) (int, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "#") {
		return 0, false
	}
	index, err := strconv.Atoi(strings.TrimPrefix(trimmed, "#"))
	if err != nil || index < 1 {
		return 0, false
	}

	return index, true
}

// sessionHandle is a cross-session handle: "<database>.db#<session id>#<entry
// id>" or the legacy "<session file>.db#<entry id>", optionally with a
// drill-down like #N:text. It is what a memory session_ref names, so a record
// can point at an entry of a previous session.
type sessionHandle struct {
	file    string
	session string
	id      string
	drill   *drill
}

func parseSessionHandle(text string) (sessionHandle, bool) {
	trimmed := strings.TrimSpace(text)
	if !strings.HasPrefix(trimmed, "session:") {
		return sessionHandle{}, false
	}
	rest := strings.TrimPrefix(trimmed, "session:")
	handlePart, drillText, _ := strings.Cut(rest, ":")
	parts := strings.Split(handlePart, "#")
	if len(parts) != 2 && len(parts) != 3 {
		return sessionHandle{}, false
	}
	file := parts[0]
	if file == "" || !strings.HasSuffix(file, ".db") || strings.ContainsAny(file, `/\`) {
		return sessionHandle{}, false
	}
	handle := sessionHandle{file: file}
	if len(parts) == 2 {
		handle.id = parts[1]
	} else {
		handle.session, handle.id = parts[1], parts[2]
		if handle.session == "" || strings.ContainsAny(handle.session, `/\#`) {
			return sessionHandle{}, false
		}
	}
	if handle.id == "" {
		return sessionHandle{}, false
	}
	if drillText != "" {
		d, ok := parseDrill("#1:" + drillText)
		if !ok {
			return sessionHandle{}, false
		}
		handle.drill = &d
	}
	return handle, true
}

func (h sessionHandle) display() string {
	if h.session != "" {
		return h.file + "#" + h.session + "#" + h.id
	}

	return h.file + "#" + h.id
}

func (f *Feature) recallByRef(current *session.Session, ref sessionHandle, budget int) (string, error) {
	base := f.cfg.SessionsDir
	if base == "" {
		base = filepath.Dir(current.DBPath())
	}
	var (
		other *session.Session
		err   error
	)
	if ref.session != "" {
		other, err = session.Open(session.Handle(filepath.Join(base, ref.file), ref.session))
	} else {
		other, err = session.Open(filepath.Join(base, ref.file))
	}
	if err != nil {
		return "", fmt.Errorf("recalling session %s: %w", ref.display(), err)
	}
	defer func() { _ = other.Close() }()
	history, err := Load(other)
	if err != nil {
		return "", err
	}
	for _, entry := range history.Entries {
		if entry.ID == ref.id {
			if ref.drill != nil {
				d := *ref.drill
				d.index = entry.Index
				return f.drill(history.Entries, d, budget)
			}
			return f.expand(history.Entries, entry.Index, budget)
		}
	}
	return "", fmt.Errorf("session %s has no entry %s", ref.display(), ref.id)
}

// byIndex finds the entry a handle names.
func byIndex(entries []Entry, index int) (Entry, bool) {
	for _, entry := range entries {
		if entry.Index == index {
			return entry, true
		}
	}

	return Entry{}, false
}

// expand renders one whole entry, its body clipped to the share of the budget it
// was given. The share has a floor: below it the entry is a header and nothing
// else, so a small budget still returns something a model can read.
func (f *Feature) expand(entries []Entry, index, budget int) (string, error) {
	entry, ok := byIndex(entries, index)
	if !ok {
		return "", fmt.Errorf("no session entry #%d", index)
	}

	body := entry.Text
	if body == "" {
		body = callText(entry)
	}
	alloc := budget - expandEntryOverhead
	if alloc < expandFloorChars {
		alloc = expandFloorChars
	}
	if budget > 0 && len([]rune(body)) > alloc {
		body = clip(body, alloc) + fmt.Sprintf(
			"\n... entry #%d truncated: use #%d:text:full for the body, #%d:path:full for stored file content",
			entry.Index, entry.Index, entry.Index)
	}

	return capBlocks(fmt.Sprintf("Session entry #%d:", entry.Index),
		[]string{entryHeader(entry) + "\n" + body}, nil, budget,
		"page a specific entry with #N:text or #N:path"), nil
}

// drill pages one stored payload of one entry: the message body, or the file
// content a write call carried.
func (f *Feature) drill(entries []Entry, request drill, budget int) (string, error) {
	entry, ok := byIndex(entries, request.index)
	if !ok {
		return "", fmt.Errorf("no session entry #%d", request.index)
	}

	text, source := entry.Text, "body"
	if request.kind != "text" {
		text = writtenContent(entry)
		source = "file content"
		if text == "" {
			return fmt.Sprintf("Entry #%d (%s) stores no file content: only a full-file write carries one.",
				entry.Index, entry.Name), nil
		}
	}

	lines := strings.Split(text, "\n")
	limit := request.limit
	if request.full {
		limit = len(lines)
	}
	// The offset is a line number, the same one the header names back, so the
	// page a model asks for is the page it is shown.
	start := request.offset - 1
	if start < 0 {
		start = 0
	}
	if start > len(lines) {
		start = len(lines)
	}
	end := start + limit
	if request.full || end > len(lines) {
		end = len(lines)
	}
	shown := lines[start:end]

	header := fmt.Sprintf("#%d [%s] (%s, lines %d-%d of %d):",
		entry.Index, entryLabel(entry), source, start+1, end, len(lines))
	body := strings.Join(shown, "\n")
	tail := []string{}
	if end < len(lines) {
		tail = append(tail, fmt.Sprintf("--- use #%d:%s:%d for the next lines ---",
			entry.Index, request.kind, end+1))
	}
	if len(shown) == 0 {
		body = "(no lines at this offset)"
	}

	return capBlocks(header, []string{body}, tail, budget, ""), nil
}

// writtenContent is the file content a write call of the entry stored, the one
// payload a session keeps whole.
func writtenContent(entry Entry) string {
	for _, call := range entry.Calls {
		if call.Name == "write" {
			if content := argString(call.Args, "content"); content != "" {
				return content
			}
		}
	}

	return ""
}

// search runs the query and renders one page of ranked hits.
func (f *Feature) search(entries []Entry, q Query, budget int) string {
	hits := searchEntries(entries, q.Text, q.Mode)
	return renderSearchResults(hits, q, budget)
}

// renderSearchResults pages ranked hits into one response.
func renderSearchResults(hits []hit, q Query, budget int) string {
	if len(hits) == 0 {
		return fmt.Sprintf("No matches for %q in the session history. Try fewer terms, or a regex pattern.", q.Text)
	}

	total := len(hits)
	pages := (total + pageSize - 1) / pageSize
	page := q.Page
	if page > pages {
		page = pages
	}
	start := (page - 1) * pageSize
	shown := hits[start : start+min(pageSize, total-start)]

	header := fmt.Sprintf("%d matches for %q", total, q.Text)
	if pages > 1 {
		header = fmt.Sprintf("Page %d/%d (%d matches) for %q", page, pages, total, q.Text)
	}
	if q.Mode != ModeAll {
		header += " (mode:" + q.Mode + ")"
	}
	header += ":"

	blocks := make([]string, 0, len(shown))
	for _, item := range shown {
		block := entryHeader(item.Entry)
		if item.Session != "" {
			block += " (session: " + item.Session + ")"
		}
		if item.Snippet != "" {
			block += "\n" + item.Snippet
		}
		blocks = append(blocks, block)
	}
	tail := []string{}
	if page < pages {
		tail = append(tail, fmt.Sprintf("--- use page:%d for more results ---", page+1))
	}

	return capBlocks(header, blocks, tail, budget,
		fmt.Sprintf("use page:%d for more results", page+1))
}

// recent lists the newest entries, which is what a query-less recall shows.
func (f *Feature) recent(entries []Entry, budget int) string {
	start := len(entries) - recentEntries
	if start < 0 {
		start = 0
	}
	window := entries[start:]

	blocks := make([]string, 0, len(window))
	for _, entry := range window {
		line := clipLine(entry.Text, goalClip)
		if line == "" {
			line = clipLine(callText(entry), goalClip)
		}
		blocks = append(blocks, entryHeader(entry)+"\n"+line)
	}
	header := fmt.Sprintf("Session history (%d entries, newest last):", len(window))

	return capBlocks(header, blocks, nil, budget, "narrow the query with terms, #N, or mode:touched")
}

// touchedFiles aggregates the paths the session wrote and edited, by path.
func touchedFiles(entries []Entry, page, budget int) string {
	type touch struct {
		path  string
		kinds map[string][]int
	}
	var order []string
	byPath := map[string]*touch{}

	for _, entry := range entries {
		for _, call := range entry.Calls {
			kind, ok := fileKinds[call.Name]
			if !ok || kind == "Read" {
				continue
			}
			path := argString(call.Args, "path")
			if path == "" {
				continue
			}
			item, exists := byPath[path]
			if !exists {
				item = &touch{path: path, kinds: map[string][]int{}}
				byPath[path] = item
				order = append(order, path)
			}
			if len(item.kinds[kind]) < 6 {
				item.kinds[kind] = append(item.kinds[kind], entry.Index)
			}
		}
	}
	if len(order) == 0 {
		return "The session has written or edited no files."
	}

	start := (page - 1) * pageSize
	if start >= len(order) {
		start = (len(order) - 1) / pageSize * pageSize
	}
	end := start + pageSize
	if end > len(order) {
		end = len(order)
	}
	pages := (len(order) + pageSize - 1) / pageSize

	blocks := make([]string, 0, end-start)
	for _, path := range order[start:end] {
		item := byPath[path]
		lines := []string{path}
		for _, kind := range []string{"Created", "Modified"} {
			if indices := item.kinds[kind]; len(indices) > 0 {
				lines = append(lines, fmt.Sprintf("  %s: %s", kind, indexList(indices)))
			}
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	header := fmt.Sprintf("Files touched by the session (%d paths, page %d/%d):", len(order), page, pages)
	tail := []string{}
	if page < pages {
		tail = append(tail, fmt.Sprintf("--- use page:%d for more files ---", page+1))
	}

	return capBlocks(header, blocks, tail, budget, fmt.Sprintf("use page:%d for more files", page+1))
}

// capBlocks glues a header, entry blocks and a footer into one response that
// stays inside budget. Blocks that do not fit are dropped from the tail, and the
// note says how many and how to reach them.
func capBlocks(header string, blocks, tail []string, budget int, continuation string) string {
	join := func(kept int, note string) string {
		parts := make([]string, 0, kept+2)
		parts = append(parts, header)
		parts = append(parts, blocks[:kept]...)
		if note != "" {
			parts = append(parts, note)
		}
		parts = append(parts, tail...)

		return strings.Join(parts, "\n\n")
	}

	if budget <= 0 {
		return join(len(blocks), "")
	}
	if len(blocks) == 0 {
		return clip(join(0, ""), budget)
	}

	kept := len(blocks)
	for kept > 0 {
		note := ""
		if kept < len(blocks) && continuation != "" {
			note = fmt.Sprintf("--- %d of %d entries omitted by the response budget: %s ---",
				len(blocks)-kept, len(blocks), continuation)
		}
		text := join(kept, note)
		if len(text) <= budget {
			return text
		}
		kept--
	}

	return clip(join(0, ""), budget)
}

// entryLabel names an entry the way a block header shows it: the role, plus the
// tool name a tool result carries.
func entryLabel(entry Entry) string {
	if entry.Name == "" || entry.Name == entry.Role {
		return entry.Role
	}

	return entry.Role + " " + entry.Name
}

func entryHeader(entry Entry) string {
	return fmt.Sprintf("#%d [%s]", entry.Index, entryLabel(entry))
}

// callText names the tool calls of an entry that carries no text of its own.
func callText(entry Entry) string {
	parts := make([]string, 0, len(entry.Calls))
	for _, call := range entry.Calls {
		arg := argSummary(call)
		if arg == "" {
			parts = append(parts, call.Name)

			continue
		}
		parts = append(parts, call.Name+" "+arg)
	}

	return strings.Join(parts, "; ")
}
