// Package app wires configuration, session, provider and agent into one
// runnable object shared by the serve, print and tui modes.
package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/files"
	"github.com/kryoz/ksh/internal/lsp"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/rtk"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/web"
)

// sessionExt is the file extension that marks a session file of a family.
const sessionExt = ".jsonl"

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
}

// App owns the running agent and its parts.
type App struct {
	Agent   *core.Agent
	Catalog *config.Catalog
	Model   provider.Model

	// Todos holds the session todo list the todo tool reads and commits; it
	// hydrates from the active session branch on every session switch.
	Todos *tools.TodoStore

	// root, globalDir and projectDir are kept so a new session can name the
	// next file of the same project family, and so /detect-lang knows which
	// config file to write.
	root       string
	globalDir  string
	projectDir string

	// servers holds the language servers of this project, if any are running.
	servers *lsp.Manager
	// optimizer is the rtk feature: command rewriting and output compaction.
	optimizer *rtk.Optimizer
	// compactor is the blackhole feature: deterministic compaction and recall.
	compactor *blackhole.Feature
	// runner is the research mode: the child agent builder the /research
	// command and the research tool share.
	runner *child.Runner
}

// Session returns the session the agent is writing to. It is a method, not a
// field, because /new swaps the session under the agent's feet: a stored
// pointer would go stale on the first rotation.
func (a *App) Session() *session.Session {
	return a.Agent.Session()
}

