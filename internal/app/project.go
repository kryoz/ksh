package app

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/anchor"
	"github.com/kryoz/ksh/internal/blackhole"
	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/lsp"
	"github.com/kryoz/ksh/internal/mcp"
	"github.com/kryoz/ksh/internal/memory"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/rtk"
	"github.com/kryoz/ksh/internal/session"
	"github.com/kryoz/ksh/internal/skills"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/web"
)

// envMu serializes the project builds of one process. A build applies the
// project's env files to the process and takes them back when it ends: two
// builds at once would read each other's keys, and a key the process already
// carries is not recorded as the project's own.
var envMu sync.Mutex

// project is the state of one project directory: the configuration its .ksh and
// the global home carry, the prompt compiled from them, the tools bound to the
// directory, the session family that stores its conversations, and the features
// the prompt names. A project switch builds a new one and swaps it into the
// agent, which is what makes a switch the equal of a `ksh` started in that
// directory.
type project struct {
	root       string
	globalDir  string
	projectDir string

	// env is the environment the project's env files carry, as KEY=value entries.
	// The keys are applied to the process for the build alone, so every program
	// this project starts later - the shell, a search binary, a language server -
	// is given them here.
	env []string

	catalog  *config.Catalog
	model    provider.Model
	provider provider.Provider

	compiler  *prompt.Compiler
	tools     *tools.Registry
	session   *session.Session
	servers   *lsp.Manager
	checks    *languageChecks
	optimizer *rtk.Optimizer

	// The MCP servers of the project: external tools the model reaches through
	// the tool registry, started for the whole session.
	mcpServers *mcp.Manager

	// reader and todoTool are kept because the wiring that needs the agent runs
	// after the registry is built.
	reader   *tools.ReadFile
	todoTool *tools.Todo

	// The language whose built-in profile opens the system slot, kept so the
	// template picker reports what the project runs on.
	lang string
	// The change style of the project, kept so the style picker reports what
	// the project runs on. An empty style is restrained.
	style string
	// The reasoning effort of the project config, empty when the key is
	// absent: it overrides the catalog value of any model the project opens
	// on, including a model carried over from the previous project.
	effort string
	// The project memory of this directory: the records, the index derived from
	// them and the layer the tools and the turn hook go through. Nil when the
	// project never turned the memory on.
	memory *memoryService

	// The feature configuration the wiring reads once the agent exists.
	rtkConfig        rtk.Config
	lspConfig        lsp.Config
	webConfig        web.Config
	mcpConfig        mcp.Config
	memoryConfig     memory.Config
	skillsConfig     skills.Config
	blackholeConfig  blackhole.Config
	researchConfig   child.Config
	todoistConfig    child.Config
	advisorConfig    advisor.Config
	researchModel    provider.Model
	researchBackend  provider.Provider
	todoistModel     provider.Model
	todoistBackend   provider.Provider
	researchModelErr error
	todoistModelErr  error

	// The skills of the project: the catalog the prompt lists and the files the
	// /skills command shows. Read once with the rest of the configuration.
	skillsSet      *skills.Set
	compactor      *blackhole.Feature
	researchRunner atomic.Pointer[child.Runner]
	researchSource childSource
	todoistRunner  atomic.Pointer[child.Runner]
	advisor        *advisor.Runtime

	// decorate is the tool decorator of the options, nil when none was given.
	// Tools that join the registry after the build go through it as well.
	decorate func(tools.Tool) tools.Tool
}

