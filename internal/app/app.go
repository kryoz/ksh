// Package app wires configuration, session, provider and agent into one
// runnable object shared by the serve and print modes.
package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/files"
	"github.com/kryoz/ksh/internal/lsp"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/rtk"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
)

// Options selects the project, model and session for one run.
type Options struct {
	Root        string
	ModelID     string
	SessionPath string
	// Continue opens the most recent session of the project instead of
	// starting a new one.
	Continue    bool
	LenientVars bool
	Analyze     core.Analyzer
	// ToolDecorator optionally returns the wrapper of one project's tools. It is
	// asked once per project the options build and gets that project's root, so
	// a gate that keys its state by project - a permission gate - answers the
	// project that asked. A decorator must keep Name, Description and Schema and
	// wrap Execute alone: the schema is part of the cached prefix.
	ToolDecorator func(root string) func(tools.Tool) tools.Tool
	// ExtraMCP carries the MCP servers a client named on the session setup:
	// an ACP editor hands its own servers over, and they are merged over the
	// configuration of the project, a client entry winning a name collision.
	ExtraMCP []MCPServerOverride
	// TaskControl supplies the handler of the built-in `task` tool. It is a
	// closure over the process-wide task manager, which is built after the app
	// registry exists.
	TaskControl func() tools.TaskController
	// Provider overrides model-derived provider selection in tests.
	Provider provider.Provider
	// TaskConfigApply receives live changes of global tasks.* settings.
	TaskConfigApply func(config.TasksConfig)
}

// MCPServerOverride is one client-named MCP server in the words the app
// merges it in: a stdio command line with its environment.
type MCPServerOverride struct {
	Name    string
	Command string
	Args    []string
	Env     map[string]string
}

// App owns the running agent and its parts. Agent and Todos are stable for the
// life of the app: a project switch swaps the parts inside them, so every client
// that holds the agent keeps working across a switch.
type App struct {
	Agent *core.Agent

	// Todos holds the session todo list the todo tool reads and commits; the todo
	// tool hydrates from the active session branch on every session switch, and from
	// the session of every project a switch opens.
	Todos *tools.TodoStore

	// mu guards proj: the transport loop reads the project of the app while a
	// switch replaces it.
	mu   sync.Mutex
	proj *project

	// configMu serializes the read-modify-write of project config.json across
	// the commands that save settings, so two saves never clobber each other.
	configMu sync.Mutex
	// analyzer is the pre-flight hook the child runners of every project share.
	analyzer core.Analyzer

	// build keeps the project options a reopen must reuse: the tool decorator,
	// the client MCP servers and the flags of the run, without the session the
	// first build opened.
	build Options

	gitMu      sync.Mutex
	branch     string
	branchRoot string
	branchAt   time.Time
}

// Root returns the project directory the app runs on.
func (a *App) Root() string {
	return a.current().root
}

// Catalog returns the model catalog of the open project. It is a method, not a
// field, because a project switch replaces the catalog the models come from.
func (a *App) Catalog() *config.Catalog {
	return a.current().catalog
}

// Model returns the model the agent runs on.
func (a *App) Model() provider.Model {
	return a.Agent.Model()
}

// current returns the project the app is running on.
func (a *App) current() *project {
	a.mu.Lock()
	defer a.mu.Unlock()

	return a.proj
}

// swap makes proj the app's project and returns the one it replaced.
func (a *App) swap(proj *project) *project {
	a.mu.Lock()
	defer a.mu.Unlock()

	previous := a.proj
	a.proj = proj

	return previous
}

// Session returns the session the agent is writing to. It is a method, not a
// field, because /new swaps the session under the agent's feet: a stored
// pointer would go stale on the first rotation.
func (a *App) Session() *session.Session {
	return a.Agent.Session()
}

