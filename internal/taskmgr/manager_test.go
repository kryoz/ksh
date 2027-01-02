package taskmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

type testEnv struct {
	manager *Manager
	store   *Store
	app     *app.App
	root    string
	global  string
	fake    *provider.Fake
	clock   *testClock
}

type testClock struct {
	now atomic.Int64
}

func (c *testClock) Now() time.Time {
	return time.UnixMilli(c.now.Load()).UTC()
}

func (c *testClock) Advance(ms int64) {
	c.now.Add(ms)
}

func newTestEnv(t *testing.T, cfg config.TasksConfig, backend provider.Provider, setup ...func(root string)) *testEnv {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	globalDir := filepath.Join(home, ".ksh")
	if err := os.MkdirAll(globalDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	globalConfig := filepath.Join(globalDir, "config.json")
	if err := os.WriteFile(globalConfig, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	root := t.TempDir()
	projectDir := filepath.Join(root, ".ksh")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatalf("MkdirAll() error = %v", err)
	}
	catalog := `{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64}]}`
	if err := os.WriteFile(filepath.Join(projectDir, "models.json"), []byte(catalog), 0o600); err != nil {
		t.Fatalf("WriteFile(models.json) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "SYSTEM.md"), []byte("Be terse.\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(SYSTEM.md) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(projectDir, "SYSTEM_HEAD.md"), []byte("Head for {{ cwd }}.\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(SYSTEM_HEAD.md) error = %v", err)
	}

	for _, fn := range setup {
		fn(root)
	}
	if backend == nil {
		backend = provider.NewFake(provider.TextTurn("done", provider.Usage{}))
	}
	var holder atomic.Pointer[Manager]
	opts := app.Options{
		Root:     root,
		Provider: backend,
		TaskControl: func() tools.TaskController {
			if m := holder.Load(); m != nil {
				return m
			}
			return nil
		},
		TaskConfigApply: func(updated config.TasksConfig) {
			if m := holder.Load(); m != nil {
				m.ApplyConfig(updated)
			}
		},
	}
	application, err := app.New(opts)
	if err != nil {
		t.Fatalf("app.New() error = %v", err)
	}
	t.Cleanup(func() { _ = application.Close() })

	registry := app.NewRegistry(opts)
	registry.Adopt(application)
	t.Cleanup(func() { _ = registry.Close() })

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	router := transport.NewRouter(ctx, root, func(life context.Context, openedRoot string) (*transport.Project, error) {
		opened, err := registry.Open(openedRoot)
		if err != nil {
			return nil, err
		}
		return &transport.Project{
			Root:       opened.Root(),
			Dispatcher: transport.NewDispatcher(transport.Deps{Agent: opened.Agent}),
			Hub:        transport.NewHub(life, opened.Agent.Events()),
		}, nil
	})
	router.Seed(&transport.Project{
		Root:       application.Root(),
		Dispatcher: transport.NewDispatcher(transport.Deps{Agent: application.Agent}),
		Hub:        transport.NewHub(ctx, application.Agent.Events()),
	})

	store, err := Open(filepath.Join(globalDir, "tasks.db"))
	if err != nil {
		t.Fatalf("Open(tasks.db) error = %v", err)
	}
	clock := &testClock{}
	clock.now.Store(1000000)
	manager, err := New(ctx, Options{
		Store:        store,
		Router:       router,
		Projects:     registry,
		GlobalConfig: globalConfig,
		Config:       cfg,
		Clock:        clock.Now,
	})
	if err != nil {
		t.Fatalf("New(manager) error = %v", err)
	}
	holder.Store(manager)
	t.Cleanup(func() { _ = manager.Close() })

	fake, _ := backend.(*provider.Fake)
	return &testEnv{manager: manager, store: store, app: application, root: root, global: globalConfig, fake: fake, clock: clock}
}

func awaitTaskStatus(t *testing.T, m *Manager, id, want string) protocol.Task {
	t.Helper()
	sub := m.Subscribe()
	defer sub.Close()
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			got, _ := m.store.Get(context.Background(), id)
			t.Fatalf("timed out waiting for %s, current = %+v", want, got)
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskUpdate {
				continue
			}
			var task protocol.Task
			if err := json.Unmarshal(ev.Data, &task); err != nil {
				t.Fatalf("decoding task_update: %v", err)
			}
			if task.ID == id && task.Status == want {
				return task
			}
		}
	}
}

func TestManagerCommonTaskSettlesToDone(t *testing.T) {
	cfg := config.TasksConfig{Enabled: true, MaxWorkers: 2, PauseReservationMs: 10000}
	env := newTestEnv(t, cfg, nil)
	ctx := context.Background()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "write tests", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	done := awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)
	if done.SessionPath == "" {
		t.Fatal("finished task has no dedicated session")
	}
	if env.manager.IsProjectLocked(env.root) {
		t.Fatal("finished task still holds the project lock")
	}
	status := env.manager.Status()
	if status.BusySlots != 0 || status.Reservations != 0 || len(status.Locks) != 0 {
		t.Fatalf("status after done = %+v", status)
	}
	report, err := env.manager.Get(ctx, task.ID)
	if err != nil || len(report.Events) < 2 {
		t.Fatalf("audit report = %+v, err = %v", report, err)
	}
	if report.Events[len(report.Events)-1].ToStatus != protocol.TaskStatusDone ||
		report.Events[len(report.Events)-1].Actor != protocol.TaskActorManager {
		t.Fatalf("last audit event = %+v", report.Events[len(report.Events)-1])
	}
}

func TestManagerStatusPoolAndLocks(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		status      string
		reservation int64
		suspended   bool
		wantSlots   int
		wantReserv  int
		wantLocks   int
	}{
		{"new holds nothing", "NEW", 0, false, 0, 0, 0},
		{"in progress holds slot and lock", "IN PROGRESS", 0, false, 1, 0, 1},
		{"active reservation holds slot", "PENDING", 2000, false, 1, 1, 1},
		{"expired reservation frees slot", "PENDING", 500, false, 0, 0, 1},
		{"suspended keeps lock only", "IN PROGRESS", 0, true, 0, 0, 1},
		{"code review holds slot", "CODE REVIEW", 0, false, 1, 0, 1},
		{"done holds nothing", "DONE", 0, false, 0, 0, 0},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openTestStore(t)
			clock := &testClock{}
			clock.now.Store(1000)
			manager := &Manager{
				store:     store,
				cfg:       config.TasksConfig{Enabled: true, MaxWorkers: 2},
				clock:     clock.Now,
				suspended: map[string]bool{},
				answers:   map[string]string{},
				resumes:   map[string]bool{},
				running:   map[string]*taskRun{},
				byRoot:    map[string]string{},
				watches:   map[string]context.CancelFunc{},
				wake:      make(chan struct{}, 1),
			}
			task, err := store.Create(ctx, "/proj/alpha", "desc", protocol.TaskTypeCoding, "", "restrained", true, false, "", "", 900)
			if err != nil {
				t.Fatalf("Create error = %v", err)
			}
			if test.suspended {
				manager.suspended[task.ID] = true
			}
			step := func(expect, to, actor string, mutate func(*protocol.Task)) {
				t.Helper()
				if _, err := store.Transition(ctx, task.ID, expect, to, actor, "fixture", mutate, 950); err != nil {
					t.Fatalf("fixture %s -> %s error = %v", expect, to, err)
				}
			}
			switch test.status {
			case "IN PROGRESS":
				step("NEW", "IN PROGRESS", "manager", nil)
			case "CODE REVIEW":
				step("NEW", "IN PROGRESS", "manager", nil)
				step("IN PROGRESS", "CODE REVIEW", "agent", nil)
			case "PENDING":
				step("NEW", "IN PROGRESS", "manager", nil)
				step("IN PROGRESS", "PENDING", "agent", func(t *protocol.Task) {
					t.PreviousStatus = "IN PROGRESS"
					t.PauseReservationUntil = test.reservation
				})
			case "DONE":
				step("NEW", "DONE", "user", nil)
			}
			got := manager.Status()
			if got.BusySlots != test.wantSlots || got.Reservations != test.wantReserv || len(got.Locks) != test.wantLocks {
				t.Fatalf("Status() = %+v, want slots=%d reservations=%d locks=%d",
					got, test.wantSlots, test.wantReserv, test.wantLocks)
			}
		})
	}
}

func TestManagerPauseAndAnswerResume(t *testing.T) {
	call := provider.ToolCall{
		ID:   "call-pending",
		Name: "task",
		Args: json.RawMessage(`{"op":"set_pending","text":"Which database?"}`),
	}
	backend := provider.NewFake(
		provider.ToolTurn("asking", call, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	)
	cfg := config.TasksConfig{Enabled: true, MaxWorkers: 1, PauseReservationMs: 5000}
	env := newTestEnv(t, cfg, backend)
	ctx := context.Background()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "choose storage", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	paused := awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusPending)
	if paused.PreviousStatus != protocol.TaskStatusInProgress || paused.PendingText != "Which database?" {
		t.Fatalf("paused task = %+v", paused)
	}
	if paused.PauseReservationUntil <= env.clock.Now().UnixMilli() {
		t.Fatalf("pause reservation missing on %+v", paused)
	}
	if status := env.manager.Status(); status.BusySlots != 1 || len(status.Locks) != 1 {
		t.Fatalf("status during reservation = %+v", status)
	}
	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{
		ID: task.ID, Action: "answer", Text: "",
	}); err == nil {
		t.Fatal("empty answer was accepted")
	}
	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{
		ID: task.ID, Action: "answer", Text: "SQLite",
	}); err != nil {
		t.Fatalf("answer error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)

	if len(backend.Calls()) < 2 {
		t.Fatalf("expected resumed prompt call, got %d", len(backend.Calls()))
	}
	last := backend.Calls()[len(backend.Calls())-1]
	found := false
	for _, msg := range last.Messages {
		if msg.Role == "user" && msg.Content == "SQLite" {
			found = true
		}
	}
	if !found {
		t.Fatalf("answer was not sent as the resume prompt: %+v", last.Messages)
	}
}

func TestManagerForceOffKeepsLocksAndRestartDoesNotAutoResume(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, nil)
	ctx := context.Background()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "long task", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusInProgress)

	status, err := env.manager.Command(ctx, protocol.TasksParams{Action: "force_off"})
	if err != nil {
		t.Fatalf("force_off error = %v", err)
	}
	if status.Enabled || status.BusySlots != 0 || len(status.Locks) != 1 {
		t.Fatalf("status after force_off = %+v", status)
	}
	stored, err := env.store.Get(ctx, task.ID)
	if err != nil || stored.Status != protocol.TaskStatusInProgress {
		t.Fatalf("force_off changed status: %+v, err = %v", stored, err)
	}
	if !env.manager.IsProjectLocked(env.root) {
		t.Fatal("force_off released the project lock")
	}

	// A second manager over the same database models a process restart.
	restarted, err := New(ctx, Options{
		Store:        env.store,
		Router:       env.manager.router,
		Projects:     env.manager.projects,
		GlobalConfig: env.global,
		Config:       config.TasksConfig{Enabled: true, MaxWorkers: 2},
		Clock:        env.clock.Now,
	})
	if err != nil {
		t.Fatalf("restart New() error = %v", err)
	}
	defer func() { _ = restarted.Close() }()
	if !restarted.IsProjectLocked(env.root) {
		t.Fatal("restart did not restore the project lock")
	}
	restartStatus := restarted.Status()
	if restartStatus.BusySlots != 0 || restartStatus.Reservations != 0 || len(restartStatus.Locks) != 1 {
		t.Fatalf("status after restart = %+v", restartStatus)
	}
	time.Sleep(100 * time.Millisecond)
	stored, err = env.store.Get(ctx, task.ID)
	if err != nil || stored.Status != protocol.TaskStatusInProgress {
		t.Fatalf("restart auto-resumed a non-final task: %+v", stored)
	}
}

