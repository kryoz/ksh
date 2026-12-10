package tui

import (
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/provider"
)

const todoDockFixture = "Remaining items (3):\n" +
	"  - reproduce bug [pending] (Investigate)\n" +
	"  - patch parser [in_progress] (Fix)\n" +
	"Overall: 1/3 done, 2 open.\n" +
	"Investigate:\n" +
	"  - [X] read config\n" +
	"  - [ ] reproduce bug\n" +
	"Fix:\n" +
	"  - [ ] patch parser (in progress)\n"

func TestParseTodoPhases(t *testing.T) {
	t.Parallel()

	phases := parseTodoPhases(todoDockFixture)
	if len(phases) != 2 {
		t.Fatalf("phases = %d, want 2", len(phases))
	}
	if phases[0].name != "Investigate" || len(phases[0].tasks) != 2 {
		t.Fatalf("phases[0] = %+v, want two tasks", phases[0])
	}
	if phases[0].tasks[0].status != todoClosed {
		t.Fatalf("status = %d, want closed", phases[0].tasks[0].status)
	}
	if phases[0].tasks[1].status != todoPending {
		t.Fatalf("status = %d, want pending", phases[0].tasks[1].status)
	}
	if phases[1].tasks[0].status != todoActive {
		t.Fatalf("status = %d, want active", phases[1].tasks[0].status)
	}

	for _, content := range []string{"Todo list is empty.\n", "", "plain output\nno plan here"} {
		if got := parseTodoPhases(content); len(got) != 0 {
			t.Fatalf("parseTodoPhases(%q) = %+v, want none", content, got)
		}
	}
}

func TestTodoDockRows(t *testing.T) {
	t.Parallel()

	phases := parseTodoPhases(todoDockFixture)

	tests := []struct {
		name       string
		phases     []todoPhase
		termHeight int
		want       []string
		notWant    []string
	}{
		{
			name:       "the active stage shows with its open work",
			phases:     phases,
			termHeight: 30,
			want: []string{
				"TODO 1/3",
				"├─ Investigate · 1/2",
				"│  ├─ [x] read config",
				"│  ├─ [ ] reproduce bug",
				"└─ Fix · 0/1",
			},
			notWant: []string{"patch parser", "(in progress)"},
		},
		{
			name: "a short terminal folds the plan into one line",
			// The fixture is built inline: the phases are the same.
			phases:     phases,
			termHeight: 12,
			want:       []string{"TODO 1/3 patch parser"},
		},
		{
			name:       "a finished plan shows nothing",
			phases:     []todoPhase{{name: "A", tasks: []todoTask{{content: "a", status: todoClosed}}}},
			termHeight: 30,
		},
		{
			name:       "an empty plan shows nothing",
			phases:     nil,
			termHeight: 30,
		},
		{
			name: "open work past the cap is counted",
			phases: []todoPhase{{name: "A", tasks: []todoTask{
				{content: "x", status: todoClosed},
				{content: "y", status: todoActive},
				{content: "z1", status: todoPending},
				{content: "z2", status: todoPending},
				{content: "z3", status: todoPending},
				{content: "z4", status: todoPending},
				{content: "z5", status: todoPending},
			}}},
			termHeight: 30,
			want:       []string{"TODO 1/7", "├─ A · 1/7", "│  ├─ [x] x", "│  ├─ [/] y", "│  ├─ [ ] z1", "… 2 more"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			rows := todoDockRows(test.phases, skin{}, 100, test.termHeight)
			got := strings.Join(rows, "\n")
			for _, want := range test.want {
				if !strings.Contains(got, want) {
					t.Fatalf("rows = %q, want them to contain %q", got, want)
				}
			}
			for _, notWant := range test.notWant {
				if strings.Contains(got, notWant) {
					t.Fatalf("rows = %q, want them without %q", got, notWant)
				}
			}
		})
	}
}

// TestTodoDockRowsCapsHeight pins the panel's row budget: a deep plan cannot
// push the transcript out of the terminal.
func TestTodoDockRowsCapsHeight(t *testing.T) {
	t.Parallel()

	phases := make([]todoPhase, 0, 12)
	for i := 0; i < 12; i++ {
		phases = append(phases, todoPhase{name: "S", tasks: []todoTask{
			{content: "t", status: todoActive},
			{content: "u", status: todoPending},
		}})
	}

	rows := todoDockRows(phases, skin{}, 100, 40)
	if len(rows) > todoDockMaxRows {
		t.Fatalf("rows = %d, want at most %d", len(rows), todoDockMaxRows)
	}
}

// TestTodoDockViewHonorsTheToggle covers the model wiring: the panel shows
// while the user wants it and hides on ctrl+o.
func TestTodoDockViewHonorsTheToggle(t *testing.T) {
	t.Parallel()

	model := newModel(nil, "", "", "")
	model.termWidth = 80
	model.termHeight = 30
	model.todo = parseTodoPhases(todoDockFixture)
	if len(model.todoDockView()) == 0 {
		t.Fatal("todoDockView() is empty, want the panel")
	}
	model.todoHidden = true
	if rows := model.todoDockView(); rows != nil {
		t.Fatalf("todoDockView() = %q, want it hidden", rows)
	}
}

// TestHydrateTodo takes the plan from the last todo result of the history.
func TestHydrateTodo(t *testing.T) {
	t.Parallel()

	messages := []provider.Message{
		{Role: provider.RoleUser, Content: "do it"},
		{Role: provider.RoleTool, Name: "bash", Content: "unused"},
		{Role: provider.RoleTool, Name: "todo", Content: todoDockFixture},
	}

	model := newModel(nil, "", "", "")
	model.termWidth = 80
	model.termHeight = 30
	model.hydrateTodo(messages)
	if len(model.todo) != 2 {
		t.Fatalf("todo phases = %d, want 2", len(model.todo))
	}

	model.hydrateTodo(nil)
	if len(model.todo) != 0 {
		t.Fatalf("todo phases = %d, want none without a todo result", len(model.todo))
	}
}