// New builds an app for the given project root.
func New(opts Options) (*App, error) {
	// The todo list and its reminders are not project-bound: one store holds the
	// list of the conversation the agent is in, and the notes it speaks ride the
	// tail of every project's requests, so a switch keeps the voice and replaces
	// only the list.
	todos := tools.NewTodoStore()

	proj, err := buildProject(opts, todos)
	if err != nil {
		return nil, err
	}

	analyzer := opts.Analyze
	if analyzer == nil {
		analyzer = DefaultAnalyzer()
	}

	// The tail of a run has two voices: the todo list and the fixation watch. The
	// agent takes one, so the app fans the notes out through a composite.
	todoReminders := tools.NewTodoReminders(todos)
	root := &projectRoot{}
	reminders := &reminderVoices{todo: todoReminders, fixation: tools.NewFixationReminders(root.path)}

	// The memory hook reads the project the app is on, so a switch carries the
	// memory of the new directory without the agent having to be rebuilt.
	memoryHook := &memoryHook{}

	agent := core.New(core.Config{
		Model:     proj.model,
		Provider:  proj.provider,
		Session:   proj.session,
		Tools:     proj.tools,
		Compiler:  proj.compiler,
		Analyze:   analyzer,
		Notify:    proj.checks,
		Optimize:  proj.optimizer,
		Reminders: reminders,
		Tail:      reminders.MidRun,
		Memory:    memoryHook,
		Speed:     provider.ProbeSpeed,
	})

	// The todo store saves through the agent, so a session swap never leaves it
	// writing into a closed file; the list of the opened session hydrates here.
	todos.WithSave(todoSaver(agent))
	hydrateTodos(todos, proj.session)
	// The child runners and the tools that reach the model through them ride on
	// the agent, so they join the registry only once the agent exists.
	proj.wire(agent, analyzer)
	recordProject(proj.globalDir, proj.root)

	base := opts
	base.Root, base.SessionPath, base.Continue = "", "", false
	app := &App{Agent: agent, Todos: todos, proj: proj, analyzer: analyzer, build: base}
	memoryHook.app = app
	root.app = app

	return app, nil
}

// memoryHook is the core.Memory of the app. It reads the memory of the project
// the app is on at the moment of the call, so a project switch carries the
// memory of the new directory and a project without one carries nothing.
type memoryHook struct {
	app *App
}

// BeforeTurn implements core.Memory.
func (h *memoryHook) BeforeTurn(ctx context.Context, turnID, userMsg string) (string, error) {
	if h.app == nil {
		return "", nil
	}
	proj := h.app.current()
	if proj == nil {
		return "", nil
	}

	return proj.memory.BeforeTurn(ctx, turnID, userMsg)
}

// ContextShare reports the size of the first request a turn built to the
// memory the app is on at the moment of the call.
func (h *memoryHook) ContextShare(turnID string, promptTokens int) {
	if h.app == nil {
		return
	}
	proj := h.app.current()
	if proj == nil {
		return
	}

	proj.memory.ContextShare(turnID, promptTokens)
}

// Remember is the /remember command of the app: one record of the project
// memory written straight into the notes. It reads the project the app is on at
// the moment of the call, like every other command.
func (a *App) Remember(ctx context.Context, text string) (json.RawMessage, error) {
	proj := a.current()
	if proj == nil {
		return nil, errors.New("app: no project is open")
	}

	return proj.memory.Remember(ctx, text)
}

// Review is the review of the project memory from a client: the inbox, the
// actions over one proposal, what a turn carried and the verdict of a user. It
// reads the project the app is on at the moment of the call, like every command.
func (a *App) Review(ctx context.Context, params protocol.MemoryReviewParams) (json.RawMessage, error) {
	proj := a.current()
	if proj == nil {
		return nil, errors.New("app: no project is open")
	}

	return proj.memory.Review(ctx, params)
}

// Close releases the session file and stops the language servers of the project
// the app is on.
func (a *App) Close() error {
	proj := a.current()
	sessionErr := proj.session.Close()
	serverErr := proj.servers.Close()
	mcpErr := proj.mcpServers.Close()
	if sessionErr != nil {
		return sessionErr
	}
	if serverErr != nil {
		return serverErr
	}

	return mcpErr
}

