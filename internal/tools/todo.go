package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"unicode"
)

// TodoEntryKind marks a custom session entry payload as a todo snapshot.
const TodoEntryKind = "todo"

// Todo statuses.
const (
	TodoPending    TodoStatus = "pending"
	TodoInProgress TodoStatus = "in_progress"
	TodoCompleted  TodoStatus = "completed"
	TodoAbandoned  TodoStatus = "abandoned"
)

// Todo operations.
const (
	todoOpInit   = "init"
	todoOpStart  = "start"
	todoOpDone   = "done"
	todoOpDrop   = "drop"
	todoOpRemove = "rm"
	todoOpAppend = "append"
	todoOpRun    = "run"
	todoOpView   = "view"
)

const (
	todoInitShapeHint   = `init wants list: [{"phase": "Name", "items": ["task", ...]}] or flat items: ["task", ...]`
	todoDefaultPhase    = "Tasks"
	todoNotFoundLimit   = 5
	todoIndexLikePrefix = "task-"
)

// TodoStatus is the lifecycle state of one todo task.
type TodoStatus string

// TodoTask is one unit of work. Content is the identity the ops address it by.
type TodoTask struct {
	Content string     `json:"content"`
	Status  TodoStatus `json:"status"`
}

// TodoPhase is a named group of tasks.
type TodoPhase struct {
	Name  string     `json:"name"`
	Tasks []TodoTask `json:"tasks"`
}

// TodoEntry is the payload of a custom session entry that snapshots the todo
// list, so a resumed session restores the list of its active branch.
type TodoEntry struct {
	Kind   string      `json:"kind"`
	Phases []TodoPhase `json:"phases"`
}

// TodoStore holds the session's todo list. The app owns one store and wires
// persistence; the tool reads and commits through it.
type TodoStore struct {
	mu     sync.Mutex
	phases []TodoPhase
	save   func([]TodoPhase) error
}

// Todo tracks a structured todo list for the session. A wired runner turns
// the run op into delegation: one task, one child agent of the todoist role.
type Todo struct {
	store  *TodoStore
	mu     sync.RWMutex
	runner Runner
}

// todoArgs is the decoded todo tool input. Task and Items accept a bare string
// as well as an array, because models routinely send both shapes.
type todoArgs struct {
	Op    string         `json:"op"`
	List  []todoInitList `json:"list"`
	Items todoStrings    `json:"items"`
	Task  todoStrings    `json:"task"`
	Phase string         `json:"phase"`
}

// todoInitList is one phase of an init list.
type todoInitList struct {
	Phase string      `json:"phase"`
	Items todoStrings `json:"items"`
}

// todoStrings decodes a JSON string, an array of strings, or null.
type todoStrings []string

// NewTodoStore returns an empty todo store without persistence.
func NewTodoStore() *TodoStore {
	return &TodoStore{}
}

// NewTodo returns the todo tool over the given store.
func NewTodo(store *TodoStore) *Todo {
	return &Todo{store: store}
}

// WithRunner wires delegation: the run op hands one task to a child agent.
func (t *Todo) WithRunner(runner Runner) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.runner = runner
}

func (t *Todo) runnerOf() Runner {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.runner
}

// Name implements Tool.
func (t *Todo) Name() string {
	return "todo"
}

// Description implements Tool.
func (t *Todo) Description() string {
	ops := "init replaces the whole list from list ([{phase, items}]) or flat items; " +
		"start marks one task in progress; done marks tasks completed; drop marks them abandoned; " +
		"rm removes tasks or clears a phase; append adds items to a phase, creating it when missing; view prints the list."
	if t.runnerOf() != nil {
		ops += " run starts one task on a child agent of the todoist role and returns its report; completion stays with done."
	}

	return "Track the session todo list: phases of tasks with statuses you update as work progresses. " +
		"Ops: " + ops + " " +
		"Tasks are addressed by their exact text, never by an index or an id. " +
		"Task and phase names allow Latin or Cyrillic letters, digits, spaces and plain ASCII punctuation; " +
		"CJK and other special characters are rejected. " +
		"At most one task is in progress: after a change that leaves no active task, the earliest pending one starts. " +
		"Default to a plan: when the request needs several steps, call todo init with your first response, " +
		"paired with the next real tool call. " +
		"Init before multi-step work and list every requested item separately; " +
		"mark tasks done as they finish instead of batching."
}

