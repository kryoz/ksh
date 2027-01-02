package transport_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/transport"
)

type fakeTaskManager struct {
	mu         sync.Mutex
	locked     bool
	forceStop  bool
	forceErr   error
	forceStops []string
	created    []protocol.TaskCreateParams
	deleted    []protocol.TaskDeleteParams
	edited     []protocol.TaskEditParams
	reorder    [][]string
}

func (f *fakeTaskManager) setLocked(locked bool) {
	f.mu.Lock()
	f.locked = locked
	f.mu.Unlock()
}

func (f *fakeTaskManager) Create(_ context.Context, params protocol.TaskCreateParams) (*protocol.Task, error) {
	f.mu.Lock()
	f.created = append(f.created, params)
	f.mu.Unlock()
	return &protocol.Task{ID: "task-1", Project: params.Project, Description: params.Description, Status: "NEW"}, nil
}

func (f *fakeTaskManager) Delete(_ context.Context, params protocol.TaskDeleteParams) error {
	f.mu.Lock()
	f.deleted = append(f.deleted, params)
	f.mu.Unlock()
	return nil
}

func (f *fakeTaskManager) Edit(_ context.Context, params protocol.TaskEditParams) (*protocol.Task, error) {
	f.mu.Lock()
	f.edited = append(f.edited, params)
	f.mu.Unlock()
	return &protocol.Task{
		ID: params.ID, Project: params.Project, Description: params.Description,
		Type: params.Type, Status: "NEW",
	}, nil
}

func (f *fakeTaskManager) Reorder(_ context.Context, params protocol.TaskReorderParams) ([]protocol.Task, error) {
	f.mu.Lock()
	f.reorder = append(f.reorder, append([]string(nil), params.IDs...))
	f.mu.Unlock()
	tasks := make([]protocol.Task, 0, len(params.IDs))
	for _, id := range params.IDs {
		tasks = append(tasks, protocol.Task{ID: id, Status: "NEW"})
	}
	return tasks, nil
}
func (f *fakeTaskManager) List(context.Context, protocol.TaskListParams) (protocol.TaskListPage, error) {
	return protocol.TaskListPage{Tasks: []protocol.Task{{ID: "task-1"}}}, nil
}

func (f *fakeTaskManager) Get(_ context.Context, id string) (protocol.TaskGetReport, error) {
	return protocol.TaskGetReport{Task: protocol.Task{ID: id}, Events: []protocol.TaskEvent{{TaskID: id}}}, nil
}

func (f *fakeTaskManager) Transition(_ context.Context, params protocol.TaskTransitionParams) (*protocol.Task, error) {
	return &protocol.Task{ID: params.ID, Status: "DONE"}, nil
}

func (f *fakeTaskManager) Command(context.Context, protocol.TasksParams) (protocol.TasksStatus, error) {
	return protocol.TasksStatus{Enabled: true, MaxWorkers: 2, Locks: []string{"/proj"}}, nil
}

func (f *fakeTaskManager) ForceStopProject(_ context.Context, root string) (bool, error) {
	f.mu.Lock()
	f.forceStops = append(f.forceStops, root)
	forced, err := f.forceStop, f.forceErr
	f.mu.Unlock()
	return forced, err
}

func (f *fakeTaskManager) IsProjectLocked(string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.locked
}

