package tools_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"sync"
	"testing"

	"github.com/kryoz/ksh/internal/tools"
)

func todoSeed(tasks ...tools.TodoTask) []tools.TodoPhase {
	return []tools.TodoPhase{{Name: "Tasks", Tasks: tasks}}
}

func TestTodoOps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		seed        []tools.TodoPhase
		args        string
		wantErr     string
		wantContent string
		want        []tools.TodoPhase
	}{
		{
			name:        "flat init makes one default phase with the first task in progress",
			args:        `{"op":"init","items":["a","b"]}`,
			wantContent: "Overall: 0/2 done, 2 open.",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
		},
		{
			name: "phased init keeps phase and task order",
			args: `{"op":"init","list":[` +
				`{"phase":"Investigate","items":["read config","reproduce"]},{"phase":"Fix","items":["patch parser"]}]}`,
			wantContent: "Remaining items (3):",
			want: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{
					{Content: "read config", Status: tools.TodoInProgress},
					{Content: "reproduce", Status: tools.TodoPending},
				}},
				{Name: "Fix", Tasks: []tools.TodoTask{
					{Content: "patch parser", Status: tools.TodoPending},
				}},
			},
		},
		{
			name: "init replaces an existing list",
			seed: todoSeed(tools.TodoTask{Content: "old", Status: tools.TodoCompleted}),
			args: `{"op":"init","items":["new"]}`,
			want: todoSeed(tools.TodoTask{Content: "new", Status: tools.TodoInProgress}),
		},
		{
			name:    "init rejects duplicate tasks",
			args:    `{"op":"init","items":["a","a"]}`,
			wantErr: "duplicate task",
		},
		{
			name:    "init rejects duplicate phases",
			args:    `{"op":"init","list":[{"phase":"A","items":["x"]},{"phase":"A","items":["y"]}]}`,
			wantErr: "duplicate phase",
		},
		{
			name:    "init without a list names the shape",
			args:    `{"op":"init"}`,
			wantErr: "missing list for init",
		},
		{
			name: "a missing op over a list means init",
			args: `{"list":[{"phase":"A","items":["x"]}]}`,
			want: []tools.TodoPhase{{Name: "A", Tasks: []tools.TodoTask{
				{Content: "x", Status: tools.TodoInProgress},
			}}},
		},
		{
			name: "a missing op over bare items on an empty list means init",
			args: `{"items":["x"]}`,
			want: todoSeed(tools.TodoTask{Content: "x", Status: tools.TodoInProgress}),
		},
		{
			name:    "an unknown op is an error",
			args:    `{"op":"fly","task":"a"}`,
			wantErr: "unknown todo op",
		},
		{
			name:    "an ambiguous payload without op is an error",
			args:    `{"task":"a"}`,
			wantErr: "missing op",
		},
		{
			name: "start demotes the previous active task",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args: `{"op":"start","task":"b"}`,
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoPending},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
		},
		{
			name: "start takes a single task",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoPending},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:    `{"op":"start","task":["a","b"]}`,
			wantErr: "start takes a single task",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoPending},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
		},
		{
			name: "an index-like target gets the exact-text hint",
			seed: todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args: `{"op":"start","task":"1"}`,
			wantErr: "Tasks are referenced by their exact text, not by an index or an id (task-1). " +
				"Open tasks: \"a\"",
		},
		{
			name: "done completes the task and advances the pointer",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:        `{"op":"done","task":"a"}`,
			wantContent: "Overall: 1/2 done, 1 open.",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoCompleted},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
		},
		{
			name: "done by items completes several tasks",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:        `{"op":"done","items":["a","b"]}`,
			wantContent: "Remaining items: none.",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoCompleted},
				tools.TodoTask{Content: "b", Status: tools.TodoCompleted},
			),
		},
		{
			name: "done by phase completes the whole phase",
			seed: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{
					{Content: "a", Status: tools.TodoInProgress},
					{Content: "b", Status: tools.TodoPending},
				}},
				{Name: "Fix", Tasks: []tools.TodoTask{
					{Content: "c", Status: tools.TodoPending},
				}},
			},
			args: `{"op":"done","phase":"Investigate"}`,
			want: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{
					{Content: "a", Status: tools.TodoCompleted},
					{Content: "b", Status: tools.TodoCompleted},
				}},
				{Name: "Fix", Tasks: []tools.TodoTask{
					{Content: "c", Status: tools.TodoInProgress},
				}},
			},
		},
		{
			name:    "done without targets is an error",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"done"}`,
			wantErr: "done and drop need a task, items or a phase",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
		},
		{
			name:    "a failed op leaves the list untouched",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args:    `{"op":"done","task":"missing"}`,
			wantErr: "task \"missing\" not found",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
		},
		{
			name: "drop abandons the task",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:        `{"op":"drop","task":"a"}`,
			wantContent: "(dropped)",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoAbandoned},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
		},
		{
			name: "rm removes the task",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args: `{"op":"rm","task":"a"}`,
			want: todoSeed(tools.TodoTask{Content: "b", Status: tools.TodoInProgress}),
		},
		{
			name: "rm by phase empties the phase and keeps it",
			seed: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{{Content: "a", Status: tools.TodoInProgress}}},
				{Name: "Fix", Tasks: []tools.TodoTask{{Content: "b", Status: tools.TodoPending}}},
			},
			args: `{"op":"rm","phase":"Investigate"}`,
			want: []tools.TodoPhase{
				{Name: "Investigate"},
				{Name: "Fix", Tasks: []tools.TodoTask{{Content: "b", Status: tools.TodoInProgress}}},
			},
		},
		{
			name: "append lands in the named phase",
			seed: todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args: `{"op":"append","phase":"Fix","items":["x"]}`,
			want: []tools.TodoPhase{
				{Name: "Tasks", Tasks: []tools.TodoTask{{Content: "a", Status: tools.TodoInProgress}}},
				{Name: "Fix", Tasks: []tools.TodoTask{{Content: "x", Status: tools.TodoPending}}},
			},
		},
		{
			name: "append without a phase follows the active task",
			seed: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{
					{Content: "a", Status: tools.TodoInProgress},
					{Content: "b", Status: tools.TodoPending},
				}},
			},
			args: `{"op":"append","items":["x"]}`,
			want: []tools.TodoPhase{
				{Name: "Investigate", Tasks: []tools.TodoTask{
					{Content: "a", Status: tools.TodoInProgress},
					{Content: "b", Status: tools.TodoPending},
					{Content: "x", Status: tools.TodoPending},
				}},
			},
		},
		{
			name: "append creates a missing phase",
			seed: todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args: `{"op":"append","phase":"Later","items":["x"]}`,
			want: []tools.TodoPhase{
				{Name: "Tasks", Tasks: []tools.TodoTask{{Content: "a", Status: tools.TodoInProgress}}},
				{Name: "Later", Tasks: []tools.TodoTask{{Content: "x", Status: tools.TodoPending}}},
			},
		},
		{
			name:    "append rejects a duplicate and keeps the state",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args:    `{"op":"append","items":["a"]}`,
			wantErr: "already exists",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
		},
		{
			name:    "append without items is an error",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args:    `{"op":"append","phase":"Fix"}`,
			wantErr: "missing items for append",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
		},
		{
			name: "a bare string is accepted where an array goes",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoPending},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args: `{"op":"done","task":"a","phase":"unused"}`,
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoCompleted},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
		},
		{
			name: "view prints the list and changes nothing",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoCompleted},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:        `{"op":"view"}`,
			wantContent: "[X] a",
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoCompleted},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
		},
		{
			name:        "view on an empty list says so",
			args:        `{"op":"view"}`,
			wantContent: "Todo list is empty.",
		},
		{
			name:    "an extra field on init is named",
			args:    `{"op":"init","tasks":["a"]}`,
			wantErr: "unknown field",
		},
		{
			name: "an extra field on done is tolerated",
			seed: todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args: `{"op":"done","task":"a","note":"extra"}`,
			want: todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoCompleted}),
		},
		{
			name: "normalization demotes extra in-progress tasks",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
			args: `{"op":"append","items":["x"]}`,
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
				tools.TodoTask{Content: "x", Status: tools.TodoPending},
			),
		},
		{
			name:    "run without a wired runner is an unknown op",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"run","task":"a"}`,
			wantErr: "unknown todo op",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
		},
		{
			name:    "init rejects a blank task",
			args:    `{"op":"init","items":["a","  "]}`,
			wantErr: "text is empty",
		},
		{
			name:    "init rejects a multi-line task",
			args:    `{"op":"init","items":["a\nb"]}`,
			wantErr: "text must be one line",
		},
		{
			name:    "init rejects a phase without tasks",
			args:    `{"op":"init","list":[{"phase":"A"}]}`,
			wantErr: "has no tasks",
		},
		{
			name:    "append rejects a blank task",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
			args:    `{"op":"append","items":[" "]}`,
			wantErr: "text is empty",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
		},
		{
			name: "the summary counts a dropped task apart from done",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoAbandoned},
				tools.TodoTask{Content: "b", Status: tools.TodoCompleted},
			),
			args:        `{"op":"view"}`,
			wantContent: "Overall: 1/2 done, 0 open, 1 dropped.",
		},
		{
			name: "done can still update a legacy task with CJK text",
			seed: todoSeed(tools.TodoTask{Content: "Изучить 生命周期", Status: tools.TodoInProgress}),
			args: `{"op":"done","task":"Изучить 生命周期"}`,
			want: todoSeed(tools.TodoTask{Content: "Изучить 生命周期", Status: tools.TodoCompleted}),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			store := tools.NewTodoStore()
			store.Restore(test.seed)
			tool := tools.NewTodo(store)

			result, err := tool.Execute(context.Background(), json.RawMessage(test.args), func(string) {})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			failed := test.wantErr != ""
			if result.IsError != failed {
				t.Fatalf("IsError = %v, want %v (content: %s)", result.IsError, failed, result.Content)
			}
			if failed && !strings.Contains(result.Content, test.wantErr) {
				t.Fatalf("error content %q, want it to contain %q", result.Content, test.wantErr)
			}
			if !failed && test.wantContent != "" && !strings.Contains(result.Content, test.wantContent) {
				t.Fatalf("content %q, want it to contain %q", result.Content, test.wantContent)
			}

			// Cases without an expectation pin only the error text; a nil
			// want skips the state comparison.
			if test.want == nil {
				return
			}
			got := store.Snapshot()
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Snapshot() = %+v, want %+v (content: %s)", got, test.want, result.Content)
			}
		})
	}
}

