package tui

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Budgets of the todo panel: a short terminal folds it into one line, the
// expanded form previews the active stage's open tasks and the titles of the
// stages after it, the way pi docks the plan above the composer. A wide terminal
// moves the same plan into a column beside the transcript, where it is not
// rationed by rows.
const (
	todoCompactTermHeight = 18
	todoDockOpenTasks     = 4
	todoDockStages        = 2
	todoDockMaxRows       = 10
	// todoSidebarMinTermWidth is the terminal width from which the plan gets its
	// own column: below it the column would eat the text the user is reading.
	todoSidebarMinTermWidth = 120
	todoSidebarMinCols      = 32
	todoSidebarMaxCols      = 48
	// todoSidebarEdgeCols is the gap, the rule and the space the column hangs on.
	todoSidebarEdgeCols = 3
)

// The lifecycle states a todo task carries on the panel.
const (
	todoPending = iota
	todoActive
	todoClosed
	todoDropped
)

// todoTask is one task of the plan as the panel shows it.
type todoTask struct {
	content string
	status  int
}

// todoPhase is one named stage of the plan.
type todoPhase struct {
	name  string
	tasks []todoTask
}

// hydrateTodoMsg asks the model to pull the plan out of the conversation: the
// panel hydrates from the last todo result the history carries, so a resumed
// session shows the plan it ended with.
type hydrateTodoMsg struct{}

// todoDockLine is one row of the expanded panel: its tree depth fixes the
// connector, the text arrives already styled.
type todoDockLine struct {
	depth int
	text  string
}

// carriesTodoPlan reports whether a todo result states the list: every settled
// summary carries the progress line, and a call the harness never settled
// (interrupted, aborted) answers with a stub that has none.
func carriesTodoPlan(content string) bool {
	for _, line := range contentLines(content) {
		trimmed := strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(trimmed, "Overall:"),
			trimmed == "Todo list is empty.",
			trimmed == "Todo list cleared.":
			return true
		}
	}

	return false
}

// parseTodoPhases reads the plan out of a todo tool result: phase headings and
// their checklist rows. The summary's remaining-items head and any line the
// format does not define (a save note, an empty state) leave no phase behind,
// and neither does a child report, which starts behind a blank line.
func parseTodoPhases(content string) []todoPhase {
	var phases []todoPhase
	inRemaining := false
	for _, line := range contentLines(content) {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			// A child report follows the plan behind a blank line: the plan
			// ends there, and its headings are not phases.
			break
		}
		switch {
		case strings.HasPrefix(trimmed, "Errors: "):
			// A failed op never reaches the panel: the harness only hands
			// over settled results, and this one changed nothing.
			inRemaining = false
		case strings.HasPrefix(trimmed, "Overall:"):
			inRemaining = false
		case strings.HasPrefix(trimmed, "Remaining items"):
			// The checklist below lists the same tasks.
			inRemaining = true
		case inRemaining:
		default:
			inRemaining = false
			marker, text, tag, ok := parseTodoRow(line)
			if ok {
				if len(phases) == 0 {
					// Checklist rows always follow a heading; without one the
					// content is not a plan the panel can keep.
					continue
				}
				phases[len(phases)-1].tasks = append(phases[len(phases)-1].tasks, todoTask{
					content: text,
					status:  todoRowStatus(marker, tag),
				})

				continue
			}
			if strings.HasSuffix(trimmed, ":") {
				phases = append(phases, todoPhase{name: strings.TrimSuffix(trimmed, ":")})
			}
		}
	}
	return phases
}

// todoRowStatus maps a checklist row's marker and tag onto a panel state.
func todoRowStatus(marker, tag string) int {
	switch {
	case marker == "X":
		return todoClosed
	case tag == todoTagActive:
		return todoActive
	case tag == todoTagDropped:
		return todoDropped
	default:
		return todoPending
	}
}

