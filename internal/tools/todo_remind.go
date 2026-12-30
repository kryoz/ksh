package tools

import (
	"fmt"
	"strings"
)

// Reminder ceilings. A model that keeps working pays one note per dozen
// mutating results, and a run that stops with open work is called back at most
// three times per prompt.
const (
	todoRemindMutationThreshold = 12
	todoRemindMaxNudges         = 2
	todoRemindMaxReminders      = 3
)

// TodoReminders watches the todo list from the outside and speaks when the
// model leaves it behind: it counts the mutating tool results that passed since
// the list was last touched, and it lists the open tasks of a run that stopped
// early. The notes go into the request tail, never into the cached prefix, and
// the model sees each one once: nothing here is persisted.
type TodoReminders struct {
	store *TodoStore

	mutations int
	nudges    int
	reminders int
	awaiting  bool
}

// NewTodoReminders returns the reminder voice over the given todo store.
func NewTodoReminders(store *TodoStore) *TodoReminders {
	return &TodoReminders{store: store}
}

// ResetCycle starts a prompt's reminder budget from zero.
func (r *TodoReminders) ResetCycle() {
	r.mutations = 0
	r.nudges = 0
	r.reminders = 0
	r.awaiting = false
}

// Observe records one finished tool result. A todo call is the touch the
// counters ration: it re-arms both the mutation runway and the nudge budget.
func (r *TodoReminders) Observe(name string, mutated bool, _ string) {
	if name == "todo" {
		r.mutations = 0
		r.nudges = 0
	} else if mutated {
		r.mutations++
	}
	r.awaiting = false
}

// MidRun returns the reconciliation note for the next request, "" when nothing
// is due: an empty list has nothing to reconcile, a model that keeps its list
// current has earned the runway, and a spent nudge budget stays silent.
func (r *TodoReminders) MidRun() string {
	open := r.openTasks()
	count := countTasks(open)
	if count == 0 || r.mutations < todoRemindMutationThreshold || r.nudges >= todoRemindMaxNudges {
		return ""
	}
	r.mutations = 0
	r.nudges++

	return "<system-reminder>\n" +
		fmt.Sprintf("%d todo item%s still open, and %d tool results passed since your last todo update. ",
			count, plural(count), todoRemindMutationThreshold) +
		"Mark a finished task done now so progress stays visible; if the list no longer matches the work, " +
		"init it again. Otherwise keep working.\n" +
		"</system-reminder>"
}

// Completion returns the note that continues a run which stopped with open
// work, "" when the run should end. A final answer that asks the user something
// is not a stopped run: the model is waiting, and calling it back makes it
// answer its own question. A note already awaiting action keeps the silence for
// the same reason.
func (r *TodoReminders) Completion(final string) string {
	open := r.openTasks()
	count := countTasks(open)
	if count == 0 {
		r.reminders = 0

		return ""
	}
	if r.reminders >= todoRemindMaxReminders || r.awaiting || asksUser(final) {
		return ""
	}
	r.reminders++
	r.awaiting = true

	var b strings.Builder
	b.WriteString("<system-reminder>\n")
	fmt.Fprintf(&b, "You stopped with %d open todo item%s:\n", count, plural(count))
	for _, phase := range open {
		fmt.Fprintf(&b, "- %s\n", phase.Name)
		for _, task := range phase.Tasks {
			fmt.Fprintf(&b, "  - %s\n", task.Content)
		}
	}
	fmt.Fprintf(&b, "\nContinue the work, or mark each item done if it is finished. (Reminder %d/%d)\n",
		r.reminders, todoRemindMaxReminders)
	b.WriteString("</system-reminder>")

	return b.String()
}

// countTasks totals the tasks of the given phases: the notes count tasks, not
// the phases that hold them.
func countTasks(phases []TodoPhase) int {
	n := 0
	for _, phase := range phases {
		n += len(phase.Tasks)
	}

	return n
}

// openTasks returns the phases that still hold pending or in-progress tasks.
func (r *TodoReminders) openTasks() []TodoPhase {
	var open []TodoPhase
	for _, phase := range r.store.Snapshot() {
		kept := TodoPhase{Name: phase.Name}
		for _, task := range phase.Tasks {
			if task.Status == TodoPending || task.Status == TodoInProgress {
				kept.Tasks = append(kept.Tasks, task)
			}
		}
		if len(kept.Tasks) > 0 {
			open = append(open, kept)
		}
	}

	return open
}

// asksUser reports whether a final answer ends on a question.
func asksUser(text string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(text), " \t\"'`*)]>")
	if trimmed == "" {
		return false
	}
	runes := []rune(trimmed)

	last := runes[len(runes)-1]

	return last == '?'
}

// plural returns the English plural "s" of a count.
func plural(n int) string {
	if n == 1 {
		return ""
	}

	return "s"
}