// Schema implements Tool.
func (t *Todo) Schema() json.RawMessage {
	return Schema(map[string]any{
		"op": map[string]any{
			"type":        "string",
			"enum":        t.ops(),
			"description": "Operation to apply.",
		},
		"list": map[string]any{
			"type":        "array",
			"description": "Phases for init: one object per phase.",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"phase": map[string]any{
						"type":        "string",
						"description": "Phase name; defaults to Tasks.",
					},
					"items": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"minItems":    1,
						"description": "Task texts of the phase.",
					},
				},
				"required":             []string{"items"},
				"additionalProperties": false,
			},
		},
		"items": map[string]any{
			"type":        "array",
			"items":       map[string]any{"type": "string"},
			"description": "Task texts for a flat init or for append.",
		},
		"task": map[string]any{
			"anyOf": []any{
				map[string]any{"type": "string"},
				map[string]any{"type": "array", "items": map[string]any{"type": "string"}},
			},
			"description": "Exact task text to target; start takes one, done/drop/rm take one or several.",
		},
		"phase": map[string]any{
			"type":        "string",
			"description": "Phase name: where append puts items; with no task/items, done/drop/rm act on the whole phase.",
		},
	}, "op")
}

// Execute implements Tool. A failed op leaves the list untouched: the model
// retries against the state it saw, not against a half-applied change.
func (t *Todo) Execute(ctx context.Context, args json.RawMessage, emit func(chunk string)) (Result, error) {
	if err := ctx.Err(); err != nil {
		return errorResult(err.Error()), nil
	}

	current := t.store.Snapshot()
	runner := t.runnerOf()
	input, problem := decodeTodoArgs(args, len(current) > 0, runner != nil)
	if problem != "" {
		return errorResult(problem), nil
	}
	if input.Op == todoOpView {
		// A pure read never normalizes or saves: the list is exactly as it was.
		return Result{Content: formatTodoSummary(current, nil, true)}, nil
	}

	next := cloneTodoPhases(current)
	var opErrors []string
	switch input.Op {
	case todoOpInit:
		next = todoInit(input, &opErrors)
	case todoOpStart:
		todoStart(next, input, &opErrors, todoOpStart)
	case todoOpRun:
		todoStart(next, input, &opErrors, todoOpRun)
	case todoOpDone:
		todoSetStatus(next, input, TodoCompleted, &opErrors)
	case todoOpDrop:
		todoSetStatus(next, input, TodoAbandoned, &opErrors)
	case todoOpRemove:
		todoRemove(next, input, &opErrors)
	case todoOpAppend:
		next = todoAppend(next, input, &opErrors)
	}
	normalizeTodoProgress(next)

	if len(opErrors) > 0 {
		return errorResult(formatTodoSummary(current, opErrors, false)), nil
	}

	content := formatTodoSummary(next, nil, false)
	if err := t.store.Commit(next); err != nil {
		content += "\nNote: the session save failed, the list lives in memory only: " + err.Error()
	}
	if input.Op != todoOpRun {
		return Result{Content: content}, nil
	}

	return t.run(ctx, runner, next, content, input.Task[0], emit)
}

// run hands one task to the wired runner and renders the child report under
// the list summary. The task stays in progress: the parent reads the report
// and decides between done and another run.
func (t *Todo) run(ctx context.Context, runner Runner, phases []TodoPhase, summary, task string, emit func(chunk string)) (Result, error) {
	phaseIdx, _, _ := findTodoTask(phases, task)

	out, err := runner.Run(ctx, RunRequest{Goal: task, Scope: phases[phaseIdx].Name, Emit: emit})
	if err != nil {
		return errorResult(formatTodoSummary(phases, []string{"the todoist run failed: " + err.Error()}, false)), nil
	}

	return Result{Content: summary + "\n\n" + RenderRun(out)}, nil
}

// ops names the ops the schema accepts right now: run joins when delegation
// is wired.
func (t *Todo) ops() []string {
	ops := []string{todoOpInit, todoOpStart, todoOpDone, todoOpDrop, todoOpRemove, todoOpAppend, todoOpView}
	if t.runnerOf() != nil {
		ops = append(ops, todoOpRun)
	}

	return ops
}

// WithSave wires persistence: every commit hands the snapshot to save.
func (s *TodoStore) WithSave(save func([]TodoPhase) error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.save = save
}

// Snapshot returns a deep copy of the current list.
func (s *TodoStore) Snapshot() []TodoPhase {
	s.mu.Lock()
	defer s.mu.Unlock()

	return cloneTodoPhases(s.phases)
}