func TestManagerTaskValidationBoundary(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()

	tests := []struct {
		name   string
		params protocol.TaskCreateParams
		ok     bool
	}{
		{"valid", protocol.TaskCreateParams{Project: env.root, Description: "task"}, true},
		{"missing project", protocol.TaskCreateParams{Description: "task"}, false},
		{"nonexistent project", protocol.TaskCreateParams{Project: filepath.Join(env.root, "nope"), Description: "task"}, false},
		{"empty description", protocol.TaskCreateParams{Project: env.root, Description: "  "}, false},
		{"bad type", protocol.TaskCreateParams{Project: env.root, Description: "task", Type: "bogus"}, false},
		{"bad template", protocol.TaskCreateParams{Project: env.root, Description: "task", Lang: "cobol"}, false},
		{"bad style", protocol.TaskCreateParams{Project: env.root, Description: "task", Style: "wild"}, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			_, err := env.manager.Create(ctx, test.params)
			if (err == nil) != test.ok {
				t.Fatalf("Create(%+v) error = %v, wantOK = %v", test.params, err, test.ok)
			}
		})
	}

	if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "set_workers"}); err == nil {
		t.Fatal("set_workers accepted a missing value")
	}
	workers := 3
	status, err := env.manager.Command(ctx, protocol.TasksParams{Action: "set_workers", MaxWorkers: &workers})
	if err != nil || status.MaxWorkers != 3 {
		t.Fatalf("set_workers = %+v, err = %v", status, err)
	}
	loaded, err := config.LoadTasks(env.global)
	if err != nil || loaded.MaxWorkers != 3 {
		t.Fatalf("stored config = %+v, err = %v", loaded, err)
	}
}

