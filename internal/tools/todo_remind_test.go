package tools

import (
	"strings"
	"testing"
)

func openTodoPhases() []TodoPhase {
	return []TodoPhase{{Name: "Ship", Tasks: []TodoTask{
		{Content: "wire the tail", Status: TodoInProgress},
		{Content: "write tests", Status: TodoPending},
	}}}
}

func closedTodoPhases() []TodoPhase {
	return []TodoPhase{{Name: "Ship", Tasks: []TodoTask{
		{Content: "wire the tail", Status: TodoCompleted},
		{Content: "write tests", Status: TodoAbandoned},
	}}}
}

// remindStep is one finished tool result fed to the reminders.
type remindStep struct {
	tool    string
	mutated bool
}

func mutations(n int) []remindStep {
	steps := make([]remindStep, 0, n)
	for range n {
		steps = append(steps, remindStep{tool: "bash", mutated: true})
	}

	return steps
}

func failures(n int) []remindStep {
	steps := make([]remindStep, 0, n)
	for range n {
		steps = append(steps, remindStep{tool: "bash"})
	}

	return steps
}

func TestTodoRemindersMidRun(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		phases []TodoPhase
		steps  []remindStep
		want   bool
	}{
		{
			name:   "an empty list has nothing to reconcile",
			phases: nil,
			steps:  mutations(todoRemindMutationThreshold),
			want:   false,
		},
		{
			name:   "below the threshold the runway is earned",
			phases: openTodoPhases(),
			steps:  mutations(todoRemindMutationThreshold - 1),
			want:   false,
		},
		{
			name:   "at the threshold the list is stale",
			phases: openTodoPhases(),
			steps:  mutations(todoRemindMutationThreshold),
			want:   true,
		},
		{
			name:   "a todo touch re-arms the runway",
			phases: openTodoPhases(),
			steps: append(append(mutations(todoRemindMutationThreshold-1),
				remindStep{tool: "todo"}),
				mutations(todoRemindMutationThreshold-1)...),
			want: false,
		},
		{
			name:   "a finished list is not open work",
			phases: closedTodoPhases(),
			steps:  mutations(todoRemindMutationThreshold),
			want:   false,
		},
		{
			name:   "a failed command changed nothing",
			phases: openTodoPhases(),
			steps:  failures(todoRemindMutationThreshold * 2),
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := NewTodoStore()
			store.Restore(tc.phases)
			reminders := NewTodoReminders(store)
			for _, step := range tc.steps {
				reminders.Observe(step.tool, step.mutated, "")
			}

			note := reminders.MidRun()
			if got := note != ""; got != tc.want {
				t.Fatalf("MidRun() = %q, want fired = %t", note, tc.want)
			}
			if tc.want && !strings.Contains(note, "2 todo items still open") {
				t.Fatalf("MidRun() = %q, want the open count named", note)
			}
		})
	}
}

func TestTodoRemindersNudgeBudget(t *testing.T) {
	t.Parallel()

	store := NewTodoStore()
	store.Restore(openTodoPhases())
	reminders := NewTodoReminders(store)

	for n := range todoRemindMaxNudges {
		for range todoRemindMutationThreshold {
			reminders.Observe("bash", true, "")
		}
		if note := reminders.MidRun(); note == "" {
			t.Fatalf("nudge %d was silent, want the note", n+1)
		}
	}

	for range todoRemindMutationThreshold {
		reminders.Observe("bash", true, "")
	}
	if note := reminders.MidRun(); note != "" {
		t.Fatalf("MidRun() = %q, want silence after the nudge budget is spent", note)
	}

	// A touch of the list is the progress the budget rations: it re-arms.
	reminders.Observe("todo", false, "")
	for range todoRemindMutationThreshold {
		reminders.Observe("bash", true, "")
	}
	if note := reminders.MidRun(); note == "" {
		t.Fatal("MidRun() was silent after the list was touched, want the note")
	}
}

func TestTodoRemindersCompletion(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		phases []TodoPhase
		final  string
		speak  bool
		want   bool
	}{
		{
			name:   "no open work ends the run",
			phases: closedTodoPhases(),
			final:  "all done",
			want:   false,
		},
		{
			name:   "open work calls the run back",
			phases: openTodoPhases(),
			final:  "all done",
			want:   true,
		},
		{
			name:   "a question to the user is not a stopped run",
			phases: openTodoPhases(),
			final:  "Should I ship this?",
			want:   false,
		},
		{
			name:   "a note awaiting action keeps the silence",
			phases: openTodoPhases(),
			final:  "all done",
			speak:  true,
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store := NewTodoStore()
			store.Restore(tc.phases)
			reminders := NewTodoReminders(store)

			if tc.speak {
				if note := reminders.Completion("an earlier answer"); note == "" {
					t.Fatal("the first Completion() was silent, want the note the guard is measured against")
				}
			}

			note := reminders.Completion(tc.final)
			if got := note != ""; got != tc.want {
				t.Fatalf("Completion() = %q, want fired = %t", note, tc.want)
			}
			if tc.want {
				if !strings.Contains(note, "Ship") || !strings.Contains(note, "write tests") {
					t.Fatalf("Completion() = %q, want the open tasks listed", note)
				}
				if !strings.Contains(note, "Reminder 1/3") {
					t.Fatalf("Completion() = %q, want the reminder counter", note)
				}
			}
		})
	}
}

// TestTodoRemindersCompletionProgress pins the awaiting guard from the other
// side: work that follows a note clears it, and the next note is earned.
func TestTodoRemindersCompletionProgress(t *testing.T) {
	t.Parallel()

	store := NewTodoStore()
	store.Restore(openTodoPhases())
	reminders := NewTodoReminders(store)

	if note := reminders.Completion("answer"); note == "" {
		t.Fatal("Completion() was silent, want the first note")
	}
	reminders.Observe("bash", true, "")

	note := reminders.Completion("answer")
	if note == "" {
		t.Fatal("Completion() was silent after the model worked, want the second note")
	}
	if !strings.Contains(note, "Reminder 2/3") {
		t.Fatalf("Completion() = %q, want the reminder counter of the second note", note)
	}
}

func TestTodoRemindersCompletionBudget(t *testing.T) {
	t.Parallel()

	store := NewTodoStore()
	store.Restore(openTodoPhases())
	reminders := NewTodoReminders(store)

	for n := range todoRemindMaxReminders {
		note := reminders.Completion("answer")
		if note == "" {
			t.Fatalf("reminder %d was silent, want the note", n+1)
		}
		// Each note is answered with work: the awaiting guard must clear.
		reminders.Observe("bash", true, "")
	}

	if note := reminders.Completion("answer"); note != "" {
		t.Fatalf("Completion() = %q, want silence after the budget is spent", note)
	}

	reminders.ResetCycle()
	if note := reminders.Completion("answer"); note == "" {
		t.Fatal("Completion() was silent after the cycle reset, want the note")
	}
}
