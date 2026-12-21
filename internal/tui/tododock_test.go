package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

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
			// The task in progress lives in Fix, so Fix is the stage the panel
			// centers on: the same work the one-line form names.
			name:       "the stage of the task in progress shows with its open work",
			phases:     phases,
			termHeight: 30,
			want: []string{
				"TODO 1/3",
				"├─ Fix · 0/1",
				"└─ [/] patch parser",
			},
			notWant: []string{"reproduce bug", "(in progress)"},
		},
		{
			name:       "without a task in progress the first open stage shows",
			phases:     []todoPhase{{name: "A", tasks: []todoTask{{content: "p", status: todoPending}}}, {name: "B", tasks: []todoTask{{content: "q", status: todoPending}}}},
			termHeight: 30,
			want:       []string{"TODO 0/2", "├─ A · 0/1", "│  ├─ [ ] p", "└─ B · 0/1"},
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

	model := newModel(nil, "", "", "", nil)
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

// TestParseTodoPhasesStopsAtTheChildReport pins the boundary of a run result:
// the plan ends at the blank line, and the report headings under it are not
// phases of the plan.
func TestParseTodoPhasesStopsAtTheChildReport(t *testing.T) {
	t.Parallel()

	content := todoDockFixture + "\n" +
		"todoist mode: fresh\n" +
		"model requests: 2, tokens: 30 prompt / 4 completion\n" +
		"\n" +
		"CHANGES\n" +
		"  parser.go: patched the reader\n" +
		"GAPS\n" +
		"  no tests run\n"

	phases := parseTodoPhases(content)
	if len(phases) != 2 {
		t.Fatalf("phases = %d, want the plan of the fixture alone: %+v", len(phases), phases)
	}
	for _, phase := range phases {
		if phase.name == "CHANGES" || phase.name == "GAPS" {
			t.Fatalf("phase %q is a report heading, not a stage of the plan", phase.name)
		}
		for _, task := range phase.tasks {
			if strings.Contains(task.content, "parser.go") {
				t.Fatalf("task %q is a report line, not a task", task.content)
			}
		}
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

	model := newModel(nil, "", "", "", nil)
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

	// A call the harness never settled carries no plan: the panel keeps the
	// last list the model committed instead of going blank.
	model.hydrateTodo([]provider.Message{
		{Role: provider.RoleTool, Name: "todo", Content: todoDockFixture},
		{Role: provider.RoleTool, Name: "todo", Content: "[interrupted: no result was recorded for this call]"},
	})
	if len(model.todo) != 2 {
		t.Fatalf("todo phases = %d, want the plan before the interrupted call", len(model.todo))
	}
}

// todoSidebarFixture is a plan wide enough to exercise the column: a task whose
// text wraps, stages the window has to reach past, and the task in progress in
// the last stage.
const todoSidebarFixture = "Overall: 1/8 done, 7 open.\n" +
	"Design:\n" +
	"  - [X] sketch the layout\n" +
	"  - [ ] write a task whose text is long enough to wrap inside a narrow plan column\n" +
	"Build:\n" +
	"  - [ ] one\n" +
	"  - [ ] two\n" +
	"  - [ ] three\n" +
	"Ship:\n" +
	"  - [ ] four\n" +
	"  - [ ] five\n" +
	"Fix:\n" +
	"  - [ ] patch parser (in progress)\n"

func TestTodoSidebarRowsShowsTheWholePlan(t *testing.T) {
	t.Parallel()

	rows := todoSidebarRows(parseTodoPhases(todoSidebarFixture), skin{}, 40, 30)
	if len(rows) != 30 {
		t.Fatalf("rows = %d, want the column padded to the height", len(rows))
	}

	joined := strings.Join(rows, "\n")
	for _, want := range []string{"TODO 1/8", "Design", "Build", "Ship", "Fix", "sketch the layout", "five", "patch parser"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("column = %q, want %q", joined, want)
		}
	}
	if strings.Contains(joined, "more") || strings.Contains(joined, "above") {
		t.Fatalf("column = %q, want the whole plan with no hidden rows", joined)
	}
}

func TestTodoSidebarRowsClipsToTheHeight(t *testing.T) {
	t.Parallel()

	rows := todoSidebarRows(parseTodoPhases(todoSidebarFixture), skin{}, 40, 6)
	if len(rows) != 6 {
		t.Fatalf("rows = %d, want 6", len(rows))
	}

	joined := strings.Join(rows, "\n")
	// The plan is longer than the column: the stage in progress is what the
	// reader must see, and the rows left behind are counted.
	if !strings.Contains(joined, "patch parser") {
		t.Fatalf("column = %q, want the stage in progress", joined)
	}
	if !strings.Contains(joined, "above") {
		t.Fatalf("column = %q, want the count of the rows above", joined)
	}
}

func TestTodoSidebarRowsWrapsLongTasks(t *testing.T) {
	t.Parallel()

	phases := []todoPhase{{name: "Ship", tasks: []todoTask{
		{content: "carry the plan column to the right edge of a wide terminal", status: todoPending},
	}}}
	rows := todoSidebarRows(phases, skin{}, 20, 8)

	joined := strings.Join(rows, "\n")
	if !strings.Contains(joined, "carry the plan") {
		t.Fatalf("column = %q, want the head of the task", joined)
	}
	if !strings.Contains(joined, "terminal") {
		t.Fatalf("column = %q, want the wrapped tail of the task", joined)
	}
	for _, row := range rows {
		if ansi.StringWidth(row) > 20 {
			t.Fatalf("row = %q, want it inside the column", row)
		}
	}
}

func TestTodoSidebarRowsSilentOnNothingToShow(t *testing.T) {
	t.Parallel()

	finished := []todoPhase{{name: "Ship", tasks: []todoTask{
		{content: "done", status: todoClosed},
	}}}
	if rows := todoSidebarRows(finished, skin{}, 40, 20); rows != nil {
		t.Fatalf("rows = %q, want nothing for a finished plan", rows)
	}
	if rows := todoSidebarRows(parseTodoPhases(todoSidebarFixture), skin{}, 40, 2); rows != nil {
		t.Fatalf("rows = %q, want nothing for a column with no room", rows)
	}
}

func TestTodoSidebarWidth(t *testing.T) {
	t.Parallel()

	tests := []struct {
		termWidth int
		want      int
	}{
		{termWidth: todoSidebarMinTermWidth, want: todoSidebarMinCols},
		{termWidth: 160, want: 40},
		{termWidth: 400, want: todoSidebarMaxCols},
	}

	for _, tc := range tests {
		if got := todoSidebarWidth(tc.termWidth); got != tc.want {
			t.Fatalf("todoSidebarWidth(%d) = %d, want %d", tc.termWidth, got, tc.want)
		}
	}
}

// TestTodoSidebarTakesTheColumnFromTheTranscript pins the layout switch: a wide
// terminal gets the plan beside the text and gives up the sticky panel, a narrow
// one keeps the panel above the composer.
func TestTodoSidebarTakesTheColumnFromTheTranscript(t *testing.T) {
	t.Parallel()

	model := newModel(nil, "", "", "", nil)
	model.todo = parseTodoPhases(todoSidebarFixture)
	model.termHeight = 30

	model.termWidth = 100
	model.layout()
	if model.sidebarCols() != 0 {
		t.Fatalf("sidebarCols() = %d, want no column on a narrow terminal", model.sidebarCols())
	}
	if model.viewport.Width != 100-scrollbarLaneCols {
		t.Fatalf("viewport width = %d, want the whole terminal", model.viewport.Width)
	}
	if len(model.todoDockView()) == 0 {
		t.Fatal("want the sticky panel while the terminal is narrow")
	}

	model.termWidth = 160
	model.layout()
	cols := todoSidebarWidth(160) + todoSidebarEdgeCols
	if model.sidebarCols() != cols {
		t.Fatalf("sidebarCols() = %d, want %d", model.sidebarCols(), cols)
	}
	if model.viewport.Width != 160-scrollbarLaneCols-cols {
		t.Fatalf("viewport width = %d, want the terminal minus the column", model.viewport.Width)
	}
	if rows := model.todoDockView(); len(rows) != 0 {
		t.Fatalf("todoDockView() = %q, want the panel to step aside for the column", rows)
	}
	column := strings.Split(model.sidebarView(), "\n")
	if len(column) != model.viewport.Height {
		t.Fatalf("column rows = %d, want the height of the transcript (%d)", len(column), model.viewport.Height)
	}
	if !strings.Contains(model.View(), "patch parser") {
		t.Fatal("View() has no plan column")
	}

	model.todoHidden = true
	model.layout()
	if model.sidebarCols() != 0 || model.sidebarView() != "" {
		t.Fatal("want the column hidden with the plan")
	}
}