func TestManagerPromptAttributes(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	projectConfig := filepath.Join(env.root, ".ksh", "config.json")
	if err := os.WriteFile(projectConfig, []byte(`{"primaryProjectLang":"php","promptStyle":"creative"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}

	tests := []struct {
		name      string
		lang      string
		style     string
		wantLang  string
		wantStyle string
	}{
		{"inherit from project", "", "", "php", "creative"},
		{"explicit none and restrained", "none", "restrained", "", "restrained"},
		{"explicit template", "Go", "CREATIVE", "go", "creative"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			sub := env.manager.Subscribe()
			defer sub.Close()

			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "task", Lang: test.lang, Style: test.style,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if created.Lang != test.wantLang || created.Style != test.wantStyle {
				t.Fatalf("created = %+v, want lang %q style %q", created, test.wantLang, test.wantStyle)
			}
			report, err := env.manager.Get(ctx, created.ID)
			if err != nil || report.Task.Lang != test.wantLang || report.Task.Style != test.wantStyle {
				t.Fatalf("Get() = %+v, err = %v", report.Task, err)
			}
			deadline := time.After(5 * time.Second)
			for {
				select {
				case <-deadline:
					t.Fatal("timed out waiting for task_update")
				case ev := <-sub.Events():
					if ev.Type != protocol.EventTaskUpdate {
						continue
					}
					var updated protocol.Task
					if err := json.Unmarshal(ev.Data, &updated); err != nil {
						t.Fatalf("decoding task_update: %v", err)
					}
					if updated.ID == created.ID {
						if updated.Lang != test.wantLang || updated.Style != test.wantStyle {
							t.Fatalf("task_update = %+v, want lang %q style %q", updated, test.wantLang, test.wantStyle)
						}
						return
					}
				}
			}
		})
	}
}

func TestManagerRunAppliesTaskPromptAttributes(t *testing.T) {
	tests := []struct {
		name      string
		initial   string
		lang      string
		style     string
		wantLang  string
		wantStyle string
	}{
		{
			name:      "template and creative",
			initial:   `{"primaryProjectLang":"php","promptStyle":"restrained"}`,
			lang:      "Go",
			style:     "creative",
			wantLang:  "go",
			wantStyle: "creative",
		},
		{
			name:      "none and restrained",
			initial:   `{"primaryProjectLang":"php","promptStyle":"creative"}`,
			lang:      "none",
			style:     "restrained",
			wantLang:  "",
			wantStyle: "",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: true}, nil)
			ctx := context.Background()
			projectConfig := filepath.Join(env.root, ".ksh", "config.json")
			if err := os.WriteFile(projectConfig, []byte(test.initial), 0o600); err != nil {
				t.Fatalf("WriteFile() error = %v", err)
			}
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "task with attributes",
				Lang: test.lang, Style: test.style,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusCodeReview)

			global := filepath.Dir(env.global)
			lang, err := config.LoadPrimaryLang(filepath.Join(global, "config.json"), projectConfig)
			if err != nil || lang != test.wantLang {
				t.Fatalf("project template = %q, err = %v; want %q", lang, err, test.wantLang)
			}
			style, err := config.LoadPromptStyle(filepath.Join(global, "config.json"), projectConfig)
			if err != nil || style != test.wantStyle {
				t.Fatalf("project style = %q, err = %v; want %q", style, err, test.wantStyle)
			}
			appLang, _ := env.app.Lang()
			appStyle, _ := env.app.Style()
			if appLang != test.wantLang || appStyle != test.wantStyle {
				t.Fatalf("running project = lang %q style %q, want %q %q",
					appLang, appStyle, test.wantLang, test.wantStyle)
			}
		})
	}
}

func TestManagerTaskAdvisorOnRun(t *testing.T) {
	on, off := true, false
	tests := []struct {
		name    string
		initial bool
		model   string
		effort  string
		advisor *bool
		wantErr bool
		wantOn  bool
	}{
		{"off by default", false, "", "", nil, false, false},
		{"enable without model is refused", false, "", "", &on, true, false},
		{"enable with model", false, "demo", "low", &on, false, true},
		{"disable project advisor", true, "demo", "", &off, false, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: true}, nil)
			ctx := context.Background()
			projectConfig := filepath.Join(env.root, ".ksh", "config.json")
			if _, err := env.app.SetAdvisor(protocol.AdvisorParams{
				Enabled: test.initial, Model: test.model, ReasoningEffort: test.effort,
			}); err != nil {
				t.Fatalf("SetAdvisor() error = %v", err)
			}

			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "task with advisor", Advisor: test.advisor,
			})
			if (err != nil) != test.wantErr {
				t.Fatalf("Create() error = %v, wantErr = %v", err, test.wantErr)
			}
			if test.wantErr {
				return
			}
			if created.Advisor != test.wantOn {
				t.Fatalf("created.Advisor = %v, want %v", created.Advisor, test.wantOn)
			}
			stored, err := env.store.Get(ctx, created.ID)
			if err != nil || stored.Advisor != test.wantOn {
				t.Fatalf("stored = %+v, err = %v; want advisor %v", stored, err, test.wantOn)
			}
			awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusCodeReview)

			enabled, _, _, _, _, _, _, _, _ := env.app.AdvisorState()
			if enabled != test.wantOn {
				t.Fatalf("running advisor = %v, want %v", enabled, test.wantOn)
			}
			saved, err := config.LoadAdvisorFiles(env.global, projectConfig)
			if err != nil || saved.Enabled != test.wantOn || saved.ReasoningEffort != test.effort {
				t.Fatalf("saved advisor = %+v, err = %v; want enabled %v effort %q", saved, err, test.wantOn, test.effort)
			}
		})
	}
}

func TestManagerCommonTaskWaitsForAdvisor(t *testing.T) {
	setup := func(root string) {
		path := filepath.Join(root, ".ksh", "config.json")
		if err := os.WriteFile(path, []byte(`{"advisor":{"enabled":true,"model":"demo","reviewInterval":5}}`+"\n"), 0o600); err != nil {
			t.Fatalf("writing advisor config: %v", err)
		}
	}
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, nil, setup)
	ctx := context.Background()
	on := true
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "advisor-gated task", Type: protocol.TaskTypeCommon, Advisor: &on,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	done := awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)
	if done.Advisor != true {
		t.Fatalf("done task advisor = %v, want true", done.Advisor)
	}
}

func TestManagerAdvisorWaitingAnnouncedBeforeDone(t *testing.T) {
	setup := func(root string) {
		path := filepath.Join(root, ".ksh", "config.json")
		if err := os.WriteFile(path, []byte(`{"advisor":{"enabled":true,"model":"demo","reviewInterval":5}}`+"\n"), 0o600); err != nil {
			t.Fatalf("writing advisor config: %v", err)
		}
	}
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, nil, setup)
	ctx := context.Background()
	sub, err := env.manager.router.Subscribe(env.root)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer sub.Close()
	on := true
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "advisor-gated task", Type: protocol.TaskTypeCommon, Advisor: &on,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)
	var waits []bool
	deadline := time.After(2 * time.Second)
	for len(waits) < 2 {
		select {
		case event := <-sub.Events():
			if event.Type != protocol.EventAdvisorWaiting {
				continue
			}
			var data protocol.AdvisorWaitingData
			if err := json.Unmarshal(event.Data, &data); err != nil {
				t.Fatalf("advisor_waiting data: %v", err)
			}
			waits = append(waits, data.Waiting)
		case <-deadline:
			t.Fatalf("advisor_waiting events = %v, want [true false]", waits)
		}
	}
	if len(waits) != 2 || waits[0] != true || waits[1] != false {
		t.Fatalf("advisor_waiting = %v, want [true false]", waits)
	}
}

func TestManagerTaskAdvisorEdit(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	on := true
	off := false
	if _, err := env.app.SetAdvisor(protocol.AdvisorParams{Model: "demo"}); err != nil {
		t.Fatalf("SetAdvisor() error = %v", err)
	}

	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "task", Advisor: &on,
	})
	if err != nil || !created.Advisor {
		t.Fatalf("Create() = %+v, err = %v; want advisor on", created, err)
	}
	kept, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "task",
	})
	if err != nil || !kept.Advisor {
		t.Fatalf("Edit() without advisor = %+v, err = %v; want advisor kept", kept, err)
	}
	changed, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "task", Advisor: &off,
	})
	if err != nil || changed.Advisor {
		t.Fatalf("Edit() with advisor off = %+v, err = %v", changed, err)
	}
	stored, err := env.store.Get(ctx, created.ID)
	if err != nil || stored.Advisor {
		t.Fatalf("stored = %+v, err = %v; want advisor off", stored, err)
	}
}

func TestManagerTaskAdvisorRejectsModelOutsideCatalog(t *testing.T) {
	on := true
	setup := func(root string) {
		path := filepath.Join(root, ".ksh", "config.json")
		if err := os.WriteFile(path, []byte(`{"advisor":{"model":"missing"}}`+"\n"), 0o600); err != nil {
			t.Fatalf("writing project config: %v", err)
		}
	}
	tests := []struct {
		name string
		edit bool
	}{
		{"create", false},
		{"edit", true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil, setup)
			ctx := context.Background()
			if test.edit {
				created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
					Project: env.root, Description: "task",
				})
				if err != nil {
					t.Fatalf("Create() error = %v", err)
				}
				if _, err := env.manager.Edit(ctx, protocol.TaskEditParams{
					ID: created.ID, Project: env.root, Description: "task", Advisor: &on,
				}); err == nil || !strings.Contains(err.Error(), "not in the catalog") {
					t.Fatalf("Edit() error = %v, want unknown advisor model", err)
				}
				return
			}
			if _, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "task", Advisor: &on,
			}); err == nil || !strings.Contains(err.Error(), "not in the catalog") {
				t.Fatalf("Create() error = %v, want unknown advisor model", err)
			}
		})
	}
}

func twoModelCatalog(root string) {
	catalog := `{"default":"demo","models":[{"id":"demo","provider":"fake","contextWindow":4096,"maxOutput":64},{"id":"strong","provider":"fake","contextWindow":4096,"maxOutput":64},{"id":"noreason","provider":"fake","contextWindow":4096,"maxOutput":64,"reasoning":false}]}`
	if err := os.WriteFile(filepath.Join(root, ".ksh", "models.json"), []byte(catalog), 0o600); err != nil {
		panic(err)
	}
}

func TestManagerTaskModelOverrideValidation(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil, twoModelCatalog)
	ctx := context.Background()
	tests := []struct {
		name        string
		model       string
		effort      string
		wantErrPart string
	}{
		{"no override", "", "", ""},
		{"known model and effort", "strong", "high", ""},
		{"effort only", "", "low", ""},
		{"unknown model", "missing", "", "not in the catalog"},
		{"unknown effort", "strong", "turbo", "unknown reasoning effort"},
		{"effort on reasoning-off model", "noreason", "high", "reasoning is switched off"},
		{"effort only on reasoning-off default is fine", "", "high", ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "model override", Model: test.model, ReasoningEffort: test.effort,
			})
			if test.wantErrPart != "" {
				if err == nil || !strings.Contains(err.Error(), test.wantErrPart) {
					t.Fatalf("Create() error = %v, want %q", err, test.wantErrPart)
				}
				return
			}
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if created.Model != test.model || created.ReasoningEffort != test.effort {
				t.Fatalf("created override = %q/%q, want %q/%q", created.Model, created.ReasoningEffort, test.model, test.effort)
			}
			stored, err := env.store.Get(ctx, created.ID)
			if err != nil || stored.Model != test.model || stored.ReasoningEffort != test.effort {
				t.Fatalf("stored override = %+v, err = %v", stored, err)
			}
		})
	}
}

func TestManagerTaskModelOverrideEdit(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil, twoModelCatalog)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "task", Model: "strong", ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	kept, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "task",
	})
	if err != nil || kept.Model != "strong" || kept.ReasoningEffort != "high" {
		t.Fatalf("Edit() without override = %+v, err = %v; want override kept", kept, err)
	}
	clearModel, clearEffort := "", ""
	changed, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "task", Model: &clearModel, ReasoningEffort: &clearEffort,
	})
	if err != nil || changed.Model != "" || changed.ReasoningEffort != "" {
		t.Fatalf("Edit() clearing override = %+v, err = %v; want override cleared", changed, err)
	}
}

func TestManagerTaskModelOverrideAppliesOnRun(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 1}, nil, twoModelCatalog)
	ctx := context.Background()
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "run on strong", Type: protocol.TaskTypeCommon,
		Model: "strong", ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone)
	if got := env.app.Agent.Model(); got.ID != "strong" || got.ReasoningEffort != "high" {
		t.Fatalf("running model = %+v, want strong/high", got)
	}
}

func TestManagerTaskModelOverrideRestoredForNextTask(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 1}, nil, twoModelCatalog)
	ctx := context.Background()
	overridden, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "run on strong", Type: protocol.TaskTypeCommon,
		Model: "strong", ReasoningEffort: "high",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, overridden.ID, protocol.TaskStatusDone)
	plain, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "run on default", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, plain.ID, protocol.TaskStatusDone)
	if got := env.app.Agent.Model(); got.ID != "demo" || got.ReasoningEffort != "" {
		t.Fatalf("running model = %+v, want demo with no effort after a plain task", got)
	}
	// NewSession carries the previous override into the fresh session file,
	// so the restore must also leave the session's last model entry on demo,
	// or a later resume would reopen it on the override.
	if got := env.app.Agent.Session().Model(); got != "demo" {
		t.Fatalf("session model = %q, want demo", got)
	}
}

func TestManagerStartsNewTasksFIFO(t *testing.T) {
	backend := provider.NewFake(provider.TextTurn("done", provider.Usage{}))
	backend.Gate = make(chan struct{})
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, backend)
	// Keep the first turn parked so the single worker cannot start the next task.
	release := make(chan struct{})
	go func() { <-release; <-backend.Gate }()
	t.Cleanup(func() { close(release) })
	ctx := context.Background()
	oldest, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "oldest", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create(oldest) error = %v", err)
	}
	env.clock.Advance(1000)
	newest, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "newest", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create(newest) error = %v", err)
	}
	env.manager.ApplyConfig(config.TasksConfig{Enabled: true, MaxWorkers: 1})
	awaitTaskStatus(t, env.manager, oldest.ID, protocol.TaskStatusInProgress)

	waiting, err := env.manager.store.Get(ctx, newest.ID)
	if err != nil || waiting.Status != protocol.TaskStatusNew {
		t.Fatalf("newer task = %+v, err = %v; want NEW", waiting, err)
	}
	page, err := env.manager.List(ctx, protocol.TaskListParams{})
	if err != nil || len(page.Tasks) != 2 || page.Tasks[0].ID != newest.ID {
		t.Fatalf("task_list = %+v, err = %v; want newest first on the board", page, err)
	}
}

func TestManagerEditNewTask(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	projectConfig := filepath.Join(env.root, ".ksh", "config.json")
	if err := os.WriteFile(projectConfig, []byte(`{"primaryProjectLang":"php","promptStyle":"creative"}`), 0o600); err != nil {
		t.Fatalf("WriteFile() error = %v", err)
	}
	other := t.TempDir()

	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "original", Type: protocol.TaskTypeCommon, Lang: "none", Style: "restrained",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	sub := env.manager.Subscribe()
	defer sub.Close()
	env.clock.Advance(500)
	edited, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: other, Description: "revised", Type: protocol.TaskTypeCoding, Lang: "go", Style: "creative",
	})
	if err != nil {
		t.Fatalf("Edit() error = %v", err)
	}
	if edited.Project != other || edited.Description != "revised" || edited.Type != protocol.TaskTypeCoding ||
		edited.Lang != "go" || edited.Style != "creative" || edited.Status != protocol.TaskStatusNew {
		t.Fatalf("edited task = %+v", edited)
	}
	if edited.CreatedAt != created.CreatedAt || edited.UpdatedAt != env.clock.Now().UnixMilli() {
		t.Fatalf("timestamps = %d/%d, want %d/%d", edited.CreatedAt, edited.UpdatedAt, created.CreatedAt, env.clock.Now().UnixMilli())
	}

	var published protocol.Task
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for task_update of edit")
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskUpdate {
				continue
			}
			if err := json.Unmarshal(ev.Data, &published); err != nil {
				t.Fatalf("decoding task_update: %v", err)
			}
			if published.ID == created.ID && published.UpdatedAt == edited.UpdatedAt {
				goto gotUpdate
			}
		}
	}
gotUpdate:
	if published.Description != "revised" || published.Project != other {
		t.Fatalf("task_update = %+v", published)
	}

	report, err := env.manager.Get(ctx, created.ID)
	if err != nil || len(report.Events) != 1 || report.Events[0].Reason != "edited" ||
		report.Events[0].Actor != protocol.TaskActorUser {
		t.Fatalf("audit events = %+v, err = %v", report.Events, err)
	}

	// Empty lang and style re-inherit from the target project on edit, as on create.
	inherited, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "inherited", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Edit() inheriting error = %v", err)
	}
	if inherited.Lang != "php" || inherited.Style != "creative" {
		t.Fatalf("inherited task = %+v, want php/creative", inherited)
	}

	bad := []struct {
		name   string
		params protocol.TaskEditParams
	}{
		{"unknown id", protocol.TaskEditParams{ID: "nope", Project: env.root, Description: "x"}},
		{"missing project", protocol.TaskEditParams{ID: created.ID, Description: "x"}},
		{"nonexistent project", protocol.TaskEditParams{ID: created.ID, Project: filepath.Join(env.root, "nope"), Description: "x"}},
		{"empty description", protocol.TaskEditParams{ID: created.ID, Project: env.root, Description: "  "}},
		{"bad type", protocol.TaskEditParams{ID: created.ID, Project: env.root, Description: "x", Type: "bogus"}},
		{"bad template", protocol.TaskEditParams{ID: created.ID, Project: env.root, Description: "x", Lang: "cobol"}},
		{"bad style", protocol.TaskEditParams{ID: created.ID, Project: env.root, Description: "x", Style: "wild"}},
	}
	for _, test := range bad {
		t.Run(test.name, func(t *testing.T) {
			if _, err := env.manager.Edit(ctx, test.params); err == nil {
				t.Fatal("invalid edit was accepted")
			}
		})
	}
	stored, err := env.store.Get(ctx, created.ID)
	if err != nil || stored.Description != "inherited" || stored.Project != env.root {
		t.Fatalf("invalid edits changed the task: %+v, err = %v", stored, err)
	}

	if _, err := env.store.Transition(ctx, created.ID, protocol.TaskStatusNew, protocol.TaskStatusDone,
		protocol.TaskActorUser, "closed", nil, env.clock.Now().UnixMilli()); err != nil {
		t.Fatalf("fixture transition error = %v", err)
	}
	if _, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: created.ID, Project: env.root, Description: "too late",
	}); err == nil {
		t.Fatal("edit of a non-NEW task was accepted")
	}
}
func TestManagerCodingTaskEntersCodeReview(t *testing.T) {
	tests := []struct {
		name        string
		reviewActor string
		turns       [][]provider.Event
		wantSummary string
	}{
		{
			name:        "coding turn settles without tool call",
			reviewActor: protocol.TaskActorManager,
			wantSummary: "coding done",
			turns: [][]provider.Event{
				provider.TextTurn("coding done", provider.Usage{}),
				provider.TextTurn("review done", provider.Usage{}),
			},
		},
		{
			name:        "agent requests review explicitly",
			reviewActor: protocol.TaskActorAgent,
			wantSummary: "coding done",
			turns: [][]provider.Event{
				provider.ToolTurn("handing off", provider.ToolCall{
					ID: "call-review", Name: "task", Args: json.RawMessage(`{"op":"set_code_review"}`),
				}, provider.Usage{}),
				provider.TextTurn("coding done", provider.Usage{}),
				provider.TextTurn("review done", provider.Usage{}),
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2, PauseReservationMs: 5000},
				provider.NewFake(test.turns...))
			ctx := context.Background()
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "implement feature", Type: protocol.TaskTypeCoding,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			done := awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
			if done.SessionPath == "" || done.ReviewSessionPath == "" || done.ReviewSessionPath == done.SessionPath {
				t.Fatalf("expected distinct coding and review sessions: %+v", done)
			}

			calls := env.fake.Calls()
			if len(calls) < 2 {
				t.Fatalf("expected coding and review prompts, got %d calls", len(calls))
			}
			last := calls[len(calls)-1]
			wantPrompt := reviewPrompt + "\n\nИтог проведенной работы был следующим:\n" + test.wantSummary
			found := false
			for _, msg := range last.Messages {
				if msg.Role == "user" && strings.Contains(msg.Content, wantPrompt) {
					found = true
				}
			}
			if !found {
				t.Fatalf("review prompt with coding summary was not sent: %+v", last.Messages)
			}

			reviewReason := ""
			if test.reviewActor == protocol.TaskActorManager {
				reviewReason = "coding session settled"
			}
			report, err := env.manager.Get(ctx, created.ID)
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			want := []struct {
				actor  string
				from   string
				to     string
				reason string
			}{
				{protocol.TaskActorManager, protocol.TaskStatusNew, protocol.TaskStatusInProgress, "auto start"},
				{test.reviewActor, protocol.TaskStatusInProgress, protocol.TaskStatusCodeReview, reviewReason},
				{protocol.TaskActorManager, protocol.TaskStatusCodeReview, protocol.TaskStatusCodeReview, "starting code review"},
				{protocol.TaskActorManager, protocol.TaskStatusCodeReview, protocol.TaskStatusDone, "code review settled"},
			}
			if len(report.Events) != len(want) {
				t.Fatalf("audit events = %+v, want %d", report.Events, len(want))
			}
			for i, step := range want {
				got := report.Events[i]
				if got.Actor != step.actor || got.FromStatus != step.from || got.ToStatus != step.to || got.Reason != step.reason {
					t.Fatalf("audit event %d = %+v, want %+v", i, got, step)
				}
			}
			if env.manager.IsProjectLocked(env.root) {
				t.Fatal("finished task still holds the project lock")
			}
		})
	}
}

func TestReviewPromptWithSummary(t *testing.T) {
	tests := []struct {
		name     string
		messages []provider.Message
		want     string
	}{
		{
			name:     "no messages",
			messages: nil,
			want:     reviewPrompt,
		},
		{
			name: "last assistant message with text",
			messages: []provider.Message{
				{Role: "user", Content: "implement feature"},
				{Role: "assistant", Content: "starting work"},
				{Role: "tool", Content: "ok"},
				{Role: "assistant", Content: "  implemented feature  "},
			},
			want: reviewPrompt + "\n\nИтог проведенной работы был следующим:\nimplemented feature",
		},
		{
			name: "falls back to earlier assistant with text",
			messages: []provider.Message{
				{Role: "assistant", Content: "working"},
				{Role: "assistant", Content: "   "},
			},
			want: reviewPrompt + "\n\nИтог проведенной работы был следующим:\nworking",
		},
		{
			name: "no assistant text",
			messages: []provider.Message{
				{Role: "user", Content: "implement feature"},
				{Role: "assistant", Content: "   "},
			},
			want: reviewPrompt,
		},
		{
			name: "long summary is truncated",
			messages: []provider.Message{
				{Role: provider.RoleAssistant, Content: strings.Repeat("а", reviewSummaryMaxRunes+50)},
			},
			want: reviewPrompt + "\n\nИтог проведенной работы был следующим:\n" +
				strings.Repeat("а", reviewSummaryMaxRunes) + "\n... (summary truncated)",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := reviewPromptWithSummary(test.messages); got != test.want {
				t.Fatalf("reviewPromptWithSummary() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestManagerSettledWhileRunContinuesKeepsCodingTask(t *testing.T) {
	fake := provider.NewFake(
		provider.TextTurn("coding done", provider.Usage{}),
		provider.TextTurn("review done", provider.Usage{}),
	)
	fake.Gate = make(chan struct{})
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "implement feature", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for !env.app.Agent.Running() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !env.app.Agent.Running() {
		t.Fatal("coding turn did not start")
	}
	if !env.manager.onSettled(ctx, created.ID, env.root, env.app) {
		t.Fatal("onSettled stopped watching while the run was still going")
	}
	current, err := env.store.Get(ctx, created.ID)
	if err != nil || current.Status != protocol.TaskStatusInProgress {
		t.Fatalf("settled event during a running turn changed status: %+v, err = %v", current, err)
	}
	<-fake.Gate
	<-fake.Gate
	awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
}

func TestManagerPauseReservationSurvivesSettlement(t *testing.T) {
	call := provider.ToolCall{
		ID:   "call-pending-settled",
		Name: "task",
		Args: json.RawMessage(`{"op":"set_pending","text":"Which database?"}`),
	}
	backend := provider.NewFake(
		provider.ToolTurn("asking", call, provider.Usage{}),
		provider.TextTurn("done", provider.Usage{}),
	)
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 1, PauseReservationMs: 5000}, backend)
	ctx := context.Background()
	settled, err := env.manager.router.Subscribe(env.root)
	if err != nil {
		t.Fatalf("Subscribe() error = %v", err)
	}
	defer settled.Close()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "choose storage", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusPending)

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("agent did not settle after pause")
		case event := <-settled.Events():
			if event.Type != protocol.EventAgentSettled {
				continue
			}
			// The watcher processes its own copy of the settled event next.
			time.Sleep(100 * time.Millisecond)
			status := env.manager.Status()
			if status.BusySlots != 1 || status.Reservations != 1 || len(status.Locks) != 1 {
				t.Fatalf("status after settlement = %+v, want one reserved slot and lock", status)
			}
			return
		}
	}
}

func TestManagerAnswerKeepsUpdateOrder(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 1, PauseReservationMs: 5000}, nil)
	ctx := context.Background()
	created, err := env.store.Create(ctx, env.root, "choose storage", protocol.TaskTypeCommon, "", "restrained", false, false, "", "", env.clock.Now().UnixMilli())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := env.store.Transition(ctx, created.ID, protocol.TaskStatusNew,
		protocol.TaskStatusInProgress, protocol.TaskActorManager, "fixture", nil, env.clock.Now().UnixMilli()); err != nil {
		t.Fatalf("start fixture error = %v", err)
	}
	if _, err := env.store.Transition(ctx, created.ID, protocol.TaskStatusInProgress,
		protocol.TaskStatusPending, protocol.TaskActorUser, "need input", func(t *protocol.Task) {
			t.PreviousStatus = protocol.TaskStatusInProgress
			t.PendingText = "need input"
			t.PauseReservationUntil = env.clock.Now().UnixMilli() + 5000
		}, env.clock.Now().UnixMilli()); err != nil {
		t.Fatalf("pause fixture error = %v", err)
	}

	sub := env.manager.Subscribe()
	defer sub.Close()
	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{
		ID: created.ID, Action: "answer", Text: "SQLite",
	}); err != nil {
		t.Fatalf("Transition(answer) error = %v", err)
	}

	seenNonPending := false
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("timed out waiting for resume updates")
		case event := <-sub.Events():
			if event.Type != protocol.EventTaskUpdate {
				continue
			}
			var snapshot protocol.Task
			if err := json.Unmarshal(event.Data, &snapshot); err != nil || snapshot.ID != created.ID {
				continue
			}
			if snapshot.Status == protocol.TaskStatusPending && seenNonPending {
				t.Fatalf("stale PENDING update published after resume: %+v", snapshot)
			}
			if snapshot.Status != protocol.TaskStatusPending {
				seenNonPending = true
			}
			if seenNonPending && snapshot.Status == protocol.TaskStatusDone {
				return
			}
		}
	}
}

func boolPtr(v bool) *bool { return &v }

func initTestGitRepo(t *testing.T, root string) {
	t.Helper()
	run := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init", "-q")
	run("config", "user.name", "ksh test")
	run("config", "user.email", "ksh@test.local")
	run("add", ".")
	run("commit", "-q", "-m", "initial")
}

func TestManagerCommitOnDoneDefaultAndEdit(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()

	tests := []struct {
		name  string
		typ   string
		given *bool
		want  bool
	}{
		{"coding defaults to on", protocol.TaskTypeCoding, nil, true},
		{"common defaults to off", protocol.TaskTypeCommon, nil, false},
		{"coding explicit off", protocol.TaskTypeCoding, boolPtr(false), false},
		{"common explicit on", protocol.TaskTypeCommon, boolPtr(true), true},
	}
	var coding *protocol.Task
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: test.name, Type: test.typ, CommitOnDone: test.given,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if created.CommitOnDone != test.want {
				t.Fatalf("created.CommitOnDone = %v, want %v", created.CommitOnDone, test.want)
			}
			stored, err := env.store.Get(ctx, created.ID)
			if err != nil || stored.CommitOnDone != test.want {
				t.Fatalf("stored task = %+v, err = %v, want CommitOnDone = %v", stored, err, test.want)
			}
			if test.typ == protocol.TaskTypeCoding && test.given == nil {
				coding = created
			}
		})
	}

	edited, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: coding.ID, Project: env.root, Description: "no commit", CommitOnDone: boolPtr(false),
	})
	if err != nil || edited.CommitOnDone {
		t.Fatalf("Edit(explicit false) = %+v, err = %v", edited, err)
	}
	kept, err := env.manager.Edit(ctx, protocol.TaskEditParams{
		ID: coding.ID, Project: env.root, Description: "still no commit",
	})
	if err != nil || kept.CommitOnDone {
		t.Fatalf("Edit(omitted) = %+v, err = %v, want false preserved", kept, err)
	}
}

func TestManagerAutoCommitAfterCodeReview(t *testing.T) {
	tests := []struct {
		name          string
		commitOnDone  *bool
		manualApprove bool
		gitRepo       bool
		wantCommit    bool
	}{
		{"default coding commits", nil, false, true, true},
		{"opted out does not commit", boolPtr(false), false, true, false},
		{"manual approve commits", nil, true, true, true},
		{"no git checkout does nothing", nil, false, false, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, nil)
			ctx := context.Background()
			if test.gitRepo {
				initTestGitRepo(t, env.root)
				if err := os.WriteFile(filepath.Join(env.root, "feature.txt"), []byte("new feature\n"), 0o600); err != nil {
					t.Fatalf("WriteFile(feature.txt) error = %v", err)
				}
			}
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: test.name, CommitOnDone: test.commitOnDone,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if test.manualApprove {
				awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusCodeReview)
				approved, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{
					ID: created.ID, Action: "approve",
				})
				if err != nil {
					t.Fatalf("Transition(approve) error = %v", err)
				}
				if approved.Status != protocol.TaskStatusDone {
					t.Fatalf("approved task = %+v, want DONE", approved)
				}
			} else {
				awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
			}
			if !test.gitRepo {
				return
			}
			subject := func() string {
				out, err := exec.Command("git", "-C", env.root, "log", "-1", "--pretty=%s").Output()
				if err != nil {
					t.Fatalf("git log: %v", err)
				}
				return strings.TrimSpace(string(out))
			}
			clean := func() bool {
				out, err := exec.Command("git", "-C", env.root, "status", "--porcelain").Output()
				return err == nil && strings.TrimSpace(string(out)) == ""
			}
			if test.wantCommit {
				deadline := time.Now().Add(3 * time.Second)
				for !strings.Contains(subject(), "task #"+created.ID) && time.Now().Before(deadline) {
					time.Sleep(10 * time.Millisecond)
				}
				if got := subject(); !strings.Contains(got, "task #"+created.ID) {
					t.Fatalf("commit subject = %q, want task #%s", got, created.ID)
				}
				if !clean() {
					t.Fatal("working tree was not committed")
				}
				return
			}
			time.Sleep(200 * time.Millisecond)
			if got := subject(); got != "initial" {
				t.Fatalf("unexpected commit subject = %q", got)
			}
			if _, err := os.Stat(filepath.Join(env.root, "feature.txt")); err != nil {
				t.Fatalf("feature.txt was removed by a commit: %v", err)
			}
		})
	}
}

func TestManagerCommitHoldsProjectLock(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	root := env.root
	initTestGitRepo(t, root)
	signals := t.TempDir()
	marker := filepath.Join(signals, "hook-started")
	release := filepath.Join(signals, "hook-release")
	hook := fmt.Sprintf("#!/bin/sh\ntouch %q\nwhile [ ! -f %q ]; do sleep 0.01; done\n", marker, release)
	if err := os.WriteFile(filepath.Join(root, ".git", "hooks", "pre-commit"), []byte(hook), 0o700); err != nil {
		t.Fatalf("WriteFile(pre-commit) error = %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "feature.txt"), []byte("new feature\n"), 0o600); err != nil {
		t.Fatalf("WriteFile(feature.txt) error = %v", err)
	}
	t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })

	task := &protocol.Task{ID: "task-1", Project: root, Description: "add feature", CommitOnDone: true}
	done := make(chan struct{})
	go func() {
		env.manager.beginCommit(root)
		env.manager.commitTaskLocked(task)
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("pre-commit hook did not run")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !env.manager.IsProjectLocked(root) {
		t.Error("project is not locked while commit is running")
	}
	status := env.manager.Status()
	locked := false
	for _, path := range status.Locks {
		if path == root {
			locked = true
		}
	}
	if !locked {
		t.Errorf("tasks status locks = %v, want %s", status.Locks, root)
	}
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatalf("WriteFile(release) error = %v", err)
	}
	<-done
	if env.manager.IsProjectLocked(root) {
		t.Error("project lock was not released after commit")
	}
	if locked := env.manager.Status().Locks; len(locked) != 0 {
		t.Errorf("tasks status locks after commit = %v, want none", locked)
	}
}

func TestManagerCommitOnDoneNoChanges(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	initTestGitRepo(t, env.root)
	task := &protocol.Task{ID: "task-1", Project: env.root, Description: "noop", CommitOnDone: true}
	env.manager.beginCommit(env.root)
	env.manager.commitTaskLocked(task)
	out, err := exec.Command("git", "-C", env.root, "log", "-1", "--pretty=%s").Output()
	if err != nil {
		t.Fatalf("git log: %v", err)
	}
	if got := strings.TrimSpace(string(out)); got != "initial" {
		t.Fatalf("commit subject = %q, want initial", got)
	}
}

func TestManagerCommitExcludesKshState(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, provider.NewFake())
	initTestGitRepo(t, env.root)
	files := map[string]string{
		"feature.txt":            "new feature\n",
		".ksh/config.json":       "{}\n",
		".ksh/memory/core.md":    "private memory note\n",
		".ksh/sessions/old.json": "old transcript\n",
	}
	for name, body := range files {
		path := filepath.Join(env.root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("MkdirAll(%s): %v", name, err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatalf("WriteFile(%s): %v", name, err)
		}
	}

	task := &protocol.Task{ID: "task-1", Project: env.root, Description: "\n  \n", CommitOnDone: true}
	env.manager.beginCommit(env.root)
	env.manager.commitTaskLocked(task)

	out, err := exec.Command("git", "-C", env.root, "show", "--pretty=format:%s", "--name-only", "HEAD").CombinedOutput()
	if err != nil {
		t.Fatalf("git show: %v: %s", err, out)
	}
	commit := string(out)
	if !strings.HasPrefix(commit, "task #task-1\n") {
		t.Fatalf("commit header = %q, want task #task-1 without an empty subject", commit)
	}
	for _, want := range []string{"feature.txt", ".ksh/config.json"} {
		if !strings.Contains(commit, want) {
			t.Errorf("commit is missing %s:\n%s", want, commit)
		}
	}
	for _, unwanted := range []string{".ksh/memory/core.md", ".ksh/sessions/old.json"} {
		if strings.Contains(commit, unwanted) {
			t.Errorf("commit contains harness state %s:\n%s", unwanted, commit)
		}
		if _, err := os.Stat(filepath.Join(env.root, unwanted)); err != nil {
			t.Errorf("harness state %s was removed: %v", unwanted, err)
		}
	}
}

type commitMessageProvider struct {
	*provider.Fake
	mu       sync.Mutex
	messages []string
	requests []provider.Request
}

func (p *commitMessageProvider) Stream(ctx context.Context, req provider.Request) (<-chan provider.Event, error) {
	if req.System != commitMessageSystem {
		return p.Fake.Stream(ctx, req)
	}
	p.mu.Lock()
	message := ""
	if len(p.messages) > 0 {
		message = p.messages[0]
		p.messages = p.messages[1:]
	}
	p.requests = append(p.requests, req)
	p.mu.Unlock()
	return provider.NewFake(provider.TextTurn(message, provider.Usage{})).Stream(ctx, req)
}

func TestManagerAutoCommitMessageFromProvider(t *testing.T) {
	tests := []struct {
		name    string
		message string
		want    string
	}{
		{"generated subject", "feat: add staged feature file", "feat: add staged feature file"},
		{"fenced subject", "```\nfeat: add staged feature file\n```", "feat: add staged feature file"},
		{"quoted subject", "\"fix: normalize input\"", "fix: normalize input"},
		{"labeled subject", "Subject: docs: update readme", "docs: update readme"},
		{"empty response falls back", "", "task #task-1: add feature"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			backend := &commitMessageProvider{
				Fake:     provider.NewFake(provider.TextTurn("done", provider.Usage{})),
				messages: []string{test.message},
			}
			env := newTestEnv(t, config.TasksConfig{Enabled: false}, backend)
			initTestGitRepo(t, env.root)
			if err := os.WriteFile(filepath.Join(env.root, "feature.txt"), []byte("new feature\n"), 0o600); err != nil {
				t.Fatalf("WriteFile(feature.txt): %v", err)
			}
			task := &protocol.Task{ID: "task-1", Project: env.root, Description: "add feature", CommitOnDone: true}
			env.manager.beginCommit(env.root)
			env.manager.commitTaskLocked(task)

			out, err := exec.Command("git", "-C", env.root, "log", "-1", "--pretty=%s").Output()
			if err != nil {
				t.Fatalf("git log: %v", err)
			}
			if got := strings.TrimSpace(string(out)); got != test.want {
				t.Fatalf("commit subject = %q, want %q", got, test.want)
			}
			if test.message == "" {
				return
			}
			backend.mu.Lock()
			requests := append([]provider.Request(nil), backend.requests...)
			backend.mu.Unlock()
			if len(requests) != 1 {
				t.Fatalf("commit message requests = %d, want 1", len(requests))
			}
			req := requests[0]
			if req.Model != env.app.Model() {
				t.Errorf("commit model = %+v, want %+v", req.Model, env.app.Model())
			}
			if req.MaxTokens != commitMessageMaxTokens || len(req.Tools) != 0 {
				t.Errorf("commit request = tokens %d, tools %d; want %d, 0", req.MaxTokens, len(req.Tools), commitMessageMaxTokens)
			}
			if len(req.Messages) != 1 || req.Messages[0].Role != provider.RoleUser {
				t.Fatalf("commit messages = %+v, want one user message", req.Messages)
			}
			user := req.Messages[0].Content
			for _, want := range []string{"task-1", "add feature", "feature.txt", "+new feature"} {
				if !strings.Contains(user, want) {
					t.Errorf("commit prompt is missing %q:\n%s", want, user)
				}
			}
		})
	}
}

func TestCleanCommitSubject(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{"plain", "  feat: add cache  \n\nbody line\n", "feat: add cache"},
		{"fenced", "```\nfix: trim input\n```\n", "fix: trim input"},
		{"quoted", "'docs: update guide'", "docs: update guide"},
		{"labeled", "Commit message: refactor parser", "refactor parser"},
		{"whitespace", "feat:\tadd   spaces ", "feat: add spaces"},
		{"empty", "  \n```\n", ""},
		{"long", strings.Repeat("a", commitSubjectMaxRunes+20), strings.Repeat("a", commitSubjectMaxRunes)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := cleanCommitSubject(test.raw); got != test.want {
				t.Fatalf("cleanCommitSubject(%q) = %q, want %q", test.raw, got, test.want)
			}
		})
	}
}