func TestTaskCommandsAdvertisedAndDispatched(t *testing.T) {
	t.Parallel()

	mgr := &fakeTaskManager{}
	clientIn, records, _ := startServerWith(t, nil, func(deps *transport.Deps) {
		deps.Tasks = mgr
	})

	send(t, clientIn, `{"id":"1","type":"get_commands"}`)
	got := awaitResponse(t, records, "1")
	var commands struct {
		Commands []string `json:"commands"`
	}
	if err := json.Unmarshal(got.Data, &commands); err != nil {
		t.Fatalf("decoding get_commands: %v", err)
	}
	for _, want := range []string{
		protocol.CmdTaskCreate, protocol.CmdTaskDelete, protocol.CmdTaskEdit, protocol.CmdTaskReorder, protocol.CmdTaskList, protocol.CmdTaskGet,
		protocol.CmdTaskTransition, protocol.CmdTasks,
	} {
		if !slices.Contains(commands.Commands, want) {
			t.Fatalf("get_commands missing %s", want)
		}
	}

	tests := []struct {
		id   string
		line string
	}{
		{"2", `{"id":"2","type":"task_create","params":{"project":"/proj","description":"fix bug","commitOnDone":false,"transform":true,"attachments":[{"name":"a.txt","mime":"text/plain","data_b64":"YQ=="}]}}`},
		{"9", `{"id":"9","type":"task_delete","params":{"id":"task-1"}}`},
		{"7", `{"id":"7","type":"task_edit","params":{"id":"task-1","project":"/proj","description":"fix it better","type":"common","commitOnDone":true,"attachments":[]}}`},
		{"3", `{"id":"3","type":"task_list","params":{"status":"NEW"}}`},
		{"4", `{"id":"4","type":"task_get","params":{"id":"task-1"}}`},
		{"5", `{"id":"5","type":"task_transition","params":{"id":"task-1","action":"cancel"}}`},
		{"8", `{"id":"8","type":"task_reorder","params":{"ids":["b","a"]}}`},
		{"6", `{"id":"6","type":"tasks","params":{"action":"status"}}`},
	}
	for _, test := range tests {
		send(t, clientIn, test.line)
		if resp := awaitResponse(t, records, test.id); !resp.Success {
			t.Fatalf("%s failed: %+v", test.id, resp.Error)
		}
	}
	mgr.mu.Lock()
	defer mgr.mu.Unlock()
	if len(mgr.created) != 1 || mgr.created[0].Description != "fix bug" {
		t.Fatalf("task_create params = %+v", mgr.created)
	}
	if len(mgr.edited) != 1 || mgr.edited[0].ID != "task-1" || mgr.edited[0].Description != "fix it better" {
		t.Fatalf("task_edit params = %+v", mgr.edited)
	}
	if mgr.created[0].CommitOnDone == nil || *mgr.created[0].CommitOnDone {
		t.Fatalf("task_create commitOnDone = %v, want explicit false", mgr.created[0].CommitOnDone)
	}
	if mgr.edited[0].CommitOnDone == nil || !*mgr.edited[0].CommitOnDone {
		t.Fatalf("task_edit commitOnDone = %v, want explicit true", mgr.edited[0].CommitOnDone)
	}
	if len(mgr.created[0].Attachments) != 1 || mgr.created[0].Attachments[0].Name != "a.txt" ||
		mgr.created[0].Attachments[0].DataB64 != "YQ==" {
		t.Fatalf("task_create attachments = %+v", mgr.created[0].Attachments)
	}
	if !mgr.created[0].Transform {
		t.Fatalf("task_create transform = %v, want true", mgr.created[0].Transform)
	}
	if mgr.edited[0].Attachments == nil || len(mgr.edited[0].Attachments) != 0 {
		t.Fatalf("task_edit attachments = %+v, want an explicit empty list", mgr.edited[0].Attachments)
	}
	if len(mgr.deleted) != 1 || mgr.deleted[0].ID != "task-1" {
		t.Fatalf("task_delete params = %+v", mgr.deleted)
	}
	if len(mgr.reorder) != 1 || !slices.Equal(mgr.reorder[0], []string{"b", "a"}) {
		t.Fatalf("task_reorder ids = %v", mgr.reorder)
	}
}