// Restore replaces the in-memory list without saving; the app hydrates from a
// session with it.
func (s *TodoStore) Restore(phases []TodoPhase) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.phases = cloneTodoPhases(phases)
}

// Commit replaces the list and persists it.
func (s *TodoStore) Commit(phases []TodoPhase) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.phases = phases
	if s.save == nil {
		return nil
	}
	if err := s.save(cloneTodoPhases(phases)); err != nil {
		return fmt.Errorf("saving todo list: %w", err)
	}
	return nil
}

// UnmarshalJSON decodes a JSON string, an array of strings, or null.
func (s *todoStrings) UnmarshalJSON(data []byte) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		*s = nil
		return nil
	}
	var single string
	if err := json.Unmarshal(data, &single); err == nil {
		*s = todoStrings{single}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return fmt.Errorf("want a string or an array of strings: %v", err)
	}

	*s = many
	return nil
}

// decodeTodoArgs validates the raw arguments and repairs the one recoverable
// shape: a missing op over an unambiguous payload. A lost field on init or
// append silently drops work, so those ops name the unknown field instead.
func decodeTodoArgs(args json.RawMessage, hasExisting, delegation bool) (todoArgs, string) {
	var strict todoArgs
	decoder := json.NewDecoder(bytes.NewReader(args))
	decoder.DisallowUnknownFields()
	strictErr := decoder.Decode(&strict)
	if strictErr == nil {
		return repairTodoOp(strict, hasExisting, delegation)
	}

	var lenient todoArgs
	if err := json.Unmarshal(args, &lenient); err != nil {
		return todoArgs{}, "malformed arguments: " + err.Error()
	}
	// The hint names the shape the op wants, so the model self-corrects the
	// key instead of retrying the same one.
	switch lenient.Op {
	case todoOpInit:
		return todoArgs{}, "invalid todo arguments: " + strictErr.Error() + "; " + todoInitShapeHint
	case todoOpAppend:
		return todoArgs{}, "invalid todo arguments: " + strictErr.Error() + `; append wants items: ["task", ...] and an optional phase`
	}

	return repairTodoOp(lenient, hasExisting, delegation)
}

// repairTodoOp checks op and infers it from the payload shape when absent:
// list means init, items with a phase mean append, bare items over an empty
// list mean init. Everything else stays an error. run is never inferred: it
// moves work to a child agent, and a guessed run would spend requests.
func repairTodoOp(input todoArgs, hasExisting, delegation bool) (todoArgs, string) {
	if input.Op != "" {
		switch input.Op {
		case todoOpInit, todoOpStart, todoOpDone, todoOpDrop, todoOpRemove, todoOpAppend, todoOpView:
			return input, ""
		case todoOpRun:
			if delegation {
				return input, ""
			}
		}
		return todoArgs{}, fmt.Sprintf("unknown todo op %q; %s", input.Op, todoOpsList(delegation))
	}

	switch {
	case len(input.List) > 0:
		input.Op = todoOpInit
	case len(input.Items) > 0 && input.Phase != "":
		input.Op = todoOpAppend
	case len(input.Items) > 0 && !hasExisting:
		input.Op = todoOpInit
	default:
		return todoArgs{}, "missing op; " + todoOpsList(delegation)
	}
	return input, ""
}

// todoOpsList names the ops the tool accepts right now: run joins when
// delegation is wired.
func todoOpsList(delegation bool) string {
	if delegation {
		return "ops: init, start, done, drop, rm, append, run, view"
	}

	return "ops: init, start, done, drop, rm, append, view"
}