func TestManagerManualStartWhenAutoOff(t *testing.T) {
	cfg := config.TasksConfig{Enabled: false, MaxWorkers: 2, PauseReservationMs: 10000}
	env := newTestEnv(t, cfg, nil)
	ctx := context.Background()

	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "write docs", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	started, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{ID: task.ID, Action: "start"})
	if err != nil {
		t.Fatalf("Transition(start) error = %v", err)
	}
	if started.Status != protocol.TaskStatusInProgress || started.SessionPath == "" {
		t.Fatalf("started task = %+v, want IN PROGRESS with a dedicated session", started)
	}
	report, err := env.manager.Get(ctx, task.ID)
	if err != nil || len(report.Events) != 1 {
		t.Fatalf("audit report = %+v, err = %v", report, err)
	}
	ev := report.Events[0]
	if ev.ToStatus != protocol.TaskStatusInProgress || ev.Actor != protocol.TaskActorUser || ev.Reason != "manual start" {
		t.Fatalf("start audit event = %+v", ev)
	}
	if done := awaitTaskStatus(t, env.manager, task.ID, protocol.TaskStatusDone); done.SessionPath != started.SessionPath {
		t.Fatalf("finished session = %q, want %q", done.SessionPath, started.SessionPath)
	}
	if env.manager.IsProjectLocked(env.root) {
		t.Fatal("finished manual task still holds the project lock")
	}
}