func TestTaskReorderRequiresIDs(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, func(deps *transport.Deps) {
		deps.Tasks = &fakeTaskManager{}
	})
	send(t, clientIn, fmt.Sprintf(`{"id":"1","type":%q,"params":{}}`, protocol.CmdTaskReorder))
	resp := awaitResponse(t, records, "1")
	if resp.Success || resp.Error == nil || resp.Error.Code != "bad_params" {
		t.Fatalf("task_reorder without ids = %+v, want bad_params", resp)
	}
}

func TestTaskDeleteRequiresID(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, func(deps *transport.Deps) {
		deps.Tasks = &fakeTaskManager{}
	})
	send(t, clientIn, fmt.Sprintf(`{"id":"1","type":%q,"params":{}}`, protocol.CmdTaskDelete))
	resp := awaitResponse(t, records, "1")
	if resp.Success || resp.Error == nil || resp.Error.Code != "bad_params" {
		t.Fatalf("task_delete without id = %+v, want bad_params", resp)
	}
}

func TestProjectLockRefusesPromptAndSteer(t *testing.T) {
	t.Parallel()

	mgr := &fakeTaskManager{locked: true}
	turns := [][]provider.Event{provider.TextTurn("ok", provider.Usage{}), provider.TextTurn("ok", provider.Usage{})}
	clientIn, records, _ := startServerWith(t, turns, func(deps *transport.Deps) {
		deps.Tasks = mgr
	})

	send(t, clientIn, `{"id":"1","type":"prompt","params":{"message":"hello"}}`)
	if resp := awaitResponse(t, records, "1"); resp.Success || resp.Error == nil || resp.Error.Code != "busy" {
		t.Fatalf("locked prompt = %+v, want busy", resp)
	}
	send(t, clientIn, `{"id":"2","type":"steer","params":{"message":"hello"}}`)
	if resp := awaitResponse(t, records, "2"); resp.Success || resp.Error == nil || resp.Error.Code != "busy" {
		t.Fatalf("locked steer = %+v, want busy", resp)
	}

	mgr.setLocked(false)
	send(t, clientIn, `{"id":"3","type":"prompt","params":{"message":"hello"}}`)
	if resp := awaitResponse(t, records, "3"); !resp.Success {
		t.Fatalf("unlocked prompt failed: %+v", resp.Error)
	}
}

func TestTaskCommandsWithoutManagerAreUnsupported(t *testing.T) {
	t.Parallel()

	clientIn, records, _ := startServerWith(t, nil, nil)
	send(t, clientIn, fmt.Sprintf(`{"id":"1","type":%q}`, protocol.CmdTaskList))
	resp := awaitResponse(t, records, "1")
	if resp.Success || resp.Error == nil || resp.Error.Code != "unsupported" {
		t.Fatalf("task_list without manager = %+v, want unsupported", resp)
	}
}

func TestAbortForcesProjectTaskStop(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		forced   bool
		forceErr error
		wantCode string
	}{
		{"active task in project", true, nil, ""},
		{"no active task in project", false, nil, ""},
		{"force off failed", true, fmt.Errorf("config write failed"), "tasks_failed"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			mgr := &fakeTaskManager{forceStop: test.forced, forceErr: test.forceErr}
			clientIn, records, _ := startServerWith(t, nil, func(deps *transport.Deps) {
				deps.Tasks = mgr
			})
			send(t, clientIn, fmt.Sprintf(`{"id":"1","type":%q}`, protocol.CmdAbort))
			resp := awaitResponse(t, records, "1")
			if test.wantCode == "" {
				if !resp.Success {
					t.Fatalf("abort failed: %+v", resp.Error)
				}
			} else if resp.Success || resp.Error == nil || resp.Error.Code != test.wantCode {
				t.Fatalf("abort = %+v, want %s", resp, test.wantCode)
			}
			mgr.mu.Lock()
			defer mgr.mu.Unlock()
			if len(mgr.forceStops) != 1 || mgr.forceStops[0] == "" {
				t.Fatalf("ForceStopProject roots = %v, want one non-empty root", mgr.forceStops)
			}
		})
	}
}