// todoDockRows renders the panel: the plan header with its progress, the
// active stage with its open tasks, and the titles of the stages after it. A
// terminal too short for the tree folds the plan into one line. An empty plan
// and a finished one show nothing.
func todoDockRows(phases []todoPhase, s skin, width, termHeight int) []string {
	live, closed, total := todoLivePhases(phases)
	if closed == total {
		return nil
	}

	active := firstActiveStage(live)

	if termHeight > 0 && termHeight < todoCompactTermHeight {
		next, has := todoNextTask(live)
		if !has {
			return nil
		}
		line := s.bold(s.accent("TODO")) + " " + s.dim(fmt.Sprintf("%d/%d", closed, total)) + " " + s.accent(next.content)
		return []string{fitLine(line, width)}
	}

	var lines []todoDockLine
	stage := live[active]
	name := s.bold(s.accent(stage.name)) + s.dim(fmt.Sprintf(" · %d/%d", phaseClosed(stage), len(stage.tasks)))
	lines = append(lines, todoDockLine{depth: 0, text: name})

	tasks := stageOpenTasks(stage)
	if lead, ok := stageLastClosed(stage); ok {
		lines = append(lines, todoDockLine{depth: 1, text: todoDockTask(s, lead)})
	}
	hidden := 0
	for i, task := range tasks {
		if i >= todoDockOpenTasks {
			hidden = len(tasks) - todoDockOpenTasks

			break
		}
		lines = append(lines, todoDockLine{depth: 1, text: todoDockTask(s, task)})
	}
	if hidden > 0 {
		lines = append(lines, todoDockLine{depth: 1, text: s.dim(fmt.Sprintf("%s %d more", glyphEllipsis, hidden))})
	}

	following := len(live) - active - 1
	shown := min(following, todoDockStages)
	for i := 1; i <= shown; i++ {
		phase := live[active+i]
		lines = append(lines, todoDockLine{depth: 0, text: s.muted(phase.name) + s.dim(fmt.Sprintf(" · %d/%d", phaseClosed(phase), len(phase.tasks)))})
	}
	if rest := following - shown; rest > 0 {
		lines = append(lines, todoDockLine{depth: 0, text: s.dim(fmt.Sprintf("%s %d more %s", glyphEllipsis, rest, pluralize(rest, "stage")))})
	}

	rows := []string{s.bold(s.accent("TODO")) + " " + s.dim(fmt.Sprintf("%d/%d", closed, total))}
	if extra := len(lines) - (todoDockMaxRows - len(rows)); extra > 0 {
		lines = lines[:len(lines)-extra]
	}

	for i, line := range lines {
		last := i == len(lines)-1
		if line.depth == 0 {
			connector := glyphFork
			if last {
				connector = glyphBranch
			}
			rows = append(rows, fitLine(" "+s.dim(connector+" ")+line.text, width))

			continue
		}
		spine := s.dim(glyphTrack) + "  "
		connector := glyphFork
		if last {
			connector = glyphBranch
			spine = "   "
		}
		rows = append(rows, fitLine(" "+spine+s.dim(connector+" ")+line.text, width))
	}
	return rows
}

// todoLivePhases returns the stages that carry tasks, with the settled and the
// total task counts the header shows.
func todoLivePhases(phases []todoPhase) (live []todoPhase, closed, total int) {
	for _, phase := range phases {
		if len(phase.tasks) == 0 {
			continue
		}
		live = append(live, phase)
		for _, task := range phase.tasks {
			total++
			if task.status == todoClosed || task.status == todoDropped {
				closed++
			}
		}
	}

	return live, closed, total
}

// todoPlanOpen reports whether a plan still has work the panel keeps on screen:
// an empty plan and a finished one have nothing to show.
func todoPlanOpen(phases []todoPhase) bool {
	live, closed, total := todoLivePhases(phases)

	return len(live) > 0 && closed != total
}

// todoDockTask paints one task row: the same markers the tool card uses, so
// the panel and the transcript read as one list.
func todoDockTask(s skin, task todoTask) string {
	marker, text := todoTaskPaint(s, task)

	return marker + " " + text
}

// todoTaskPaint is a task's marker and its text as the panel paints them: the
// dock joins the two into one row, the column wraps the text under the marker.
func todoTaskPaint(s skin, task todoTask) (marker, text string) {
	switch task.status {
	case todoClosed:
		return s.success("[x]"), s.strike(task.content)
	case todoActive:
		return s.accent("[/]"), s.accent(task.content)
	case todoDropped:
		return s.dim("[-]"), s.dim(s.strike(task.content))
	default:
		return s.dim("[ ]"), task.content
	}
}

// todoSidebarWidth is the content width of the plan column over a terminal of
// the given width: a quarter of the screen, bounded so a very wide terminal does
// not get a wall of checkboxes and a narrow one a useless strip.
func todoSidebarWidth(termWidth int) int {
	return min(max(termWidth/4, todoSidebarMinCols), todoSidebarMaxCols)
}