func TestManagerManualStartGuards(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		enabled bool
		busy    bool
		wantErr string
	}{
		{"auto mode on", true, false, "automatic mode off"},
		{"no free slot", false, true, "no free slot"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := openTestStore(t)
			clock := &testClock{}
			clock.now.Store(1000)
			manager := &Manager{
				store:      store,
				cfg:        config.TasksConfig{Enabled: test.enabled, MaxWorkers: 1},
				clock:      clock.Now,
				ctx:        ctx,
				suspended:  map[string]bool{},
				answers:    map[string]string{},
				resumes:    map[string]bool{},
				running:    map[string]*taskRun{},
				byRoot:     map[string]string{},
				committing: map[string]int{},
				watches:    map[string]context.CancelFunc{},
			}
			task, err := store.Create(ctx, "/proj", "queued", protocol.TaskTypeCommon, "", "", false, false, "", "", 1000)
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if test.busy {
				blocker, err := store.Create(ctx, "/other", "running", protocol.TaskTypeCommon, "", "", false, false, "", "", 1000)
				if err != nil {
					t.Fatalf("Create(blocker) error = %v", err)
				}
				if _, err := store.Transition(ctx, blocker.ID, protocol.TaskStatusNew,
					protocol.TaskStatusInProgress, protocol.TaskActorManager, "auto start", nil, 1000); err != nil {
					t.Fatalf("Transition(blocker) error = %v", err)
				}
			}
			_, err = manager.Transition(ctx, protocol.TaskTransitionParams{ID: task.ID, Action: "start"})
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Transition(start) error = %v, want %q", err, test.wantErr)
			}
			got, err := store.Get(ctx, task.ID)
			if err != nil || got.Status != protocol.TaskStatusNew {
				t.Fatalf("task after refused start = %+v, err = %v", got, err)
			}
		})
	}
}

