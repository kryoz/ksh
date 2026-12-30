package anchor

import "fmt"

// Allocation is the per-file anchor assignment: anchors are unique inside a
// file, and uniqueness is order-dependent, so the same line at a different
// position can get a different anchor after a collision.
type Allocation struct {
	lines   []string
	anchors []string
	index   map[string]int // anchor -> first line with that anchor (1-based)
}

// Allocate assigns an anchor to every line of a file.
func Allocate(lines []string) *Allocation {
	used := make(map[int]struct{}, len(lines)*2)
	anchors := make([]string, len(lines))
	index := make(map[string]int, len(lines))
	hint := 0

	for position, line := range lines {
		base := int(Hash32([]byte(HashSource(line)), 0) >> baseIdxShift)
		indexChosen := base
		if _, taken := used[base]; taken {
			indexChosen = nextFree(used, hint)
		}
		used[indexChosen] = struct{}{}
		hint = indexChosen + probeStride

		anchor := AnchorAt(indexChosen)
		anchors[position] = anchor
		if _, seen := index[anchor]; !seen {
			index[anchor] = position + 1
		}
	}

	return &Allocation{lines: lines, anchors: anchors, index: index}
}

// nextFree probes the anchor space with a fixed stride from start until it
// finds an index this file has not used. The stride is coprime with Space, so
// a full sweep covers the space; a file that large is rejected first.
func nextFree(used map[int]struct{}, start int) int {
	index := start % Space
	for range Space {
		if _, taken := used[index]; !taken {
			return index
		}
		index += probeStride
		if index >= Space {
			index -= Space
		}
	}
	return -1
}

// Anchors returns the per-line anchors. The slice is shared: do not modify.
func (a *Allocation) Anchors() []string {
	return a.anchors
}

// Lines returns the file lines the allocation was built from.
func (a *Allocation) Lines() []string {
	return a.lines
}

// Resolve maps an anchor to its 1-based line number.
func (a *Allocation) Resolve(anchor string) (int, bool) {
	line, ok := a.index[anchor]
	return line, ok
}

// Row renders one served row: the line number, the number separator, the
// anchor, the separator, the content.
func (a *Allocation) Row(line int) string {
	if line < 1 || line > len(a.anchors) {
		return ""
	}
	return a.anchors[line-1] + Sep + a.lines[line-1]
}

// Rows renders a line range as served rows, 1-based and inclusive.
func (a *Allocation) Rows(from, to int) []string {
	if from < 1 {
		from = 1
	}
	if to > len(a.anchors) {
		to = len(a.anchors)
	}
	rows := make([]string, 0, max(to-from+1, 0))
	for line := from; line <= to; line++ {
		rows = append(rows, a.Row(line))
	}
	return rows
}

// StaleError reports anchors that no longer resolve, which is the protocol's
// only answer to a changed file: refuse, show fresh rows, never guess.
type StaleError struct {
	Anchors []string
	Path    string
	// Served reports that the anchor was shown earlier, so the refusal may
	// carry its relocated row; a never-served anchor has nothing to show.
	Served  bool
	Context []string
}

func (e *StaleError) Error() string {
	quoted := make([]string, len(e.Anchors))
	for i, anchor := range e.Anchors {
		quoted[i] = fmt.Sprintf("%q", anchor)
	}

	location := ""
	if e.Path != "" {
		location = " in " + e.Path
	}

	plural := "s"
	if len(e.Anchors) == 1 {
		plural = ""
	}

	target := "read()"
	if e.Path != "" {
		target = "read() on " + e.Path
	}

	head := fmt.Sprintf("[E_STALE_ANCHOR] %d stale anchor%s%s: %s.",
		len(e.Anchors), plural, location, joinComma(quoted))

	switch {
	case len(e.Context) > 0:
		return head + " The file changed since read. The served content still matches the rows below; retry with the fresh anchor of the right row without a read.\n\n" + joinNewlines(e.Context)
	case e.Served:
		return head + " The file changed since read. Call " + target + " for fresh anchors."
	default:
		return head + " The anchor was never served to this session; anchors come from read, grep and edit rows only. Call " + target + " for fresh anchors."
	}
}

func joinComma(items []string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += ", "
		}
		out += item
	}
	return out
}

func joinNewlines(items []string) string {
	out := ""
	for i, item := range items {
		if i > 0 {
			out += "\n"
		}
		out += item
	}
	return out
}