// todoSidebarRows renders the plan as a column: every stage with every task,
// word-wrapped to the column, cut to the rows the column has. The column starts
// at the top of the plan and moves to the stage in progress when the plan is too
// long to reach it; rows hidden at either end are counted, not dropped.
func todoSidebarRows(phases []todoPhase, s skin, width, height int) []string {
	live, closed, total := todoLivePhases(phases)
	if closed == total || height < 3 {
		return nil
	}

	var body []string
	activeRow := 0
	active := firstActiveStage(live)
	for i, phase := range live {
		if i == active {
			activeRow = len(body)
		}
		body = append(body, s.bold(s.accent(phase.name))+s.dim(fmt.Sprintf(" · %d/%d", phaseClosed(phase), len(phase.tasks))))
		for _, task := range phase.tasks {
			body = append(body, todoSidebarTask(s, task, width)...)
		}
	}

	rows := []string{s.bold(s.accent("TODO")) + " " + s.dim(fmt.Sprintf("%d/%d", closed, total))}
	budget := height - 1
	start := 0
	if activeRow > budget-1 {
		// The stage in progress sits below what the column can show: the window
		// moves to it, and the rows it leaves behind are counted.
		start = activeRow
		budget--
	}
	visible := body[start:]
	hidden := len(visible) - budget
	if hidden > 0 {
		hidden++
		visible = visible[:max(budget-1, 0)]
	}
	if start > 0 {
		rows = append(rows, s.dim(fmt.Sprintf("%s +%d above", glyphEllipsis, start)))
	}
	rows = append(rows, visible...)
	if hidden > 0 {
		rows = append(rows, s.dim(fmt.Sprintf("%s +%d more", glyphEllipsis, hidden)))
	}
	for len(rows) < height {
		rows = append(rows, "")
	}

	return rows[:height]
}

// todoSidebarTask paints one task wrapped to the column: the marker holds its
// row, the text flows under it.
func todoSidebarTask(s skin, task todoTask, width int) []string {
	marker, text := todoTaskPaint(s, task)
	indent := "  "
	inner := max(width-ansi.StringWidth(indent+marker+" "), 12)
	lines := strings.Split(ansi.Wordwrap(text, inner, ""), "\n")

	out := make([]string, 0, len(lines))
	out = append(out, indent+marker+" "+lines[0])
	for _, line := range lines[1:] {
		out = append(out, indent+strings.Repeat(" ", ansi.StringWidth(marker)+1)+line)
	}

	return out
}

// todoNextTask is the task the plan is on: the one in progress, else the
// first pending one.
func todoNextTask(phases []todoPhase) (todoTask, bool) {
	var pending todoTask
	for _, phase := range phases {
		for _, task := range phase.tasks {
			if task.status == todoActive {
				return task, true
			}
			if task.status == todoPending && pending.content == "" {
				pending = task
			}
		}
	}
	return pending, pending.content != ""
}

// firstActiveStage is the stage the panel centers on: the one holding the task
// in progress, so the panel and the one-line form name the same work. Without
// an active task it is the first stage with open work, else the last one.
func firstActiveStage(live []todoPhase) int {
	for i, phase := range live {
		if phaseHasStatus(phase, todoActive) {
			return i
		}
	}
	for i, phase := range live {
		if phaseHasOpen(phase) {
			return i
		}
	}

	return len(live) - 1
}

// phaseHasStatus reports whether a stage holds a task in one of the states.
func phaseHasStatus(phase todoPhase, statuses ...int) bool {
	for _, task := range phase.tasks {
		if slices.Contains(statuses, task.status) {
			return true
		}
	}

	return false
}

// phaseHasOpen reports whether the stage still has pending or active work.
func phaseHasOpen(phase todoPhase) bool {
	return phaseHasStatus(phase, todoPending, todoActive)
}

// phaseClosed counts the settled tasks of a stage.
func phaseClosed(phase todoPhase) int {
	count := 0
	for _, task := range phase.tasks {
		if task.status == todoClosed || task.status == todoDropped {
			count++
		}
	}
	return count
}

// stageOpenTasks lists the unsettled tasks of a stage in plan order.
func stageOpenTasks(stage todoPhase) []todoTask {
	var open []todoTask
	for _, task := range stage.tasks {
		if task.status == todoPending || task.status == todoActive {
			open = append(open, task)
		}
	}
	return open
}

// stageLastClosed is the settled task a stage shows as context above its open
// work, so a finished step stays visible while the plan is mid-flight.
func stageLastClosed(stage todoPhase) (todoTask, bool) {
	for i := len(stage.tasks) - 1; i >= 0; i-- {
		status := stage.tasks[i].status
		if status == todoClosed || status == todoDropped {
			return stage.tasks[i], true
		}
	}
	return todoTask{}, false
}