// TestTodoViewAndFailuresDoNotSave pins the save contract: only a committed
// mutation reaches the session.
func TestTodoViewAndFailuresDoNotSave(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	saves := [][]tools.TodoPhase{}
	store := tools.NewTodoStore()
	store.WithSave(func(phases []tools.TodoPhase) error {
		mu.Lock()
		defer mu.Unlock()

		saves = append(saves, phases)
		return nil
	})
	tool := tools.NewTodo(store)

	// View succeeds and failed ops error, but none of them may reach the
	// persistence hook; the ops table already pins the success and error
	// behavior, this loop pins only the saving.
	for _, args := range []string{`{"op":"view"}`, `{"op":"done","task":"missing"}`, `{"op":"init"}`} {
		if _, err := tool.Execute(context.Background(), json.RawMessage(args), func(string) {}); err != nil {
			t.Fatalf("Execute(%s) error = %v", args, err)
		}
	}
	if len(saves) != 0 {
		t.Fatalf("saves = %d, want 0", len(saves))
	}

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"op":"init","items":["a"]}`), func(string) {})
	if err != nil || result.IsError {
		t.Fatalf("Execute(init) = %v, %v", result, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(saves) != 1 || len(saves[0]) != 1 || saves[0][0].Tasks[0].Content != "a" {
		t.Fatalf("saves = %+v, want one commit of the new list", saves)
	}
}

// TestTodoSaveFailureKeepsMemoryState covers the degradation path: the store
// keeps the committed list and says the session save failed.
func TestTodoSaveFailureKeepsMemoryState(t *testing.T) {
	t.Parallel()

	store := tools.NewTodoStore()
	store.WithSave(func([]tools.TodoPhase) error {
		return context.DeadlineExceeded
	})
	tool := tools.NewTodo(store)

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"op":"init","items":["a"]}`), func(string) {})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError {
		t.Fatalf("Execute() reported an error: %s", result.Content)
	}
	if !strings.Contains(result.Content, "the session save failed") {
		t.Fatalf("content %q, want the save failure note", result.Content)
	}
	got := store.Snapshot()
	if len(got) != 1 || got[0].Tasks[0].Content != "a" {
		t.Fatalf("Snapshot() = %+v, want the committed list", got)
	}
}