// Skills answers the /skills command: the catalog of the open project, or the
// text of one skill file. Text is pre-rendered, the way rtk and the doctor render
// theirs; the catalog also travels as records, so a client draws it as a list
// without reading the report.
func (a *App) Skills(ctx context.Context, name string) (json.RawMessage, error) {
	proj := a.current()
	if proj == nil {
		return nil, errors.New("app: no project is open")
	}

	name = strings.TrimSpace(name)
	text, err := proj.skillsSet.Status(name)
	if err != nil {
		return nil, err
	}

	report := protocol.SkillsReport{Text: text}
	// One named skill is a file, not a catalog: the list is the answer only when
	// nothing was named.
	if name == "" {
		report.Items = proj.skillsSet.List()
	}

	raw, err := json.Marshal(report)
	if err != nil {
		return nil, fmt.Errorf("encoding skills report: %w", err)
	}

	return raw, nil
}

// MCPReport is what the MCP servers of the project have to say about the start:
// which were skipped and why. The lines go to the user, never to the model.
func (a *App) MCPReport() []string {
	if proj := a.current(); proj != nil && proj.mcpServers != nil {
		return proj.mcpServers.Report()
	}

	return nil
}

// RTK answers the /rtk command. The report is pre-rendered text: the feature
// explains switches and savings in words, and every client shows the same
// lines without knowing the shape of a config struct.
func (a *App) RTK(ctx context.Context, action string) (json.RawMessage, error) {
	optimizer := a.current().optimizer
	var text string

	switch action {
	case "", "show":
		text = optimizer.Status(ctx)
	case "path":
		text = strings.Join(optimizer.ConfigPaths(), "\n")
	case "verify":
		text = optimizer.Verify(ctx)
	case "stats":
		text = optimizer.Stats()
	case "clear-stats":
		text = optimizer.ClearStats()
	case "reset":
		text = optimizer.Reset()
	case "help":
		text = rtk.Usage()
	default:
		return nil, fmt.Errorf("unknown rtk action %q", action)
	}

	raw, err := json.Marshal(map[string]string{"action": action, "text": text})
	if err != nil {
		return nil, fmt.Errorf("encoding rtk report: %w", err)
	}

	return raw, nil
}

// languageChecks adapts the language server manager to the two hooks the
// harness uses: the agent's post-edit notification and the diagnostics tool.
type languageChecks struct {
	servers *lsp.Manager

	mu      sync.Mutex
	noticed map[string]bool
}

// FileChanged implements core.Notifier. Every outcome that is not a report says
// so in words: an edit nobody checked must never read as a clean file. Each
// reason is announced once per session, so a missing check does not cost a line
// on every edit.
func (c *languageChecks) FileChanged(ctx context.Context, path string) string {
	report, owned, err := c.servers.Check(ctx, path, c.servers.Config().CheckSettle)
	switch {
	case errors.Is(err, lsp.ErrDisabled):
		return c.notice("disabled",
			"Language server checks are switched off in this project (lsp.enabled). Edits here are NOT checked, which is not a clean result.")
	case err != nil && !errors.Is(err, lsp.ErrNoServer):
		return c.notice("check-failed:"+filepath.Ext(path),
			fmt.Sprintf("%s: the language server check failed: %v. This edit was NOT checked, which is not a clean result.", path, err))
	case !owned:
		return c.notice("unowned:"+filepath.Ext(path),
			fmt.Sprintf("%s: no language server owns this file, so this edit was NOT checked. That is not a clean result.", path))
	default:
		return report
	}
}

// notice speaks a reason the first time it appears and stays silent after it.
func (c *languageChecks) notice(reason, message string) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.noticed[reason] {
		return ""
	}
	if c.noticed == nil {
		c.noticed = map[string]bool{}
	}
	c.noticed[reason] = true

	return message
}