type delayedProjects struct {
	inner ProjectProvider
	delay time.Duration
}

func (p delayedProjects) Open(root string) (*app.App, error) {
	time.Sleep(p.delay)
	return p.inner.Open(root)
}

func TestManagerManualStartSerializesSlotChecks(t *testing.T) {
	fake := provider.NewFake(provider.TextTurn("done", provider.Usage{}))
	fake.Gate = make(chan struct{})
	env := newTestEnv(t, config.TasksConfig{Enabled: false, MaxWorkers: 1}, fake)
	env.manager.projects = delayedProjects{inner: env.manager.projects, delay: 30 * time.Millisecond}
	ctx := context.Background()

	var ids [2]string
	for i := range ids {
		task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
			Project: env.root, Description: "queued", Type: protocol.TaskTypeCommon,
		})
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		ids[i] = task.ID
	}

	var wg sync.WaitGroup
	results := make([]error, 2)
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id string) {
			defer wg.Done()
			_, results[i] = env.manager.Transition(ctx, protocol.TaskTransitionParams{ID: id, Action: "start"})
		}(i, id)
	}
	settled := make(chan struct{})
	go func() { wg.Wait(); close(settled) }()
	select {
	case <-settled:
	case <-time.After(5 * time.Second):
		t.Fatal("concurrent manual starts did not settle")
	}

	started, refused := 0, 0
	for i, err := range results {
		if err == nil {
			started++
		} else {
			refused++
			t.Logf("start %d refused: %v", i, err)
		}
	}
	if started != 1 || refused != 1 {
		t.Fatalf("started = %d, refused = %d, want 1 each", started, refused)
	}
	active := 0
	if tasks, err := env.store.All(ctx); err == nil {
		for _, task := range tasks {
			if task.Status == protocol.TaskStatusInProgress {
				active++
			}
		}
	}
	if active != 1 {
		t.Fatalf("active tasks = %d, want 1 with MaxWorkers = 1", active)
	}
	select {
	case <-fake.Gate:
	case <-time.After(time.Second):
	}
}

func TestManagerReorderPublishesAndSchedulerPicksTop(t *testing.T) {
	cfg := config.TasksConfig{Enabled: false, MaxWorkers: 1, PauseReservationMs: 10000}
	env := newTestEnv(t, cfg, nil)
	ctx := context.Background()

	ids := make([]string, 3)
	for i := range ids {
		task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
			Project: env.root, Description: fmt.Sprintf("task %d", i), Type: protocol.TaskTypeCommon,
		})
		if err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
		ids[i] = task.ID
	}
	// Newest first on the board: [2, 1, 0]. Move 0 to the top.
	want := []string{ids[0], ids[2], ids[1]}
	sub := env.manager.Subscribe()
	defer sub.Close()
	ordered, err := env.manager.Reorder(ctx, protocol.TaskReorderParams{IDs: want})
	if err != nil {
		t.Fatalf("Reorder() error = %v", err)
	}
	if len(ordered) != 3 || ordered[0].ID != want[0] || ordered[0].QueueRank != 3 {
		t.Fatalf("ordered = %+v", ordered)
	}

	seen := map[string]int64{}
	for len(seen) < 3 {
		select {
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskUpdate {
				continue
			}
			var task protocol.Task
			if err := json.Unmarshal(ev.Data, &task); err != nil {
				t.Fatalf("decoding task_update: %v", err)
			}
			if task.Status == protocol.TaskStatusNew && task.QueueRank > 0 {
				seen[task.ID] = task.QueueRank
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for task_update, got %d of 3", len(seen))
		}
	}
	for i, id := range want {
		if seen[id] != int64(3-i) {
			t.Fatalf("published rank of %s = %d, want %d", id, seen[id], 3-i)
		}
	}

	// Turn automatic mode on: with one slot the top-ranked task must start first.
	cfg.Enabled = true
	env.manager.ApplyConfig(cfg)
	started := ""
	for started == "" {
		select {
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskUpdate {
				continue
			}
			var task protocol.Task
			if err := json.Unmarshal(ev.Data, &task); err != nil {
				t.Fatalf("decoding task_update: %v", err)
			}
			if task.Status == protocol.TaskStatusInProgress {
				started = task.ID
			}
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the first started task")
		}
	}
	if started != want[0] {
		t.Fatalf("first started task = %s, want %s", started, want[0])
	}
}

func waitForTaskRunStop(t *testing.T, m *Manager, application *app.App, root string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !application.Agent.Running() && m.ActiveTaskForRoot(root) == "" {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("task run did not stop after manager disable")
}

func holdTurnGate(t *testing.T, fake *provider.Fake, at int) func() {
	t.Helper()
	var once sync.Once
	release := make(chan struct{})
	done := make(chan struct{})
	fake.Gate = make(chan struct{})
	go func() {
		for i := 1; ; i++ {
			if i >= at {
				select {
				case <-release:
				case <-done:
					return
				}
			}
			select {
			case _, ok := <-fake.Gate:
				if !ok {
					return
				}
			case <-done:
				return
			}
		}
	}()
	t.Cleanup(func() {
		once.Do(func() { close(release) })
		close(done)
	})
	return func() { once.Do(func() { close(release) }) }
}

func waitForAgentRunning(t *testing.T, application *app.App) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !application.Agent.Running() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if !application.Agent.Running() {
		t.Fatal("turn did not start")
	}
}

func TestManagerGracefulDisableStopsAtCurrentStatus(t *testing.T) {
	tests := []struct {
		name          string
		taskType      string
		startInReview bool
		viaConfig     bool
		wantStatus    string
		wantCalls     int
	}{
		{"coding in progress via off", protocol.TaskTypeCoding, false, false, protocol.TaskStatusInProgress, 1},
		{"common in progress via off", protocol.TaskTypeCommon, false, false, protocol.TaskStatusInProgress, 1},
		{"code review via off", protocol.TaskTypeCoding, true, false, protocol.TaskStatusCodeReview, 2},
		{"coding in progress via config", protocol.TaskTypeCoding, false, true, protocol.TaskStatusInProgress, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			turns := make([][]provider.Event, test.wantCalls+1)
			for i := range turns {
				turns[i] = provider.TextTurn("turn", provider.Usage{})
			}
			fake := provider.NewFake(turns...)
			env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
			release := holdTurnGate(t, fake, test.wantCalls)
			t.Cleanup(release)
			ctx := context.Background()
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "graceful stop", Type: test.taskType,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if test.startInReview {
				awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusCodeReview)
			}
			waitForAgentRunning(t, env.app)

			if test.viaConfig {
				env.manager.ApplyConfig(config.TasksConfig{Enabled: false, MaxWorkers: 2})
			} else if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "off"}); err != nil {
				t.Fatalf("off error = %v", err)
			}
			release()
			waitForTaskRunStop(t, env.manager, env.app, env.root)

			stored, err := env.store.Get(ctx, created.ID)
			if err != nil || stored.Status != test.wantStatus {
				t.Fatalf("task after graceful disable = %+v, err = %v; want %s", stored, err, test.wantStatus)
			}
			if calls := len(fake.Calls()); calls != test.wantCalls {
				t.Fatalf("provider calls = %d, want %d: a new turn started after disable", calls, test.wantCalls)
			}
			if !env.manager.IsProjectLocked(env.root) {
				t.Fatal("graceful disable released the project lock")
			}
			status := env.manager.Status()
			if status.Enabled || status.BusySlots != 0 || len(status.Locks) != 1 {
				t.Fatalf("status after graceful disable = %+v", status)
			}
		})
	}
}

func TestManagerForceStopProject(t *testing.T) {
	tests := []struct {
		name          string
		taskType      string
		startInReview bool
		otherRoot     bool
		disableFirst  bool
		canceledCtx   bool
		wantForced    bool
		wantEnabled   bool
		wantBusy      int
		wantStatus    string
		wantCalls     int
	}{
		{"coding in progress", protocol.TaskTypeCoding, false, false, false, false, true, false, 0, protocol.TaskStatusInProgress, 1},
		{"common in progress", protocol.TaskTypeCommon, false, false, false, false, true, false, 0, protocol.TaskStatusInProgress, 1},
		{"code review", protocol.TaskTypeCoding, true, false, false, false, true, false, 0, protocol.TaskStatusCodeReview, 2},
		{"other project", protocol.TaskTypeCommon, false, true, false, false, false, true, 1, protocol.TaskStatusInProgress, 1},
		{"manager already disabled", protocol.TaskTypeCommon, false, false, true, false, false, false, 0, protocol.TaskStatusInProgress, 1},
		{"canceled request context", protocol.TaskTypeCoding, false, false, false, true, true, false, 0, protocol.TaskStatusInProgress, 1},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			turns := make([][]provider.Event, test.wantCalls+1)
			for i := range turns {
				turns[i] = provider.TextTurn("turn", provider.Usage{})
			}
			fake := provider.NewFake(turns...)
			env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
			release := holdTurnGate(t, fake, test.wantCalls)
			t.Cleanup(release)
			ctx := context.Background()
			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Description: "stop from composer", Type: test.taskType,
			})
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if test.startInReview {
				awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusCodeReview)
			}
			waitForAgentRunning(t, env.app)
			deadline := time.Now().Add(5 * time.Second)
			for len(fake.Calls()) < test.wantCalls && time.Now().Before(deadline) {
				time.Sleep(5 * time.Millisecond)
			}
			if len(fake.Calls()) != test.wantCalls {
				t.Fatalf("provider calls before stop = %d, want %d", len(fake.Calls()), test.wantCalls)
			}
			if test.disableFirst {
				if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "off"}); err != nil {
					t.Fatalf("off error = %v", err)
				}
			}

			root := env.root
			if test.otherRoot {
				root = "/other"
			}
			stopCtx := ctx
			if test.canceledCtx {
				var cancel context.CancelFunc
				stopCtx, cancel = context.WithCancel(ctx)
				cancel()
			}
			forced, err := env.manager.ForceStopProject(stopCtx, root)
			if err != nil {
				t.Fatalf("ForceStopProject() error = %v", err)
			}
			if forced != test.wantForced {
				t.Fatalf("ForceStopProject() = %v, want %v", forced, test.wantForced)
			}
			stored, err := env.store.Get(ctx, created.ID)
			if err != nil || stored.Status != test.wantStatus {
				t.Fatalf("task after force stop = %+v, err = %v; want %s", stored, err, test.wantStatus)
			}
			status := env.manager.Status()
			if status.Enabled != test.wantEnabled || status.BusySlots != test.wantBusy || len(status.Locks) != 1 {
				t.Fatalf("status after force stop = %+v", status)
			}
			if !env.manager.IsProjectLocked(env.root) {
				t.Fatal("force stop released the project lock")
			}

			release()
			waitForTaskRunStop(t, env.manager, env.app, env.root)
			if calls := len(fake.Calls()); calls != test.wantCalls {
				t.Fatalf("provider calls = %d, want %d: a new turn started after stop", calls, test.wantCalls)
			}
		})
	}
}

