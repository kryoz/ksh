package rtk

import (
	"sort"
	"strconv"
	"strings"
	"sync"
)

// totals is what one tool saved: enough to answer "is this worth it" without
// a per-call history in memory.
type totals struct {
	calls    int
	original int
	filtered int
}

// Metrics counts what compaction removed, per tool, for one session.
type Metrics struct {
	mu     sync.Mutex
	byTool map[string]totals
}

// Record adds one compaction. A result that grew is counted, not clamped:
// the banner a stage adds is a real cost.
func (m *Metrics) Record(tool string, original, filtered int) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.byTool == nil {
		m.byTool = map[string]totals{}
	}
	seen := m.byTool[tool]
	seen.calls++
	seen.original += original
	seen.filtered += filtered
	m.byTool[tool] = seen
}

// Reset clears the counters.
func (m *Metrics) Reset() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.byTool = nil
}

// Summary renders the counters as the /rtk stats report.
func (m *Metrics) Summary() string {
	m.mu.Lock()
	byTool := make([]totals, 0, len(m.byTool))
	names := make([]string, 0, len(m.byTool))
	for name, total := range m.byTool {
		names = append(names, name)
		byTool = append(byTool, total)
	}
	m.mu.Unlock()

	if len(names) == 0 {
		return "rtk output compaction metrics: no data yet."
	}
	sort.Strings(names)

	var (
		calls, original, filtered int
		out                       strings.Builder
	)
	out.WriteString("rtk output compaction metrics\n")
	for index := range names {
		total := byTool[index]
		calls += total.calls
		original += total.original
		filtered += total.filtered
	}
	out.WriteString("calls=" + itoa(calls) + ", saved=" +
		groupThousands(saved(original, filtered)) + " chars (" +
		percent(original, filtered) + ")\n")

	m.mu.Lock()
	snapshot := make(map[string]totals, len(m.byTool))
	for name, total := range m.byTool {
		snapshot[name] = total
	}
	m.mu.Unlock()

	for _, name := range names {
		total := snapshot[name]
		out.WriteString("- " + name + ": " + itoa(total.calls) + " calls, saved " +
			groupThousands(saved(total.original, total.filtered)) + " chars (" +
			percent(total.original, total.filtered) + ")\n")
	}

	return strings.TrimRight(out.String(), "\n")
}

func saved(original, filtered int) int {
	if original-filtered < 0 {
		return 0
	}

	return original - filtered
}

func percent(original, filtered int) string {
	if original <= 0 {
		return "0.0%"
	}
	value := float64(saved(original, filtered)) / float64(original) * 100

	return strconv.FormatFloat(value, 'f', 1, 64) + "%"
}

// groupThousands writes 12345 as 12,345, the shape a savings report reads in.
func groupThousands(value int) string {
	digits := itoa(value)
	negative := strings.HasPrefix(digits, "-")
	if negative {
		digits = digits[1:]
	}

	var grouped []string
	for at := len(digits); at > 0; at -= 3 {
		low := at - 3
		if low < 0 {
			low = 0
		}
		grouped = append([]string{digits[low:at]}, grouped...)
	}
	joined := strings.Join(grouped, ",")
	if negative {
		return "-" + joined
	}

	return joined
}