// todoInit builds a fresh list. Duplicate phase names and task contents are
// rejected up front: every targeting op resolves the first match, so a
// duplicate would be permanently unaddressable.
func todoInit(args todoArgs, errs *[]string) []TodoPhase {
	list := args.List
	if len(list) == 0 && len(args.Items) > 0 {
		list = []todoInitList{{Phase: args.Phase, Items: args.Items}}
	}
	if len(list) == 0 {
		*errs = append(*errs, "missing list for init; "+todoInitShapeHint)
		return nil
	}

	phases := make([]TodoPhase, 0, len(list))
	seenPhases := make(map[string]bool, len(list))
	seenTasks := make(map[string]bool)
	for _, entry := range list {
		name := entry.Phase
		if name == "" {
			name = todoDefaultPhase
		}
		if problem := todoTextProblem(name); problem != "" {
			*errs = append(*errs, fmt.Sprintf("phase %q: %s", name, problem))
		}
		if seenPhases[name] {
			*errs = append(*errs, fmt.Sprintf("duplicate phase %q in init list", name))
		}
		seenPhases[name] = true
		if len(entry.Items) == 0 {
			*errs = append(*errs, fmt.Sprintf("phase %q has no tasks; "+todoInitShapeHint, name))

			continue
		}

		tasks := make([]TodoTask, 0, len(entry.Items))
		for _, content := range entry.Items {
			if problem := todoTextProblem(content); problem != "" {
				*errs = append(*errs, fmt.Sprintf("task %q: %s", content, problem))

				continue
			}
			if seenTasks[content] {
				*errs = append(*errs, fmt.Sprintf("duplicate task %q in init list", content))
			}
			seenTasks[content] = true
			tasks = append(tasks, TodoTask{Content: content, Status: TodoPending})
		}
		phases = append(phases, TodoPhase{Name: name, Tasks: tasks})
	}
	return phases
}

// todoStart moves the single named task to in progress and demotes any other.
// verb names the op in the validation messages: start and run share the rule.
func todoStart(phases []TodoPhase, args todoArgs, errs *[]string, verb string) {
	switch {
	case len(args.Task) == 0:
		*errs = append(*errs, "missing task content")
		return
	case len(args.Task) > 1:
		*errs = append(*errs, verb+" takes a single task: only one task can be in progress")
		return
	}

	phaseIdx, taskIdx, ok := findTodoTask(phases, args.Task[0])
	if !ok {
		*errs = append(*errs, fmt.Sprintf("task %q not found", args.Task[0]), todoNotFoundHint(phases, args.Task))
		return
	}

	for i := range phases {
		for j := range phases[i].Tasks {
			if phases[i].Tasks[j].Status == TodoInProgress {
				phases[i].Tasks[j].Status = TodoPending
			}
		}
	}
	phases[phaseIdx].Tasks[taskIdx].Status = TodoInProgress
}

// todoSetStatus marks targets completed or abandoned. Targets are tasks by
// text, or every task of one phase.
func todoSetStatus(phases []TodoPhase, args todoArgs, status TodoStatus, errs *[]string) {
	targets := todoTargets(args)
	if len(targets) > 0 {
		var missing []string
		for _, content := range targets {
			phaseIdx, taskIdx, ok := findTodoTask(phases, content)
			if !ok {
				missing = append(missing, content)
				*errs = append(*errs, fmt.Sprintf("task %q not found", content))

				continue
			}
			phases[phaseIdx].Tasks[taskIdx].Status = status
		}
		if len(missing) > 0 {
			*errs = append(*errs, todoNotFoundHint(phases, missing))
		}

		return
	}

	if args.Phase != "" {
		phaseIdx, ok := findTodoPhase(phases, args.Phase)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("phase %q not found", args.Phase))

			return
		}
		for j := range phases[phaseIdx].Tasks {
			phases[phaseIdx].Tasks[j].Status = status
		}

		return
	}

	*errs = append(*errs, "done and drop need a task, items or a phase")
}

// todoRemove deletes named tasks or clears a whole phase, keeping the phase.
func todoRemove(phases []TodoPhase, args todoArgs, errs *[]string) {
	targets := todoTargets(args)
	if len(targets) > 0 {
		var missing []string
		for _, content := range targets {
			phaseIdx, taskIdx, ok := findTodoTask(phases, content)
			if !ok {
				missing = append(missing, content)
				*errs = append(*errs, fmt.Sprintf("task %q not found", content))

				continue
			}
			phases[phaseIdx].Tasks = slices.Delete(phases[phaseIdx].Tasks, taskIdx, taskIdx+1)
		}
		if len(missing) > 0 {
			*errs = append(*errs, todoNotFoundHint(phases, missing))
		}

		return
	}

	if args.Phase != "" {
		phaseIdx, ok := findTodoPhase(phases, args.Phase)
		if !ok {
			*errs = append(*errs, fmt.Sprintf("phase %q not found", args.Phase))

			return
		}
		phases[phaseIdx].Tasks = nil

		return
	}

	*errs = append(*errs, "rm needs a task, items or a phase")
}