// TestTodoSchemaIsStable pins the byte stability of the tool schema, which is
// part of the cached prompt prefix.
func TestTodoSchemaIsStable(t *testing.T) {
	t.Parallel()

	tool := tools.NewTodo(tools.NewTodoStore())
	first := tool.Schema()
	second := tool.Schema()
	if string(first) != string(second) {
		t.Fatal("Schema() is not byte-stable across calls")
	}
	if !json.Valid(first) {
		t.Fatalf("Schema() is not valid JSON: %s", first)
	}
}

// TestTodoSchemaGainsRunWithDelegation pins the wiring rule: the run op joins
// the schema only when a runner is wired, and the description names it.
func TestTodoSchemaGainsRunWithDelegation(t *testing.T) {
	t.Parallel()

	plain := tools.NewTodo(tools.NewTodoStore())
	if strings.Contains(string(plain.Schema()), `"run"`) {
		t.Fatal("the schema of a plain tool offers run, want the op hidden without a runner")
	}

	wired := tools.NewTodo(tools.NewTodoStore())
	wired.WithRunner(&stubTodoist{})
	if !strings.Contains(string(wired.Schema()), `"run"`) {
		t.Fatal("the schema of a wired tool hides run, want the op offered")
	}
	if !strings.Contains(wired.Description(), "run starts one task") {
		t.Fatal("the description of a wired tool does not name the run op")
	}
	if strings.Contains(plain.Description(), "run starts one task") {
		t.Fatal("the description of a plain tool names the run op")
	}
}