func TestManagerGracefulDisableThenResumeReachesDone(t *testing.T) {
	fake := provider.NewFake(
		provider.TextTurn("coding", provider.Usage{}),
		provider.TextTurn("resumed", provider.Usage{}),
		provider.TextTurn("review", provider.Usage{}),
	)
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
	release := holdTurnGate(t, fake, 1)
	t.Cleanup(release)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "resume after shutdown", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	waitForAgentRunning(t, env.app)
	if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "off"}); err != nil {
		t.Fatalf("off error = %v", err)
	}
	release()
	waitForTaskRunStop(t, env.manager, env.app, env.root)
	stored, err := env.store.Get(ctx, created.ID)
	if err != nil || stored.Status != protocol.TaskStatusInProgress {
		t.Fatalf("task after graceful disable = %+v, err = %v", stored, err)
	}

	if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "on"}); err != nil {
		t.Fatalf("on error = %v", err)
	}
	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{ID: created.ID, Action: "resume"}); err != nil {
		t.Fatalf("resume error = %v", err)
	}
	awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
	if calls := len(fake.Calls()); calls != 3 {
		t.Fatalf("provider calls = %d, want 3", calls)
	}
}

func TestManagerOffStopsManuallyStartedTask(t *testing.T) {
	fake := provider.NewFake(
		provider.TextTurn("coding", provider.Usage{}),
		provider.TextTurn("review", provider.Usage{}),
	)
	env := newTestEnv(t, config.TasksConfig{Enabled: false, MaxWorkers: 2}, fake)
	release := holdTurnGate(t, fake, 1)
	t.Cleanup(release)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "manual start", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := env.manager.Transition(ctx, protocol.TaskTransitionParams{ID: created.ID, Action: "start"}); err != nil {
		t.Fatalf("manual start error = %v", err)
	}
	waitForAgentRunning(t, env.app)
	if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "off"}); err != nil {
		t.Fatalf("off error = %v", err)
	}
	release()
	waitForTaskRunStop(t, env.manager, env.app, env.root)
	stored, err := env.store.Get(ctx, created.ID)
	if err != nil || stored.Status != protocol.TaskStatusInProgress {
		t.Fatalf("task after off = %+v, err = %v", stored, err)
	}
	if calls := len(fake.Calls()); calls != 1 {
		t.Fatalf("provider calls = %d, want 1", calls)
	}
}

type blockingProjects struct {
	ProjectProvider
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (p *blockingProjects) Open(root string) (*app.App, error) {
	p.once.Do(func() {
		close(p.entered)
		<-p.release
	})
	return p.ProjectProvider.Open(root)
}

func TestManagerDisableRacesWithSchedulerStart(t *testing.T) {
	fake := provider.NewFake(
		provider.TextTurn("coding", provider.Usage{}),
		provider.TextTurn("review", provider.Usage{}),
	)
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "disable during start", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	blocker := &blockingProjects{
		ProjectProvider: env.manager.projects,
		entered:         make(chan struct{}),
		release:         make(chan struct{}),
	}
	env.manager.startMu.Lock()
	env.manager.projects = blocker
	env.manager.startMu.Unlock()
	env.manager.wakeScheduler()
	select {
	case <-blocker.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler did not open the project")
	}

	disabled := make(chan struct{})
	go func() {
		env.manager.ApplyConfig(config.TasksConfig{Enabled: false, MaxWorkers: 2})
		close(disabled)
	}()
	select {
	case <-disabled:
	case <-time.After(100 * time.Millisecond):
	}
	close(blocker.release)
	select {
	case <-disabled:
	case <-time.After(5 * time.Second):
		t.Fatal("ApplyConfig did not finish")
	}
	waitForTaskRunStop(t, env.manager, env.app, env.root)

	stored, err := env.store.Get(ctx, created.ID)
	if err != nil || stored.Status != protocol.TaskStatusInProgress {
		t.Fatalf("task after racing disable = %+v, err = %v; want IN PROGRESS", stored, err)
	}
	if calls := len(fake.Calls()); calls != 1 {
		t.Fatalf("provider calls = %d, want 1: a turn started after disable", calls)
	}
	if !env.manager.IsProjectLocked(env.root) {
		t.Fatal("racing disable released the project lock")
	}
}

func TestManagerForceOffPublishesClearedReservation(t *testing.T) {
	fake := provider.NewFake(provider.TextTurn("paused", provider.Usage{}))
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2, PauseReservationMs: 60000}, fake)
	release := holdTurnGate(t, fake, 1)
	t.Cleanup(release)
	ctx := context.Background()
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "paused task", Type: protocol.TaskTypeCommon,
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	waitForAgentRunning(t, env.app)
	if _, err := env.manager.OnToolAction(ctx, env.root, "set_pending", "need input"); err != nil {
		t.Fatalf("set_pending error = %v", err)
	}
	release()
	waitForTaskRunStop(t, env.manager, env.app, env.root)
	paused, err := env.store.Get(ctx, created.ID)
	if err != nil || paused.Status != protocol.TaskStatusPending || paused.PauseReservationUntil == 0 {
		t.Fatalf("paused task = %+v, err = %v; want PENDING with a reservation", paused, err)
	}

	sub := env.manager.Subscribe()
	defer sub.Close()
	if _, err := env.manager.Command(ctx, protocol.TasksParams{Action: "force_off"}); err != nil {
		t.Fatalf("force_off error = %v", err)
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("force_off did not publish a task_update with cleared reservation")
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskUpdate {
				continue
			}
			var task protocol.Task
			if err := json.Unmarshal(ev.Data, &task); err != nil {
				t.Fatalf("decoding task_update: %v", err)
			}
			if task.ID == created.ID && task.PauseReservationUntil == 0 {
				return
			}
		}
	}
}

func TestManagerListOffsetAndTotal(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	var ids []string
	for i := 0; i < 3; i++ {
		task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
			Project: env.root, Description: fmt.Sprintf("task %d", i),
		})
		if err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
		ids = append(ids, task.ID)
		env.clock.Advance(10)
	}
	first, err := env.manager.List(ctx, protocol.TaskListParams{Limit: 2, Offset: 0})
	if err != nil {
		t.Fatalf("List(first) error = %v", err)
	}
	if first.Total != 3 || len(first.Tasks) != 2 ||
		first.Tasks[0].ID != ids[2] || first.Tasks[1].ID != ids[1] {
		t.Fatalf("List(first) = %+v", first)
	}
	second, err := env.manager.List(ctx, protocol.TaskListParams{Limit: 2, Offset: 2})
	if err != nil {
		t.Fatalf("List(second) error = %v", err)
	}
	if second.Total != 3 || len(second.Tasks) != 1 || second.Tasks[0].ID != ids[0] {
		t.Fatalf("List(second) = %+v", second)
	}
	if _, err := env.manager.List(ctx, protocol.TaskListParams{Offset: -1}); err == nil {
		t.Fatal("List accepted a negative offset")
	}
}

func TestManagerDeleteNewTask(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "delete me",
	})
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	sub := env.manager.Subscribe()
	defer sub.Close()

	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err != nil {
		t.Fatalf("Delete error = %v", err)
	}
	if _, err := env.store.Get(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("second Delete = %v, want ErrNotFound", err)
	}

	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("Delete did not publish task_delete")
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskDelete {
				continue
			}
			var data protocol.TaskDeleteData
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatalf("decoding task_delete: %v", err)
			}
			if data.ID != task.ID || data.Project != env.root || ev.Project != env.root {
				t.Fatalf("task_delete = %+v, project = %q", data, ev.Project)
			}
			return
		}
	}
}

func TestManagerDeleteAbortsActiveTask(t *testing.T) {
	fake := provider.NewFake(provider.TextTurn("still working", provider.Usage{}))
	fake.Gate = make(chan struct{}, 1)
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 1}, fake)
	ctx := context.Background()
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "active task",
	})
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	select {
	case <-fake.Gate:
	case <-time.After(5 * time.Second):
		t.Fatal("task run did not start")
	}
	if !env.manager.IsProjectLocked(env.root) {
		t.Fatal("active task does not hold the project lock")
	}
	sub := env.manager.Subscribe()
	defer sub.Close()

	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err != nil {
		t.Fatalf("Delete error = %v", err)
	}
	if _, err := env.store.Get(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Get after Delete = %v, want ErrNotFound", err)
	}
	if env.manager.IsProjectLocked(env.root) {
		t.Fatal("project lock survived task deletion")
	}
	deadline := time.After(5 * time.Second)
	for {
		select {
		case <-deadline:
			t.Fatal("Delete did not publish task_delete")
		case ev := <-sub.Events():
			if ev.Type != protocol.EventTaskDelete {
				continue
			}
			var data protocol.TaskDeleteData
			if err := json.Unmarshal(ev.Data, &data); err != nil {
				t.Fatalf("decoding task_delete: %v", err)
			}
			if data.ID != task.ID {
				t.Fatalf("task_delete id = %q, want %q", data.ID, task.ID)
			}
			return
		}
	}
}

func TestManagerDeleteBlockedDuringCommit(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "task under commit",
	})
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	env.manager.beginCommit(env.root)
	defer env.manager.endCommit(env.root)

	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err == nil {
		t.Fatal("Delete succeeded during a post-review commit")
	}
	if _, err := env.store.Get(ctx, task.ID); err != nil {
		t.Fatalf("task vanished during blocked delete: %v", err)
	}
}