// todoAppend adds pending tasks to one phase: the named one, created when
// missing, or the phase of the active task, the first pending task, or the
// last phase, in that order. Duplicates discard the whole op.
func todoAppend(phases []TodoPhase, args todoArgs, errs *[]string) []TodoPhase {
	if len(args.Items) == 0 {
		*errs = append(*errs, "missing items for append")
		return phases
	}

	seen := make(map[string]bool, len(args.Items))
	for _, content := range args.Items {
		if problem := todoTextProblem(content); problem != "" {
			*errs = append(*errs, fmt.Sprintf("task %q: %s", content, problem))

			continue
		}
		// One error per item: in the batch twice, or already on the list.
		_, _, onList := findTodoTask(phases, content)
		if seen[content] || onList {
			*errs = append(*errs, fmt.Sprintf("task %q already exists", content))
		}
		seen[content] = true
	}
	if len(*errs) > 0 {
		return phases
	}

	name := args.Phase
	if name == "" {
		name = todoActivePhaseName(phases)
	}
	phaseIdx, ok := findTodoPhase(phases, name)
	if !ok {
		if problem := todoTextProblem(name); problem != "" {
			*errs = append(*errs, fmt.Sprintf("phase %q: %s", name, problem))
			return phases
		}
		phases = append(phases, TodoPhase{Name: name})
		phaseIdx = len(phases) - 1
	}
	for _, content := range args.Items {
		phases[phaseIdx].Tasks = append(phases[phaseIdx].Tasks, TodoTask{Content: content, Status: TodoPending})
	}
	return phases
}

// todoTextProblem names what makes a task or phase name unusable: the report
// clients read is one line per task, and exact-text addressing needs plain
// characters the model can reproduce without CJK or invisible symbols.
func todoTextProblem(content string) string {
	if strings.TrimSpace(content) == "" {
		return "text is empty"
	}
	if strings.ContainsAny(content, "\n\r") {
		return "text must be one line"
	}
	for _, r := range content {
		if !todoAllowedRune(r) {
			return fmt.Sprintf("text contains a disallowed character %q: use Latin or Cyrillic letters, digits, spaces and plain ASCII punctuation", r)
		}
	}

	return ""
}

// todoAllowedRune accepts printable ASCII and ordinary Latin/Cyrillic letters. Anything
// else (CJK scripts, fullwidth forms, symbols, control and format runes) is
// easy to mistype when the model addresses the task by its exact text.
func todoAllowedRune(r rune) bool {
	if r >= 0x20 && r <= 0x7E {
		return true
	}
	if !unicode.IsLetter(r) {
		return false
	}
	return unicode.Is(unicode.Cyrillic, r) || (unicode.Is(unicode.Latin, r) && r <= 0x024F)
}

// todoTargets returns the task texts an op names: task, else items.
func todoTargets(args todoArgs) []string {
	if len(args.Task) > 0 {
		return args.Task
	}
	return args.Items
}

// todoActivePhaseName names the phase new work belongs to.
func todoActivePhaseName(phases []TodoPhase) string {
	var pendingPhase string
	for _, phase := range phases {
		for _, task := range phase.Tasks {
			if task.Status == TodoInProgress {
				return phase.Name
			}
			if pendingPhase == "" && task.Status == TodoPending {
				pendingPhase = phase.Name
			}
		}
	}
	if pendingPhase != "" {
		return pendingPhase
	}
	if len(phases) > 0 {
		return phases[len(phases)-1].Name
	}
	return todoDefaultPhase
}

// findTodoPhase locates a phase by exact name.
func findTodoPhase(phases []TodoPhase, name string) (int, bool) {
	for i := range phases {
		if phases[i].Name == name {
			return i, true
		}
	}
	return 0, false
}

// findTodoTask locates a task by exact content, first match in list order.
func findTodoTask(phases []TodoPhase, content string) (int, int, bool) {
	for i := range phases {
		for j := range phases[i].Tasks {
			if phases[i].Tasks[j].Content == content {
				return i, j, true
			}
		}
	}
	return 0, 0, false
}

// normalizeTodoProgress keeps the pointer honest: at most one task in
// progress, and the earliest pending one starts when none is.
func normalizeTodoProgress(phases []TodoPhase) {
	active := false
	for i := range phases {
		for j := range phases[i].Tasks {
			if phases[i].Tasks[j].Status != TodoInProgress {
				continue
			}
			if active {
				phases[i].Tasks[j].Status = TodoPending
			}
			active = true
		}
	}
	if active {
		return
	}
	for i := range phases {
		for j := range phases[i].Tasks {
			if phases[i].Tasks[j].Status == TodoPending {
				phases[i].Tasks[j].Status = TodoInProgress

				return
			}
		}
	}
}