// buildProject assembles the project of opts.Root. Every part of it is read from
// disk here, once, so the running session carries one prompt and one
// configuration and the cached prefix does not move under the conversation.
func buildProject(opts Options, todos *tools.TodoStore) (*project, error) {
	root := opts.Root
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}

	// The environment files are applied first: the config sections below read
	// their env switches, and the catalog resolves an API key from the
	// environment, so the keys the project carries have to be in the process
	// before any of them runs.
	envMu.Lock()
	env, err := config.LoadEnv(absRoot)
	if err != nil {
		envMu.Unlock()

		return nil, err
	}
	// And they leave with the build. The process environment is one namespace:
	// projects that run side by side in one process would read each other's
	// keys, so the project keeps them as data and the programs it starts later
	// - the shell, a language server - take them from there, not from the
	// process.
	defer func() {
		env.Clear()
		envMu.Unlock()
	}()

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
	advisorConfig, err := config.LoadAdvisor(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	researchModel, researchBackend, researchModelErr := childBackend(catalog, researchConfig)
	todoistModel, todoistBackend, todoistModelErr := childBackend(catalog, todoistConfig)

	// The specialization profile is configuration too: read once at startup, so one
	// session carries one system prompt and the cached prefix does not move.
	primaryLang, err := config.LoadPrimaryLang(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}

	// The change style is configuration too: read once at startup, so one
	// session carries one system prompt and the cached prefix does not move.
	promptStyle, err := config.LoadPromptStyle(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	// The reasoning effort of the project overrides the catalog value of the
	// model: the same key in .ksh/config.json decides what every request of this
	// project asks the endpoint for.
	effort, err := config.LoadReasoningEffort(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	if effort != "" {
		if !provider.ValidEffort(effort) {
			return nil, fmt.Errorf("config %s: reasoningEffort %q is not a known effort; known efforts: %s",
				filepath.Join(projectDir, "config.json"), effort, strings.Join(provider.Efforts(), ", "))
		}
		model.ReasoningEffort = effort
	}

	// The MCP servers are read and started here, before the prompt: their tools
	// join the tool schema and their guidance rides in the tooling layer, so the
	// tool set of the session has to be settled before the prefix is built. A
	// server that does not come up is reported at the boundary and left out.
	mcpServers, mcpConfig, err := newMCP(globalDir, projectDir, absRoot, opts.ExtraMCP)
	if err != nil {
		return nil, err
	}
	mcpServers.Start(context.Background())

	// The project memory is read here for the same reason as the MCP servers:
	// its tools join the tool schema, so the tool set of the session has to be
	// settled before the prefix is built.
	memoryConfig, err := config.LoadMemory(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	mem, err := newMemoryService(absRoot, memoryConfig, catalog)
	if err != nil {
		return nil, err
	}
	// The snapshot of the memory joins the system prompt once per session:
	// the core it carries is configuration, and an edit on disk waits for
	// the next session, the way every prompt file does.
	memoryNote := mem.Snapshot(context.Background())
	// The skills are configuration too: read once at startup, so the catalog in
	// the tooling layer is the same bytes every turn of the session.
	skillsConfig, err := config.LoadSkills(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, err
	}
	skillSet := skills.Load(skillsConfig, globalDir, projectDir, absRoot)
	// The session is opened before the prompt: a resumed conversation stamps
	// its environment layer with the clock of its own start, read from the
	// session file name, so the cached prefix stays the one the engine holds.
	sess, err := openSession(globalDir, absRoot, opts)
	if err != nil {
		return nil, err
	}
	// A conversation runs on the model it was started with: the id its own file
	// records wins over the project default, and the project effort rides on top
	// of it the way it rides on the default. An explicit --model is not overruled.
	if opts.ModelID == "" && sess.Model() != "" {
		if saved, known := catalog.Get(sess.Model()); known {
			model = saved
			if effort != "" {
				model.ReasoningEffort = effort
			}
		}
	}

	compiler := prompt.New(prompt.Options{
		GlobalDir:   globalDir,
		ProjectDir:  projectDir,
		Root:        absRoot,
		LenientVars: opts.LenientVars,
		Model:       model,
		MemoryNote:  memoryNote,
		ToolingNote: joinNotes(skillSet.Note(), childGuidance(researchConfig, todoistConfig),
			runtimeNotes(optimizer.Note(), blackholeConfig.Note(), mcpServers.Note())),
		PrimaryLang: primaryLang,
		Style:       promptStyle,
		Stamp:       sess.Stamp(),
	})

	backend := opts.Provider
	if backend == nil {
		backend, err = provider.For(model)
		if err != nil {
			_ = sess.Close()
			return nil, err
		}
	}

	servers, lspConfig, err := newServers(globalDir, projectDir, absRoot, env.Environ())
	if err != nil {
		_ = sess.Close()

		return nil, err
	}

	pages, webConfig, err := newWeb(globalDir, projectDir)
	if err != nil {
		_ = sess.Close()
		_ = servers.Close()

		return nil, err
	}
	anchors := anchor.NewRegistry()
	drafts := tools.NewDrafts()
	checks := &languageChecks{servers: servers}

	// The decorator is asked for per project: a gate that keys its state by the
	// project it guards gets this project's root, and a server that runs many
	// projects never shares one gate's answers between them.
	decorate := decorateFor(opts.ToolDecorator, absRoot)

	// The read tool is built out of the registry list because its vision reader
	// points at the agent, which is wired after the registry exists.
	reader := tools.NewRead(absRoot, anchors)
	todoTool := tools.NewTodo(todos)
	registry := tools.NewRegistry(
		decorateAll(decorate,
			reader,
			tools.NewGrep(absRoot, "", anchors).WithEnv(env.Environ()),
			tools.NewFind(absRoot, "").WithEnv(env.Environ()),
			tools.NewReplace(absRoot, anchors).WithDrafts(drafts),
			tools.NewReplaceMatch(absRoot, anchors),
			tools.NewInsert(absRoot, anchors).WithDrafts(drafts),
			tools.NewUndo(absRoot, anchors),
			tools.NewWrite(absRoot, anchors).WithDrafts(drafts),
			todoTool,
			tools.NewTask(absRoot, opts.TaskControl),
			tools.NewBash(absRoot, "", 0).WithEnv(env.Environ()).WithRewriter(optimizer.Rewriter()),
		)...,
	)
	if servers.Enabled() {
		addTool(decorate, registry, tools.NewDiagnostics(absRoot, checks))
	}
	if pages.Config().Enabled {
		addTool(decorate, registry, tools.NewWebFetch(pages))
		if pages.Configured() {
			addTool(decorate, registry, tools.NewWebSearch(pages))
		}
	}
	for _, tool := range mem.tools() {
		addTool(decorate, registry, tool)
	}

	// The server tools join last: a name a harness tool owns stays with the
	// harness tool, and the refusal to add is reported to the user, not to the
	// model.
	mcpServers.Register(registry)

	return &project{
		root:             absRoot,
		globalDir:        globalDir,
		projectDir:       projectDir,
		env:              env.Environ(),
		catalog:          catalog,
		model:            model,
		provider:         backend,
		compiler:         compiler,
		tools:            registry,
		session:          sess,
		servers:          servers,
		mcpServers:       mcpServers,
		checks:           checks,
		optimizer:        optimizer,
		reader:           reader,
		todoTool:         todoTool,
		rtkConfig:        rtkConfig,
		lspConfig:        lspConfig,
		webConfig:        webConfig,
		mcpConfig:        mcpConfig,
		memoryConfig:     memoryConfig,
		skillsConfig:     skillsConfig,
		blackholeConfig:  blackholeConfig,
		researchConfig:   researchConfig,
		todoistConfig:    todoistConfig,
		advisorConfig:    advisorConfig,
		researchModel:    researchModel,
		researchBackend:  researchBackend,
		todoistModel:     todoistModel,
		todoistBackend:   todoistBackend,
		researchModelErr: researchModelErr,
		todoistModelErr:  todoistModelErr,
		lang:             primaryLang,
		style:            promptStyle,
		effort:           effort,
		memory:           mem,
		skillsSet:        skillSet,
		decorate:         decorate,
	}, nil
}

// wire joins the parts that need the agent: the vision flag of the read tool, the
// compaction feature with its recall tool, and the child runners with the tools
// that reach the model through them. They join the registry in the order the
// plain wiring left it, so a project switch keeps the tool list a client knows.
func (p *project) wire(agent *core.Agent, analyzer core.Analyzer) {
	// Inbox arrivals ride the agent's event stream from here: the memory bus
	// is the only place a proposal lands, and the agent is the only stream a
	// client reads. A project without memory forwards nothing.
	p.memory.forwardMemoryInbox(agent)
	// The read tool ships an image only when the running model sees images, and
	// the model is switched mid-session, so the flag is read through the agent.
	p.reader.WithVision(func() bool { return provider.SupportsVision(agent.Model()) })

	// The compaction feature reads the session through the agent, so /new,
	// /resume and a project switch leave it pointed at the file the agent writes
	// to. Its tool joins the registry the agent already holds.
	// Cross-session handles resolve the same file a memory session_ref names:
	// the project's session family, not the cwd.
	p.blackholeConfig.SessionsDir = sessionsDir(p.globalDir)
	p.compactor = blackhole.New(p.blackholeConfig, agent.Session)
	if p.blackholeConfig.Enabled {
		p.addTool(tools.NewRecall(recallSource{feature: p.compactor}))
	}

	// The child runners ride on the agent they run against, so they are built
	// after the wiring. The research tool joins the registry the agent already
	// holds; the todoist reaches the model through the todo tool's run op.
	for _, warning := range []struct {
		role string
		err  error
	}{{"research", p.researchModelErr}, {"todoist", p.todoistModelErr}} {
		if warning.err != nil {
			agent.Announce(context.Background(), "log", map[string]string{
				"level":   "warn",
				"message": warning.role + ": " + warning.err.Error() + "; using the parent's model",
			})
		}
	}
	for _, warning := range []struct{ role, text string }{
		{"research", p.researchConfig.Warning},
		{"todoist", p.todoistConfig.Warning},
	} {
		if warning.text != "" {
			agent.Announce(context.Background(), "log", map[string]string{
				"level":   "warn",
				"message": warning.role + ": " + warning.text,
			})
		}
	}
	researchOpts := p.childOptions(agent, analyzer, p.researchModel, p.researchBackend)
	p.researchRunner.Store(child.New(agent, child.ResearchRole(), p.researchConfig, researchOpts, nil))
	p.researchSource = childSource{
		runner:   &p.researchRunner,
		disabled: "the research mode is switched off: set research.enabled in config.json",
		after:    p.captureResearch,
	}
	if p.researchConfig.Enabled {
		p.addTool(tools.NewResearch(p.researchSource))
	}
	// A todoist edits files, so its run gets the post-edit checks the parent's edits get.
	todoistOpts := p.childOptions(agent, analyzer, p.todoistModel, p.todoistBackend)
	todoistOpts.Notify = p.checks
	p.todoistRunner.Store(child.New(agent, child.TodoistRole(), p.todoistConfig, todoistOpts, nil))
	if p.todoistConfig.Enabled {
		p.todoTool.WithRunner(childSource{runner: &p.todoistRunner, disabled: "the todoist mode is switched off: set todoist.enabled in config.json"})
	}
	if rt, err := p.startAdvisor(agent, analyzer); err != nil {
		agent.Announce(context.Background(), "log", map[string]string{"level": "warn", "message": "advisor: " + err.Error()})
	} else if rt != nil {
		p.advisor = rt
		agent.SetTurnEndHook(rt.Notify)
	}
}

// addTool joins a tool to the registry through the project's decorator, the way
// the tools of the build joined it, so a gate set in the options covers a tool
// that arrives after the build too.
func (p *project) addTool(tool tools.Tool) {
	p.tools.Add(decorateTool(p.decorate, tool))
}

// childOptions returns the shared runtime wiring of the two child roles.
func (p *project) childOptions(agent *core.Agent, analyzer core.Analyzer, model provider.Model, backend provider.Provider) child.Options {
	return child.Options{
		Root:       p.root,
		GlobalDir:  p.globalDir,
		ProjectDir: p.projectDir,
		Model:      model,
		Provider:   backend,
		// A child run's tool results enter its own history, which is the whole of
		// its context: without the parent's compaction one wide grep costs the run
		// a hundred kilotokens, and every later request of the run pays for it.
		Optimize: p.optimizer,
		Analyze:  analyzer,
	}
}

// setResearchRunner swaps the runner of the research role and keeps its tool in
// the registry in step with the role's enabled switch.
func (p *project) setResearchRunner(runner *child.Runner) {
	p.researchRunner.Store(runner)
	if runner.Config().Enabled {
		p.addTool(tools.NewResearch(p.researchSource))
	} else {
		p.tools.Remove("research")
	}
}

// setTodoistRunner swaps the runner of the todoist role and wires or unwires the
// todo tool's run op with the role's enabled switch.
func (p *project) setTodoistRunner(runner *child.Runner) {
	p.todoistRunner.Store(runner)
	if runner.Config().Enabled {
		p.todoTool.WithRunner(childSource{runner: &p.todoistRunner, disabled: "the todoist mode is switched off: set todoist.enabled in config.json"})
	} else {
		p.todoTool.WithRunner(nil)
	}
}

// parts is the agent's view of the project: the pieces a switch swaps together.
func (p *project) parts() core.ProjectParts {
	return core.ProjectParts{
		Session:  p.session,
		Tools:    p.tools,
		Compiler: p.compiler,
		Notify:   p.checks,
		Optimize: p.optimizer,
	}
}

// close releases the files and the servers of a project that is being left.
func (p *project) close() error {
	if p.advisor != nil {
		p.advisor.Stop()
		p.advisor = nil
	}
	sessionErr := error(nil)
	if p.session != nil {
		sessionErr = p.session.Close()
	}
	serverErr := error(nil)
	if p.servers != nil {
		serverErr = p.servers.Close()
	}
	mcpErr := error(nil)
	if p.mcpServers != nil {
		mcpErr = p.mcpServers.Close()
	}
	memoryErr := error(nil)
	if err := p.memory.close(); err != nil {
		memoryErr = err
	}

	if sessionErr != nil {
		return sessionErr
	}
	if serverErr != nil {
		return serverErr
	}
	if memoryErr != nil {
		return memoryErr
	}

	return mcpErr
}

// newWeb builds the web layer for the project: the search backend and the page
// reader, from the merged configuration and the environment overrides.
func newWeb(globalDir, projectDir string) (*web.Service, web.Config, error) {
	configured, err := config.LoadWeb(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, configured, err
	}

	return web.NewService(configured), configured, nil
}

// decorateFor asks the decorator factory of the options for the wrapper of one
// project; a factory that was never given leaves every tool as it is.
func decorateFor(factory func(root string) func(tools.Tool) tools.Tool, root string) func(tools.Tool) tools.Tool {
	if factory == nil {
		return nil
	}

	return factory(root)
}

// decorateTool wraps one tool with the decorator of the options; nil keeps the
// tool as it is.
func decorateTool(decorate func(tools.Tool) tools.Tool, tool tools.Tool) tools.Tool {
	if decorate == nil {
		return tool
	}

	return decorate(tool)
}

// addTool joins a tool to a registry through the decorator of the options.
func addTool(decorate func(tools.Tool) tools.Tool, registry *tools.Registry, tool tools.Tool) {
	registry.Add(decorateTool(decorate, tool))
}

// decorateAll applies the decorator of the options to a tool list.
func decorateAll(decorate func(tools.Tool) tools.Tool, items ...tools.Tool) []tools.Tool {
	if decorate == nil {
		return items
	}

	out := make([]tools.Tool, len(items))
	for i, item := range items {
		out[i] = decorate(item)
	}

	return out
}

// newServers loads the language server configuration and builds a manager for
// the project. Servers start lazily on the first check, so this is cheap, and
// the project environment rides along: a server started long after the build
// still starts with the keys of the project it belongs to.
func newServers(globalDir, projectDir, root string, env []string) (*lsp.Manager, lsp.Config, error) {
	configured, err := config.LoadLSP(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, configured, err
	}

	return lsp.NewManager(root, configured).WithEnv(env), configured, nil
}

// newMCP loads the MCP section and builds the manager of the project. The
// servers are declared, never discovered: an empty section costs nothing. The
// overrides of a client are merged last: an editor that names a server with
// the same name replaces the configured one whole.
func newMCP(globalDir, projectDir, root string, overrides []MCPServerOverride) (*mcp.Manager, mcp.Config, error) {
	configured, err := config.LoadMCP(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return nil, configured, err
	}
	for _, override := range overrides {
		if configured.Servers == nil {
			configured.Servers = map[string]mcp.ServerDef{}
		}
		configured.Servers[override.Name] = mcp.ServerDef{
			Name:    override.Name,
			Command: override.Command,
			Args:    override.Args,
			Env:     override.Env,
		}
	}

	return mcp.NewManager(root, configured), configured, nil
}

// childBackend resolves the catalog entry and provider of a role's model. An
// unknown id is reported at the boundary, never as a failed build: a global
// setting must not stop projects that never use the role.
func childBackend(catalog *config.Catalog, cfg child.Config) (provider.Model, provider.Provider, error) {
	if !cfg.Enabled || cfg.Model == "" {
		return provider.Model{}, nil, nil
	}
	model, ok := catalog.Get(cfg.Model)
	if !ok {
		return provider.Model{}, nil, fmt.Errorf("model %q is not in the catalog", cfg.Model)
	}
	backend, err := provider.For(model)
	if err != nil {
		return provider.Model{}, nil, err
	}

	return model, backend, nil
}