// Check implements tools.DiagnosticSource with the standard readiness bound.
func (c *languageChecks) Check(ctx context.Context, path string) (string, bool, error) {
	return c.servers.Check(ctx, path, c.servers.Config().Settle)
}

// Cached implements tools.DiagnosticSource.
func (c *languageChecks) Cached(path string) (string, bool, error) {
	return c.servers.Cached(path)
}

// DefaultAnalyzer returns the built-in deterministic pre-flight analyzer.
func DefaultAnalyzer() core.Analyzer {
	return func(plan prompt.Plan) (json.RawMessage, string) {
		report := analysis.Analyze(plan, analysis.Options{})
		raw, err := json.Marshal(report)
		if err != nil {
			return nil, "ok"
		}
		return raw, report.Verdict
	}
}

func pickModel(catalog *config.Catalog, id string) (provider.Model, error) {
	if id != "" {
		model, ok := catalog.Get(id)
		if !ok {
			return provider.Model{}, fmt.Errorf("model %q is not in the catalog", id)
		}
		return model, nil
	}
	model, ok := catalog.Default()
	if !ok {
		return provider.Model{}, fmt.Errorf("no models configured: add %s", "models.json")
	}
	return model, nil
}

// openSession resolves the session of one run and opens it. An explicit handle
// or legacy path wins; --continue picks the most recent main session of the
// project; the default is a fresh session, so a plain `ksh` never inherits an
// old conversation.
func openSession(globalDir, root string, opts Options) (*session.Session, error) {
	dbPath := session.ProjectDBPath(globalDir, root)
	if opts.SessionPath != "" {
		handle, err := session.Resolve(dbPath, opts.SessionPath)
		if err != nil {
			return nil, err
		}

		return session.Open(handle)
	}
	if opts.Continue {
		latest, found, err := session.Latest(dbPath)
		if err != nil {
			return nil, err
		}
		if found {
			return session.Open(latest)
		}
	}

	return session.New(dbPath, session.KindMain)
}

// NewSession starts a fresh session in place, returning its handle. It backs
// the new_session command: a running client gets a clean conversation without a
// restart, and the project reads its configuration from disk again for it, the
// way a project switch does, so an edit made while the client ran is in force
// for the new conversation. The session row is not written here: a session that
// stays empty leaves nothing behind.
func (a *App) NewSession() (string, error) {
	// The project is read once: the root the rebuild runs on and the project
	// whose session database it opens must be the same project, and a switch
	// from another client must not slip between the two reads.
	proj := a.current()
	opened, err := a.reopenProject(proj.root, "", "starting a new session", false)
	if err != nil {
		return "", err
	}

	return opened.session.Handle(), nil
}

// ListFiles returns the files a client completes @ mentions from: the project
// files as project-relative slash paths, or the entries of one directory when a
// path is named, which is how a mention reaches "~", "/" and "..". It backs the
// list_files command, so the terminal and the web client offer the same
// candidates.
func (a *App) ListFiles(ctx context.Context, path string) ([]string, error) {
	proj := a.current()
	if strings.TrimSpace(path) == "" {
		return files.New(proj.root, "").WithEnv(proj.env).Load(ctx)
	}

	return files.Dir(ctx, proj.root, path)
}

// ListSessions describes every main session of this project, newest first,
// marking the one the agent writes to. It backs the list_sessions command.
func (a *App) ListSessions() ([]session.Summary, error) {
	return session.List(a.sessionDB(), a.activeHandle())
}

// ListSessionsPage describes one page of the main sessions, newest first, and
// reports how many main sessions there are in total. It backs the paged
// list_sessions requests of the web picker.
func (a *App) ListSessionsPage(offset, limit int) ([]session.Summary, int, error) {
	return session.ListPage(a.sessionDB(), a.activeHandle(), offset, limit)
}