// todoNotFoundHint explains a failed lookup batch: task takes exact text and
// quotes the open labels, so the model can retry without a view round trip.
func todoNotFoundHint(phases []TodoPhase, missing []string) string {
	total := 0
	var open []string
	for _, phase := range phases {
		for _, task := range phase.Tasks {
			total++
			if task.Status == TodoPending || task.Status == TodoInProgress {
				open = append(open, task.Content)
			}
		}
	}
	if total == 0 {
		return "The todo list is empty: was it replaced or not yet created?"
	}

	lead := "`task` must be a task's exact text."
	for _, content := range missing {
		if todoIndexLike(content) {
			lead = "Tasks are referenced by their exact text, not by an index or an id (task-1)."

			break
		}
	}
	if len(open) == 0 {
		return lead + " No open tasks remain; use view to list all tasks."
	}

	shown := open
	more := ""
	if len(open) > todoNotFoundLimit {
		shown = open[:todoNotFoundLimit]
		more = fmt.Sprintf(" (+%d more; use view)", len(open)-todoNotFoundLimit)
	}
	quoted := make([]string, len(shown))
	for i, content := range shown {
		quoted[i] = fmt.Sprintf("%q", content)
	}

	return lead + " Open tasks: " + strings.Join(quoted, ", ") + more
}

// todoIndexLike reports whether a failed target reads as an index or a
// generated id, which is the most common addressing mistake.
func todoIndexLike(content string) bool {
	content = strings.TrimPrefix(content, todoIndexLikePrefix)
	if content == "" {
		return false
	}
	for _, r := range content {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// cloneTodoPhases deep copies a list.
func cloneTodoPhases(phases []TodoPhase) []TodoPhase {
	if phases == nil {
		return nil
	}
	out := make([]TodoPhase, len(phases))
	for i, phase := range phases {
		out[i] = TodoPhase{Name: phase.Name}
		if len(phase.Tasks) > 0 {
			out[i].Tasks = make([]TodoTask, len(phase.Tasks))
			copy(out[i].Tasks, phase.Tasks)
		}
	}
	return out
}

// formatTodoSummary renders the list for the model: errors first, then the
// open work, the overall count, and the full list with markers.
func formatTodoSummary(phases []TodoPhase, errs []string, readOnly bool) string {
	tasks := 0
	for _, phase := range phases {
		tasks += len(phase.Tasks)
	}
	if tasks == 0 {
		if len(errs) > 0 {
			return "Errors: " + strings.Join(errs, "; ")
		}
		if readOnly {
			return "Todo list is empty."
		}
		return "Todo list cleared."
	}

	lines := make([]string, 0, tasks+len(phases)+3)
	if len(errs) > 0 {
		lines = append(lines, "Errors: "+strings.Join(errs, "; "))
	}

	done, dropped := 0, 0
	var remaining []string
	for _, phase := range phases {
		for _, task := range phase.Tasks {
			switch task.Status {
			case TodoPending, TodoInProgress:
				remaining = append(remaining, fmt.Sprintf("  - %s [%s] (%s)", task.Content, task.Status, phase.Name))
			case TodoAbandoned:
				dropped++
			default:
				done++
			}
		}
	}
	if len(remaining) == 0 {
		lines = append(lines, "Remaining items: none.")
	} else {
		lines = append(lines, fmt.Sprintf("Remaining items (%d):", len(remaining)))
		lines = append(lines, remaining...)
	}
	overall := fmt.Sprintf("Overall: %d/%d done, %d open.", done, tasks, len(remaining))
	if dropped > 0 {
		overall = fmt.Sprintf("Overall: %d/%d done, %d open, %d dropped.", done, tasks, len(remaining), dropped)
	}
	lines = append(lines, overall)

	for _, phase := range phases {
		lines = append(lines, phase.Name+":")
		for _, task := range phase.Tasks {
			marker := "[ ]"
			if task.Status == TodoCompleted {
				marker = "[X]"
			}
			tag := ""
			switch task.Status {
			case TodoInProgress:
				tag = " (in progress)"
			case TodoAbandoned:
				tag = " (dropped)"
			}
			lines = append(lines, "  - "+marker+" "+task.Content+tag)
		}
	}
	return strings.Join(lines, "\n")
}