// New builds an app for the given project root.
func New(opts Options) (*App, error) {
	root := opts.Root
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}

	globalDir, projectDir := config.DefaultPaths(absRoot)
	catalog, err := config.LoadCatalog(
		filepath.Join(globalDir, "models.json"),
		filepath.Join(projectDir, "models.json"),
	)
	if err != nil {
		return nil, err
	}

	model, err := pickModel(catalog, opts.ModelID)
	if err != nil {
		return nil, err
	}

	// The optimizer is built before the prompt: its guidance rides in the
	// tooling layer, so the prompt has to know what the feature will do.
	rtkConfig, err := config.LoadRTK(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	optimizer := rtk.New(rtkConfig)
	optimizer.SetConfigPaths(existingConfigPaths(globalDir, projectDir)...)

	// The compaction feature is read here for the same reason: its guidance
	// rides in the tooling layer, and its tool joins the tool schema.
	blackholeConfig, err := config.LoadBlackhole(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	// The child-run modes are read here for the same reason: the tools they
	// reach the model through join the tool schema, so the prompt names them
	// in the same layer.
	researchConfig, err := config.LoadResearch(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	todoistConfig, err := config.LoadTodoist(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	// The language profile is configuration too: read once at startup, so one
	// session carries one system prompt and the cached prefix does not move.
	primaryLang, err := config.LoadPrimaryLang(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	compiler := prompt.New(prompt.Options{
		GlobalDir:   globalDir,
		ProjectDir:  projectDir,
		Root:        absRoot,
		LenientVars: opts.LenientVars,
		Model:       model,
		ToolingNote: joinNotes(optimizer.Note(), blackholeConfig.Note(), childGuidance(researchConfig, todoistConfig)),
		PrimaryLang: primaryLang,
	})

	sess, err := openSession(globalDir, absRoot, opts)
	if err != nil {
		return nil, err
	}

	backend, err := provider.For(model)
	if err != nil {
		_ = sess.Close()
		return nil, err
	}

	analyzer := opts.Analyze
	if analyzer == nil {
		analyzer = DefaultAnalyzer()
	}

	servers, err := newServers(globalDir, projectDir, absRoot)
	if err != nil {
		_ = sess.Close()

		return nil, err
	}
	anchors := anchor.NewRegistry()
	checks := &languageChecks{servers: servers}

	// The read tool is built out of the registry list because its vision reader
	// points at the agent, which is wired after the registry exists.
	reader := tools.NewRead(absRoot, anchors)
	todos := tools.NewTodoStore()
	todoTool := tools.NewTodo(todos)
	// The reminders watch the store the tool writes: their notes ride the tail
	// of the request, so a model that leaves the list behind is called back
	// without a byte moving in the cached prefix.
	reminders := tools.NewTodoReminders(todos)
	registry := tools.NewRegistry(
		reader,
		tools.NewGrep(absRoot, "", anchors),
		tools.NewFind(absRoot, ""),
		tools.NewReplace(absRoot, anchors),
		tools.NewReplaceMatch(absRoot, anchors),
		tools.NewInsert(absRoot, anchors),
		tools.NewUndo(absRoot, anchors),
		tools.NewWrite(absRoot, anchors),
		todoTool,
		tools.NewBash(absRoot, "", 0).WithRewriter(optimizer.Rewriter()),
	)
	if servers.Enabled() {
		registry.Add(tools.NewDiagnostics(absRoot, checks))
	}

	pages, err := newWeb(globalDir, projectDir)
	if err != nil {
		_ = sess.Close()

		return nil, err
	}
	if pages.Config().Enabled {
		registry.Add(tools.NewWebFetch(pages))
		if pages.Configured() {
			registry.Add(tools.NewWebSearch(pages))
		}
	}

	agent := core.New(core.Config{
		Model:     model,
		Provider:  backend,
		Session:   sess,
		Tools:     registry,
		Compiler:  compiler,
		Analyze:   analyzer,
		Notify:    checks,
		Optimize:  optimizer,
		Reminders: reminders,
		Tail:      reminders.MidRun,
		Speed:     provider.ProbeSpeed,
	})

	// The read tool ships an image only when the running model sees images, and
	// the model is switched mid-session, so the flag is read through the agent.
	reader.WithVision(func() bool { return provider.SupportsVision(agent.Model()) })
	// The todo store saves through the agent, so a session swap never leaves it
	// writing into a closed file; the list of the opened session hydrates here.
	todos.WithSave(todoSaver(agent))
	hydrateTodos(todos, sess)
	// The compaction feature reads the session through the agent, so /new and
	// /resume leave it pointed at the file the agent writes to. Its tool joins
	// the registry the agent already holds.
	compactor := blackhole.New(blackholeConfig, agent.Session)
	if blackholeConfig.Enabled {
		registry.Add(tools.NewRecall(recallSource{feature: compactor}))
	}
	// The child runners ride on the agent they run against, so they are built
	// after the wiring. The research tool joins the registry the agent already
	// holds; the todoist reaches the model through the todo tool's run op.
	childOpts := child.Options{
		Root:        absRoot,
		GlobalDir:   globalDir,
		ProjectDir:  projectDir,
		SessionsDir: sessionsDir(globalDir),
		// A child run's tool results enter its own history, which is the whole of
		// its context: without the parent's compaction one wide grep costs the run
		// a hundred kilotokens, and every later request of the run pays for it.
		Optimize: optimizer,
		Analyze:  analyzer,
	}
	runner := child.New(agent, child.ResearchRole(), researchConfig, childOpts, nil)
	if researchConfig.Enabled {
		registry.Add(tools.NewResearch(childSource{runner: runner}))
	}
	// A todoist edits files, so its run gets the post-edit checks the parent's edits get.
	todoistOpts := childOpts
	todoistOpts.Notify = checks
	todoist := child.New(agent, child.TodoistRole(), todoistConfig, todoistOpts, nil)
	if todoistConfig.Enabled {
		todoTool.WithRunner(childSource{runner: todoist})
	}

	return &App{
		Agent:      agent,
		Catalog:    catalog,
		Model:      model,
		Todos:      todos,
		runner:     runner,
		root:       absRoot,
		globalDir:  globalDir,
		projectDir: projectDir,
		servers:    servers,
		optimizer:  optimizer,
		compactor:  compactor,
	}, nil
}

// Close releases the session file and stops the language servers.
func (a *App) Close() error {
	sessionErr := a.Session().Close()

	serverErr := error(nil)
	if a.servers != nil {
		serverErr = a.servers.Close()
	}
	if sessionErr != nil {
		return sessionErr
	}

	return serverErr
}

// RTK answers the /rtk command. The report is pre-rendered text: the feature
// explains switches and savings in words, and every client shows the same
// lines without knowing the shape of a config struct.
func (a *App) RTK(ctx context.Context, action string) (json.RawMessage, error) {
	var text string

	switch action {
	case "", "show":
		text = a.optimizer.Status(ctx)
	case "path":
		text = strings.Join(a.optimizer.ConfigPaths(), "\n")
	case "verify":
		text = a.optimizer.Verify(ctx)
	case "stats":
		text = a.optimizer.Stats()
	case "clear-stats":
		text = a.optimizer.ClearStats()
	case "reset":
		text = a.optimizer.Reset()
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

// newWeb builds the web layer for the project: the search backend and the page
// reader, from the merged configuration and the environment overrides.
func newWeb(globalDir, projectDir string) (*web.Service, error) {
	configured, err := config.LoadWeb(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	return web.NewService(configured), nil
}

// newServers loads the language server configuration and builds a manager for
// the project. Servers start lazily on the first check, so this is cheap.
func newServers(globalDir, projectDir, root string) (*lsp.Manager, error) {
	configured, err := config.LoadLSP(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	return lsp.NewManager(root, configured), nil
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

// openSession resolves the session file for one run and opens it. An explicit
// path wins; --continue picks the most recent session of the project; the
// default is a fresh file, so a plain `ksh` never inherits an old conversation.
func openSession(globalDir, root string, opts Options) (*session.Session, error) {
	if opts.SessionPath != "" {
		return session.Open(opts.SessionPath)
	}

	dir, prefix := sessionFamily(globalDir, root)
	if opts.Continue {
		latest, found, err := session.Latest(dir, prefix)
		if err != nil {
			return nil, err
		}
		if found {
			return session.Open(latest)
		}
	}

	return session.Open(newSessionPath(dir, prefix))
}

// NewSession starts a fresh session in place, returning its path. It backs the
// new_session command: a running client gets a clean conversation without a
// restart. The file is not written here: a session that stays empty leaves no
// file behind.
func (a *App) NewSession() (string, error) {
	dir, prefix, err := a.family()
	if err != nil {
		return "", err
	}

	return a.openAsSession(newSessionPath(dir, prefix))
}

// ListFiles returns the project files a client completes @ mentions from, as
// project-relative slash paths. It backs the list_files command, so the terminal
// and the web client offer the same candidates.
func (a *App) ListFiles(ctx context.Context) ([]string, error) {
	return files.New(a.root, "").Load(ctx)
}

// ListSessions describes every session file of this project, newest first,
// marking the one the agent writes to. It backs the list_sessions command.
func (a *App) ListSessions() ([]session.Summary, error) {
	dir, prefix, err := a.family()
	if err != nil {
		return nil, err
	}

	return session.List(dir, prefix, a.activePath())
}

// DeleteSession removes one session file of this project and returns its path.
// It backs the delete_session command. The file the agent writes to is refused:
// a session the user is in is not a row to throw away.
func (a *App) DeleteSession(path string) (string, error) {
	dir, prefix, err := a.family()
	if err != nil {
		return "", err
	}

	return session.Delete(dir, prefix, path, a.activePath())
}

// DeleteSessions removes every session file of this project except the one the
// agent writes to, and reports how many went. It backs the delete_all_sessions
// command.
func (a *App) DeleteSessions() (int, error) {
	dir, prefix, err := a.family()
	if err != nil {
		return 0, err
	}

	return session.DeleteAll(dir, prefix, a.activePath())
}

// ResumeSession switches the running agent to an existing session file of this
// project and returns its path. It backs the resume_session command.
func (a *App) ResumeSession(path string) (string, error) {
	dir, prefix, err := a.family()
	if err != nil {
		return "", err
	}

	// Only a file of this project's family can be opened: the command carries a
	// path from a client, and the agent must not be steered into an arbitrary
	// file of the session directory.
	abs, err := session.FamilyPath(dir, prefix, path)
	if err != nil {
		return "", err
	}

	return a.openAsSession(abs)
}

// family resolves the session directory and the name prefix of this project.
func (a *App) family() (dir, prefix string, err error) {
	root, err := filepath.Abs(a.root)
	if err != nil {
		return "", "", fmt.Errorf("resolving project root: %w", err)
	}

	dir, prefix = sessionFamily(a.globalDir, root)

	return dir, prefix, nil
}

// activePath is the file the agent writes to, empty when it has none.
func (a *App) activePath() string {
	current := a.Session()
	if current == nil {
		return ""
	}

	return current.Path()
}

// openAsSession opens path as the agent's session and closes the file the agent
// used before, so a running client switches conversations without a restart. A
// turn in progress refuses the switch: its messages would be split over two
// files, and the todo list of the replaced conversation would be swapped under it.
func (a *App) openAsSession(path string) (string, error) {
	sess, err := session.Open(path)
	if err != nil {
		return "", err
	}

	previous, ok := a.Agent.TrySetSession(sess)
	if !ok {
		_ = sess.Close()

		return "", errors.New("a turn is running: abort it before switching the session file")
	}
	// The todo list belongs to the conversation: the new branch's list replaces
	// the old one, and a fresh session starts empty.
	hydrateTodos(a.Todos, sess)
	if previous != nil {
		if err := previous.Close(); err != nil {
			return sess.Path(), fmt.Errorf("switching session file: %w", err)
		}
	}

	return sess.Path(), nil
}

// sessionFamily returns the directory of a project's sessions and the name
// prefix every file of the project shares, which is what makes a family
// searchable for --continue.
func sessionFamily(globalDir, root string) (dir, prefix string) {
	sum := sha256.Sum256([]byte(root))
	return filepath.Join(globalDir, "sessions"),
		fmt.Sprintf("%s-%s", filepath.Base(root), hex.EncodeToString(sum[:4]))
}

// newSessionPath returns a fresh, collision-free file name of the family. The
// timestamp is millisecond-precise: two runs started in the same second are
// still two files, which is what makes --continue meaningful.
func newSessionPath(dir, prefix string) string {
	stamp := time.Now().UTC().Format("20060102-150405.000")

	return filepath.Join(dir, prefix+"-"+stamp+sessionExt)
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