// TestTodoRunDelegates covers the delegation op: the task is started and
// committed before the child run, the phase rides as the scope, and a failed
// run reports the error against the state the parent saw.
func TestTodoRunDelegates(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		seed        []tools.TodoPhase
		args        string
		runErr      error
		wantErr     string
		wantContent string
		wantReqs    []tools.RunRequest
		want        []tools.TodoPhase
	}{
		{
			name: "run starts the task and renders the child report under the list",
			seed: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoInProgress},
				tools.TodoTask{Content: "b", Status: tools.TodoPending},
			),
			args:        `{"op":"run","task":"b"}`,
			wantContent: "todoist mode: fresh",
			wantReqs:    []tools.RunRequest{{Goal: "b", Scope: "Tasks"}},
			want: todoSeed(
				tools.TodoTask{Content: "a", Status: tools.TodoPending},
				tools.TodoTask{Content: "b", Status: tools.TodoInProgress},
			),
		},
		{
			name:    "a failed run reports the error and keeps the task in progress",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"run","task":"a"}`,
			runErr:  context.DeadlineExceeded,
			wantErr: "the todoist run failed",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoInProgress}),
		},
		{
			name:    "run takes a single task",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"run","task":["a","b"]}`,
			wantErr: "run takes a single task",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
		},
		{
			name:    "run needs a task",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"run","phase":"Tasks"}`,
			wantErr: "missing task content",
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
		},
		{
			name:    "run on a missing task is an error",
			seed:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
			args:    `{"op":"run","task":"missing"}`,
			wantErr: `task "missing" not found`,
			want:    todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			store := tools.NewTodoStore()
			store.Restore(test.seed)
			tool := tools.NewTodo(store)
			runner := &stubTodoist{err: test.runErr, report: tools.RunReport{
				Role: "todoist", Mode: "fresh", Requests: 1, Report: "CHANGES\nNo changes",
			}}
			tool.WithRunner(runner)

			result, err := tool.Execute(context.Background(), json.RawMessage(test.args), func(string) {})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}

			failed := test.wantErr != ""
			if result.IsError != failed {
				t.Fatalf("IsError = %v, want %v (content: %s)", result.IsError, failed, result.Content)
			}
			if failed && !strings.Contains(result.Content, test.wantErr) {
				t.Fatalf("error content %q, want it to contain %q", result.Content, test.wantErr)
			}
			if !failed && test.wantContent != "" && !strings.Contains(result.Content, test.wantContent) {
				t.Fatalf("content %q, want it to contain %q", result.Content, test.wantContent)
			}
			if test.wantReqs != nil && !reflect.DeepEqual(runner.reqs, test.wantReqs) {
				t.Fatalf("run requests = %+v, want %+v", runner.reqs, test.wantReqs)
			}
			for _, streaming := range runner.streamed {
				if !streaming {
					t.Fatal("run handed the child run no activity stream")
				}
			}

			if test.want == nil {
				return
			}
			got := store.Snapshot()
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Snapshot() = %+v, want %+v (content: %s)", got, test.want, result.Content)
			}
		})
	}
}

// stubTodoist stands in for the todoist runner: it records what the tool asked
// the child run to do.
type stubTodoist struct {
	mu       sync.Mutex
	reqs     []tools.RunRequest
	streamed []bool
	report   tools.RunReport
	err      error
}

func (s *stubTodoist) Run(ctx context.Context, req tools.RunRequest) (tools.RunReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	// The activity stream is a callback the table cannot name: it is recorded as
	// a flag, and the request keeps the shape the table compares.
	s.streamed = append(s.streamed, req.Emit != nil)
	req.Emit = nil
	s.reqs = append(s.reqs, req)
	if s.err != nil {
		return tools.RunReport{}, s.err
	}

	return s.report, nil
}

// TestTodoRunKeepsRunnerWhenDisabledMidCall covers a live settings change
// turning the todoist off while a run is already under way: the captured runner
// finishes the call instead of a nil dereference.
func TestTodoRunKeepsRunnerWhenDisabledMidCall(t *testing.T) {
	t.Parallel()

	store := tools.NewTodoStore()
	store.Restore(todoSeed(tools.TodoTask{Content: "a", Status: tools.TodoPending}))
	tool := tools.NewTodo(store)
	tool.WithRunner(&unwireOnRun{tool: tool})

	result, err := tool.Execute(context.Background(), json.RawMessage(`{"op":"run","task":"a"}`), func(string) {})
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if result.IsError || !strings.Contains(result.Content, "done") {
		t.Fatalf("Execute() = %+v, want the child report", result)
	}
}

type unwireOnRun struct {
	tool *tools.Todo
}

func (u *unwireOnRun) Run(ctx context.Context, req tools.RunRequest) (tools.RunReport, error) {
	u.tool.WithRunner(nil)
	return tools.RunReport{Role: "todoist", Mode: "fresh", Requests: 1, Report: "done"}, nil
}

// TestTodoCharacterValidation pins the rule for new todo text: CJK scripts,
// symbols and control runes are refused on init and append, while ordinary
// ASCII punctuation in task labels still works.
func TestTodoCharacterValidation(t *testing.T) {
	t.Parallel()

	seed := todoSeed(tools.TodoTask{Content: "read config", Status: tools.TodoInProgress})
	tests := []struct {
		name    string
		seed    []tools.TodoPhase
		args    string
		wantErr string
		want    []tools.TodoPhase
	}{
		{
			name:    "init rejects Han in a task",
			args:    `{"op":"init","items":["Изучить \u751f\u547d\u5468\u671f переходов"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects Hiragana in a task",
			args:    `{"op":"init","items":["\u304b\u306a"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects Katakana in a task",
			args:    `{"op":"init","items":["\u30ab\u30ca"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects Hangul in a task",
			args:    `{"op":"init","items":["\ud55c\uae00"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects fullwidth Latin",
			args:    `{"op":"init","items":["\uff21"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects CJK punctuation",
			args:    `{"op":"init","items":["a\u3001b"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects fullwidth punctuation",
			args:    `{"op":"init","items":["a\uff01"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects emoji and symbols",
			args:    `{"op":"init","items":["check \ud83d\ude00"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects arrows and typographic dashes",
			args:    `{"op":"init","items":["grep \u2192 edit"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects a tab",
			args:    `{"op":"init","items":["a\tb"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects zero-width format characters",
			args:    `{"op":"init","items":["a\u200bb"]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects CJK in a phase name",
			args:    `{"op":"init","list":[{"phase":"\u4efb\u52a1","items":["a"]}]}`,
			wantErr: "phase",
			want:    nil,
		},
		{
			name:    "init rejects CJK in a task inside a phase list",
			args:    `{"op":"init","list":[{"phase":"Tasks","items":["Изучить \u751f\u547d\u5468\u671f"]}]}`,
			wantErr: "disallowed character",
			want:    nil,
		},
		{
			name:    "init rejects CJK in the phase of a flat list",
			args:    `{"op":"init","phase":"\u4efb\u52a1","items":["a"]}`,
			wantErr: "phase",
			want:    nil,
		},
		{
			name:    "append rejects CJK in an item",
			seed:    seed,
			args:    `{"op":"append","items":["\u751f\u547d\u5468\u671f"]}`,
			wantErr: "disallowed character",
			want:    seed,
		},
		{
			name:    "append rejects a special symbol in an item",
			seed:    seed,
			args:    `{"op":"append","items":["fix \u2192 edit"]}`,
			wantErr: "disallowed character",
			want:    seed,
		},
		{
			name:    "append rejects CJK in a new phase name",
			seed:    seed,
			args:    `{"op":"append","phase":"\u4efb\u52a1","items":["a"]}`,
			wantErr: "phase",
			want:    seed,
		},
		{
			name: "append still accepts an existing legacy phase with CJK",
			seed: []tools.TodoPhase{{
				Name:  "任务",
				Tasks: []tools.TodoTask{{Content: "read config", Status: tools.TodoInProgress}},
			}},
			args: `{"op":"append","items":["add test"]}`,
			want: []tools.TodoPhase{{
				Name: "任务",
				Tasks: []tools.TodoTask{
					{Content: "read config", Status: tools.TodoInProgress},
					{Content: "add test", Status: tools.TodoPending},
				},
			}},
		},
		{
			name: "init accepts Cyrillic, Latin, digits and plain ASCII punctuation",
			args: `{"op":"init","items":["Проверить ?view=tasks, PR #137 и ${VAR} (>=20%)"]}`,
			want: todoSeed(tools.TodoTask{Content: "Проверить ?view=tasks, PR #137 и ${VAR} (>=20%)", Status: tools.TodoInProgress}),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			store := tools.NewTodoStore()
			store.Restore(test.seed)
			tool := tools.NewTodo(store)

			result, err := tool.Execute(context.Background(), json.RawMessage(test.args), func(string) {})
			if err != nil {
				t.Fatalf("Execute() error = %v", err)
			}
			failed := test.wantErr != ""
			if result.IsError != failed {
				t.Fatalf("IsError = %v, want %v (content: %s)", result.IsError, failed, result.Content)
			}
			if failed && !strings.Contains(result.Content, test.wantErr) {
				t.Fatalf("error content %q, want it to contain %q", result.Content, test.wantErr)
			}
			got := store.Snapshot()
			if !reflect.DeepEqual(got, test.want) {
				t.Fatalf("Snapshot() = %+v, want %+v", got, test.want)
			}
		})
	}
}