func TestManagerFinishReviewAndDeleteAreSerialized(t *testing.T) {
	env := newTestEnv(t, config.TasksConfig{Enabled: false}, nil)
	ctx := context.Background()
	task, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Description: "reviewed task", Type: protocol.TaskTypeCoding,
	})
	if err != nil {
		t.Fatalf("Create error = %v", err)
	}
	if _, err := env.store.Transition(ctx, task.ID, protocol.TaskStatusNew, protocol.TaskStatusInProgress,
		protocol.TaskActorManager, "start task", nil, env.clock.Now().UTC().UnixMilli()); err != nil {
		t.Fatalf("Transition error = %v", err)
	}
	if _, err := env.store.Transition(ctx, task.ID, protocol.TaskStatusInProgress, protocol.TaskStatusCodeReview,
		protocol.TaskActorManager, "start review", nil, env.clock.Now().UTC().UnixMilli()); err != nil {
		t.Fatalf("Transition error = %v", err)
	}

	updated, err := env.manager.finishReview(ctx, task.ID)
	if err != nil || updated.Status != protocol.TaskStatusDone || !updated.CommitOnDone {
		t.Fatalf("finishReview = %+v, err = %v", updated, err)
	}
	if !env.manager.isCommitting(env.root) {
		t.Fatal("finishReview did not register the review commit lock")
	}
	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err == nil {
		t.Fatal("Delete succeeded after finishReview registered the commit")
	}
	env.manager.endCommit(env.root)

	if err := env.manager.Delete(ctx, protocol.TaskDeleteParams{ID: task.ID}); err != nil {
		t.Fatalf("Delete after commit = %v", err)
	}
	if _, err := env.manager.finishReview(ctx, task.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("finishReview after delete = %v, want ErrNotFound", err)
	}
}

func awaitAgentIdle(t *testing.T, env *testEnv) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for env.app.Agent.Running() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if env.app.Agent.Running() {
		t.Fatal("agent did not settle")
	}
	// The settle event of the manual turn rides the hub after the run flag drops.
	time.Sleep(20 * time.Millisecond)
}

func TestManagerTransformAdoptsSession(t *testing.T) {
	tests := []struct {
		name        string
		typ         string
		wantReview  bool
		wantSummary string
		turns       [][]provider.Event
	}{
		{
			name:        "coding goes to code review with the session summary",
			typ:         protocol.TaskTypeCoding,
			wantReview:  true,
			wantSummary: "готово: парсер поправлен",
			turns: [][]provider.Event{
				provider.TextTurn("готово: парсер поправлен", provider.Usage{}),
				provider.TextTurn("ревью готово", provider.Usage{}),
			},
		},
		{
			name: "common finishes as done without review",
			typ:  protocol.TaskTypeCommon,
			turns: [][]provider.Event{
				provider.TextTurn("готово", provider.Usage{}),
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, provider.NewFake(test.turns...))
			ctx := context.Background()
			if err := env.app.Agent.Prompt(ctx, "  поправь\n парсер  "); err != nil {
				t.Fatalf("Prompt() error = %v", err)
			}
			awaitAgentIdle(t, env)
			sessionPath := env.app.Agent.State().SessionPath
			if sessionPath == "" {
				t.Fatal("the project has no working session to adopt")
			}

			created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
				Project: env.root, Type: test.typ, Transform: true,
			})
			if err != nil {
				t.Fatalf("Create(transform) error = %v", err)
			}
			if created.Description != "поправь парсер" {
				t.Fatalf("description = %q, want the last user message", created.Description)
			}
			if created.SessionPath != sessionPath {
				t.Fatalf("session = %q, want the adopted session %q", created.SessionPath, sessionPath)
			}

			done := awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
			if done.SessionPath != sessionPath {
				t.Fatalf("coding session changed: %+v", done)
			}
			if test.wantReview {
				if done.ReviewSessionPath == "" || done.ReviewSessionPath == done.SessionPath {
					t.Fatalf("expected a distinct review session: %+v", done)
				}
				calls := env.fake.Calls()
				last := calls[len(calls)-1]
				want := reviewPrompt + "\n\nИтог проведенной работы был следующим:\n" + test.wantSummary
				found := false
				for _, msg := range last.Messages {
					if msg.Role == "user" && strings.Contains(msg.Content, want) {
						found = true
					}
				}
				if !found {
					t.Fatalf("review prompt with the session summary was not sent: %+v", last.Messages)
				}
			} else if done.ReviewSessionPath != "" {
				t.Fatalf("common task opened a review session: %+v", done)
			}

			report, err := env.manager.Get(ctx, created.ID)
			if err != nil {
				t.Fatalf("Get() error = %v", err)
			}
			if len(report.Events) == 0 || report.Events[0].Reason != "transform to ticket" ||
				report.Events[0].Actor != protocol.TaskActorUser ||
				report.Events[0].FromStatus != protocol.TaskStatusNew ||
				report.Events[0].ToStatus != protocol.TaskStatusInProgress {
				t.Fatalf("first audit event = %+v, want the transform start", report.Events)
			}
			if env.manager.IsProjectLocked(env.root) {
				t.Fatal("finished task still holds the project lock")
			}
		})
	}
}

func TestManagerTransformWaitsForRunningTurn(t *testing.T) {
	fake := provider.NewFake(
		provider.TextTurn("готово: правки внесены", provider.Usage{}),
		provider.TextTurn("ревью готово", provider.Usage{}),
	)
	fake.Gate = make(chan struct{})
	env := newTestEnv(t, config.TasksConfig{Enabled: true, MaxWorkers: 2}, fake)
	ctx := context.Background()

	if err := env.app.Agent.Prompt(ctx, "доработай отчёт"); err != nil {
		t.Fatalf("Prompt() error = %v", err)
	}
	created, err := env.manager.Create(ctx, protocol.TaskCreateParams{
		Project: env.root, Type: protocol.TaskTypeCoding, Transform: true,
	})
	if err != nil {
		t.Fatalf("Create(transform) error = %v", err)
	}
	if created.Status != protocol.TaskStatusInProgress {
		t.Fatalf("status = %s, want IN PROGRESS while the turn runs", created.Status)
	}
	if !env.manager.IsProjectLocked(env.root) {
		t.Fatal("adopted task does not hold the project lock")
	}
	time.Sleep(50 * time.Millisecond)
	current, err := env.store.Get(ctx, created.ID)
	if err != nil || current.Status != protocol.TaskStatusInProgress {
		t.Fatalf("running turn advanced the task: %+v, err = %v", current, err)
	}

	<-fake.Gate
	<-fake.Gate
	done := awaitTaskStatus(t, env.manager, created.ID, protocol.TaskStatusDone)
	if done.Description != "доработай отчёт" {
		t.Fatalf("description = %q, want the last user message", done.Description)
	}
	calls := env.fake.Calls()
	last := calls[len(calls)-1]
	want := reviewPrompt + "\n\nИтог проведенной работы был следующим:\nготово: правки внесены"
	found := false
	for _, msg := range last.Messages {
		if msg.Role == "user" && strings.Contains(msg.Content, want) {
			found = true
		}
	}
	if !found {
		t.Fatalf("review prompt with the settled turn summary was not sent: %+v", last.Messages)
	}
}

func TestManagerTransformBoundary(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		params  func(env *testEnv) protocol.TaskCreateParams
		setup   func(t *testing.T, env *testEnv)
		wantErr string
	}{
		{
			name: "manager disabled",
			params: func(env *testEnv) protocol.TaskCreateParams {
				return protocol.TaskCreateParams{Project: env.root, Type: protocol.TaskTypeCoding, Transform: true}
			},
			wantErr: "disabled",
		},
		{
			name: "project missing",
			params: func(env *testEnv) protocol.TaskCreateParams {
				return protocol.TaskCreateParams{Project: "", Type: protocol.TaskTypeCoding, Transform: true}
			},
			wantErr: "project is required",
		},
		{
			name: "attachments refused",
			params: func(env *testEnv) protocol.TaskCreateParams {
				return protocol.TaskCreateParams{
					Project: env.root, Type: protocol.TaskTypeCoding, Transform: true,
					Attachments: []protocol.TaskAttachmentInput{{Name: "a.txt", MIME: "text/plain", DataB64: "YQ=="}},
				}
			},
			wantErr: "no attachments",
		},
		{
			name: "project holds an active task",
			params: func(env *testEnv) protocol.TaskCreateParams {
				return protocol.TaskCreateParams{Project: env.root, Type: protocol.TaskTypeCoding, Transform: true}
			},
			setup: func(t *testing.T, env *testEnv) {
				createActiveFixture(t, env, env.root)
			},
			wantErr: "already has an active task",
		},
		{
			name: "no free worker slot",
			params: func(env *testEnv) protocol.TaskCreateParams {
				return protocol.TaskCreateParams{Project: env.root, Type: protocol.TaskTypeCoding, Transform: true}
			},
			setup: func(t *testing.T, env *testEnv) {
				createActiveFixture(t, env, t.TempDir())
			},
			wantErr: "no free worker slot",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			cfg := config.TasksConfig{Enabled: test.name != "manager disabled", MaxWorkers: 2}
			if test.name == "no free worker slot" {
				cfg.MaxWorkers = 1
			}
			env := newTestEnv(t, cfg, nil)
			if test.setup != nil {
				test.setup(t, env)
			}
			_, err := env.manager.Create(ctx, test.params(env))
			if err == nil || !strings.Contains(err.Error(), test.wantErr) {
				t.Fatalf("Create(transform) error = %v, want %q", err, test.wantErr)
			}
		})
	}
}

func createActiveFixture(t *testing.T, env *testEnv, project string) protocol.Task {
	t.Helper()
	ctx := context.Background()
	now := env.clock.Now().UTC().UnixMilli()
	task, err := env.store.Create(ctx, project, "running work", protocol.TaskTypeCommon,
		"", "restrained", false, false, "", "", now)
	if err != nil {
		t.Fatalf("fixture Create() error = %v", err)
	}
	if _, err := env.store.Transition(ctx, task.ID, protocol.TaskStatusNew, protocol.TaskStatusInProgress,
		protocol.TaskActorManager, "fixture", nil, now); err != nil {
		t.Fatalf("fixture Transition() error = %v", err)
	}
	return *task
}

func TestTransformDescription(t *testing.T) {
	tests := []struct {
		name     string
		messages []provider.Message
		handle   string
		want     string
	}{
		{
			name:   "no messages falls back to the session label",
			handle: "/p/project.db#abc123",
			want:   "Задача из сессии abc123",
		},
		{
			name:   "unparsable handle keeps the bare label",
			handle: "broken",
			want:   "Задача из сессии",
		},
		{
			name: "last user message wins",
			messages: []provider.Message{
				{Role: "user", Content: "first"},
				{Role: "assistant", Content: "answer"},
				{Role: "user", Content: "second"},
				{Role: "assistant", Content: "tail"},
			},
			handle: "/p/project.db#abc123",
			want:   "second",
		},
		{
			name:     "multiline collapses to one line",
			messages: []provider.Message{{Role: "user", Content: "  поправь\n\tпарсер  "}},
			handle:   "/p/project.db#abc123",
			want:     "поправь парсер",
		},
		{
			name:     "long message is cut",
			messages: []provider.Message{{Role: "user", Content: strings.Repeat("я", transformDescriptionMaxRunes+10)}},
			handle:   "/p/project.db#abc123",
			want:     strings.Repeat("я", transformDescriptionMaxRunes) + "...",
		},
		{
			name:     "blank user message is skipped",
			messages: []provider.Message{{Role: "user", Content: "  \n "}, {Role: "user", Content: "real"}},
			handle:   "/p/project.db#abc123",
			want:     "real",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := transformDescription(test.messages, test.handle); got != test.want {
				t.Fatalf("transformDescription() = %q, want %q", got, test.want)
			}
		})
	}
}