// DeleteSession removes one main session of this project and returns its handle.
// It backs the delete_session command. The session the agent writes to is
// refused: a session the user is in is not a row to throw away.
func (a *App) DeleteSession(path string) (string, error) {
	return session.Delete(a.sessionDB(), path, a.activeHandle())
}

// DeleteSessions removes every main session of this project except the one the
// agent writes to, and reports how many went. It backs the delete_all_sessions
// command.
func (a *App) DeleteSessions() (int, error) {
	return session.DeleteAll(a.sessionDB(), a.activeHandle())
}

// ResumeSession switches the running agent to an existing session of this
// project and returns its canonical handle. It backs the resume_session
// command. The project is read from disk again for the opened conversation, the
// way /new reads it.
func (a *App) ResumeSession(path string) (string, error) {
	// One read of the project: the database the reference is checked against
	// and the root the rebuild runs on must be the same project.
	proj := a.current()
	dbPath := session.ProjectDBPath(proj.globalDir, proj.root)

	// Only a session of this project's database can be opened: the command
	// carries a reference from a client, and the agent must not be steered
	// into an arbitrary session of another project.
	handle, err := session.Resolve(dbPath, path)
	if err != nil {
		return "", err
	}

	opened, err := a.reopenProject(proj.root, handle, "resuming a session", false)
	if err != nil {
		return "", err
	}

	return opened.session.Handle(), nil
}

// ForkSession rewinds the open session to the message entryID and deletes the
// history after it, in place: the session file is kept, so a fork is a rewind,
// not a copy. It backs the fork_session command and returns how many entries
// went.
func (a *App) ForkSession(entryID string) (int, error) {
	sess := a.Session()
	if sess == nil {
		return 0, fmt.Errorf("no open session to fork")
	}
	return sess.TruncateTo(entryID)
}

// sessionDB is the one session database of the open project.
func (a *App) sessionDB() string {
	proj := a.current()

	return session.ProjectDBPath(proj.globalDir, proj.root)
}

// activeHandle is the handle of the session the agent writes to, empty when it
// has none.
func (a *App) activeHandle() string {
	current := a.Session()
	if current == nil {
		return ""
	}

	return current.Handle()
}

// existingConfigPaths names the config files that are on disk, so /rtk path
// lists the files a project really has.
func existingConfigPaths(globalDir, projectDir string) []string {
	var out []string
	for _, path := range []string{
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	} {
		if _, err := os.Stat(path); err == nil {
			out = append(out, path)
		}
	}

	return out
}

// childGuidance collects the tooling-layer guidance of the enabled child-run
// roles, opened by the header that declares the delegated agents and names the
// door of every enabled role.
// A switched-off role says nothing, so a plain run keeps the note empty, the
// header with it, and the prefix unchanged.
func childGuidance(research, todoist child.Config) string {
	var roles []child.Role
	if research.Enabled {
		roles = append(roles, child.ResearchRole())
	}
	if todoist.Enabled {
		roles = append(roles, child.TodoistRole())
	}
	if len(roles) == 0 {
		return ""
	}

	notes := make([]string, 0, len(roles)+1)
	notes = append(notes, child.GuidanceHeader(roles...))
	for _, role := range roles {
		notes = append(notes, role.Note)
	}

	return joinNotes(notes...)
}

// joinNotes glues the feature guidance of the tooling layer into one note. Each
// feature says nothing when it is off, so a plain run keeps the note empty and
// the prefix unchanged.
func joinNotes(notes ...string) string {
	parts := make([]string, 0, len(notes))
	for _, note := range notes {
		if text := strings.TrimSpace(note); text != "" {
			parts = append(parts, text)
		}
	}

	return strings.Join(parts, "\n\n")
}

// runtimeNotes joins the runtime guidance under its own heading, and stays
// empty while all runtime features are off so a plain run pays nothing.
func runtimeNotes(notes ...string) string {
	text := joinNotes(notes...)
	if text == "" {
		return ""
	}

	return "# Runtime notes\n\n" + text
}
