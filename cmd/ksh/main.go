package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/kryoz/ksh/internal/acp"
	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/httpsrv"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
	"github.com/kryoz/ksh/internal/taskmgr"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/transport"
)

// defaultWebAddr is the address a bare `ksh serve` listens on: every interface
// of the host, so a client on another machine reaches it. The token is the only
// gate; --http 127.0.0.1:8787 puts it back to this machine alone.
const defaultWebAddr = "0.0.0.0:8787"

type cli struct {
	root    string
	model   string
	session string
	cont    bool
	lenient bool
	// decorate is the tool decorator of the run: a server that asks the user
	// before a mutating tool runs sets it before it builds its app, and every
	// other run leaves it nil.
	decorate func(root string) func(tools.Tool) tools.Tool
	// taskControl and taskConfigApply are closures over the process-wide task
	// manager created by ksh serve, filled before the first app is built.
	taskControl     func() tools.TaskController
	taskConfigApply func(config.TasksConfig)
}

func main() {
	if err := newRootCommand().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCommand() *cobra.Command {
	c := &cli{}

	root := &cobra.Command{
		Use:   "ksh",
		Short: "ksh agent harness",
		Long:  "Agent harness with layered system prompts, prompt-cache planning and pre-flight request analytics.",
		RunE:  c.runDefault,
	}
	root.PersistentFlags().StringVar(&c.root, "root", ".", "project root directory")
	root.PersistentFlags().StringVar(&c.model, "model", "", "model id from models.json")
	root.PersistentFlags().StringVar(&c.session, "session", "", "open this session handle or legacy session file instead of a new one")
	root.PersistentFlags().BoolVar(&c.cont, "continue", false, "continue the most recent session of this project")
	root.PersistentFlags().BoolVar(&c.lenient, "lenient-vars", false, "leave unresolved template variables as literals")

	root.AddCommand(
		c.serveCommand(),
		c.printCommand(),
		c.analyzeCommand(),
		c.modelsCommand(),
		c.doctorCommand(),
		c.codexLoginCommand(),
		c.memoryCommand(),
		c.acpCommand(),
		c.sessionsCommand(),
	)

	// Runtime failures are operational, not usage mistakes: printing the
	// whole flag block after them buries the real message.
	for _, command := range root.Commands() {
		command.SilenceUsage = true
	}
	return root
}

func (c *cli) newApp() (*app.App, error) {
	application, err := app.New(app.Options{
		Root:            c.root,
		ModelID:         c.model,
		SessionPath:     c.session,
		Continue:        c.cont,
		LenientVars:     c.lenient,
		ToolDecorator:   c.decorate,
		TaskControl:     c.taskControl,
		TaskConfigApply: c.taskConfigApply,
	})
	if err != nil {
		return nil, err
	}

	printMCPReport(application)

	return application, nil
}

// printMCPReport sends the report of the project's MCP servers to stderr: an MCP
// server that did not start is a fact about the machine, not about the
// conversation, and stdout stays the protocol.
func printMCPReport(application *app.App) {
	for _, line := range application.MCPReport() {
		_, _ = fmt.Fprintln(os.Stderr, line)
	}
}

// serveDeps wires the dispatcher of one project. The app answers the commands
// that reach its parts; the project switcher is the app for a client that owns
// the process and switches in place, and the registry for a server that runs
// many projects side by side.
func serveDeps(application *app.App, switcher transport.ProjectSwitcher,
	permissions transport.PermissionAnswerer, tasks transport.TaskManager) transport.Deps {
	return transport.Deps{
		Agent:       application.Agent,
		Catalog:     projectCatalog{app: application},
		Sessions:    application,
		RTK:         application,
		Doctor:      application,
		Research:    application,
		Advisor:     application,
		Compact:     application,
		Files:       application,
		Project:     switcher,
		Settings:    application,
		ConfigPanel: application,
		Memory:      application,
		Skills:      application,
		Usage:       application,
		Git:         application,
		Permissions: permissions,
		Tasks:       tasks,
	}
}

// serveProject wires one project into what the router routes to: its dispatcher
// and the event fan-out of its agent. The hub is the only consumer of the agent's
// event channel, so a project gets exactly one of them.
func serveProject(ctx context.Context, application *app.App, switcher transport.ProjectSwitcher,
	gates *transport.PermissionSet, tasks transport.TaskManager) *transport.Project {
	// The gate of this project answers through its dispatcher and reaches the
	// clients through its agent: a server that runs many projects never answers
	// one project's request through another's window.
	var permissions transport.PermissionAnswerer
	if gates != nil {
		gate := gates.For(application.Root())
		gate.Bind(application.Agent)
		permissions = gate
	}

	return &transport.Project{
		Root:       application.Root(),
		Dispatcher: transport.NewDispatcher(serveDeps(application, switcher, permissions, tasks)),
		Hub:        transport.NewHub(ctx, application.Agent.Events()),
	}
}

// taskManagerRef is the process-wide task manager seen by project dispatchers.
// It resolves through an atomic pointer because the router and its project
// opener are built before the manager that uses the router.
type taskManagerRef struct {
	ptr *atomic.Pointer[taskmgr.Manager]
}

func (r taskManagerRef) current() (*taskmgr.Manager, error) {
	mgr := r.ptr.Load()
	if mgr == nil {
		return nil, fmt.Errorf("task queue is not running")
	}
	return mgr, nil
}

func (r taskManagerRef) Create(ctx context.Context, params protocol.TaskCreateParams) (*protocol.Task, error) {
	mgr, err := r.current()
	if err != nil {
		return nil, err
	}
	return mgr.Create(ctx, params)
}

func (r taskManagerRef) Delete(ctx context.Context, params protocol.TaskDeleteParams) error {
	mgr, err := r.current()
	if err != nil {
		return err
	}
	return mgr.Delete(ctx, params)
}

func (r taskManagerRef) Edit(ctx context.Context, params protocol.TaskEditParams) (*protocol.Task, error) {
	mgr, err := r.current()
	if err != nil {
		return nil, err
	}
	return mgr.Edit(ctx, params)
}

func (r taskManagerRef) Reorder(ctx context.Context, params protocol.TaskReorderParams) ([]protocol.Task, error) {
	mgr, err := r.current()
	if err != nil {
		return nil, err
	}
	return mgr.Reorder(ctx, params)
}

func (r taskManagerRef) List(ctx context.Context, params protocol.TaskListParams) (protocol.TaskListPage, error) {
	mgr, err := r.current()
	if err != nil {
		return protocol.TaskListPage{}, err
	}
	return mgr.List(ctx, params)
}

func (r taskManagerRef) Get(ctx context.Context, id string) (protocol.TaskGetReport, error) {
	mgr, err := r.current()
	if err != nil {
		return protocol.TaskGetReport{}, err
	}
	return mgr.Get(ctx, id)
}

func (r taskManagerRef) Transition(ctx context.Context, params protocol.TaskTransitionParams) (*protocol.Task, error) {
	mgr, err := r.current()
	if err != nil {
		return nil, err
	}
	return mgr.Transition(ctx, params)
}

func (r taskManagerRef) Command(ctx context.Context, params protocol.TasksParams) (protocol.TasksStatus, error) {
	mgr, err := r.current()
	if err != nil {
		return protocol.TasksStatus{}, err
	}
	return mgr.Command(ctx, params)
}

func (r taskManagerRef) ForceStopProject(ctx context.Context, root string) (bool, error) {
	mgr := r.ptr.Load()
	if mgr == nil {
		return false, nil
	}
	return mgr.ForceStopProject(ctx, root)
}

func (r taskManagerRef) IsProjectLocked(root string) bool {
	mgr := r.ptr.Load()
	return mgr != nil && mgr.IsProjectLocked(root)
}

// localSwitch is the project command set of the client that owns the process: it
// switches the running app to another directory in place, and moves the server's
// maps along with it. Without the move, a web window reading the directory that
// was left keeps being answered by a project that has moved away from it.
type localSwitch struct {
	app      *app.App
	registry *app.Registry
	router   *transport.Router
	base     *transport.Project
}

func (s *localSwitch) ListProjects(path string) (json.RawMessage, error) {
	return s.app.ListProjects(path)
}

func (s *localSwitch) SetProject(path string) (json.RawMessage, error) {
	previous := s.app.Root()

	raw, err := s.app.SetProject(path)
	if err != nil {
		return nil, err
	}

	opened := s.app.Root()
	s.registry.Rename(previous, opened)
	s.router.Relocate(previous, opened, s.base)

	return raw, nil
}

// ForgetProject is the picker's remove of the client that owns the process: the
// row leaves the recent-project list, and no server map moves with it because the
// list is one file of the install, not a part of a running project.
func (s *localSwitch) ForgetProject(path string) (json.RawMessage, error) {
	return s.app.ForgetProject(path)
}

func (c *cli) serveCommand() *cobra.Command {
	var (
		stdio     bool
		httpAddr  string
		token     string
		allowBash bool
		paranoid  bool
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the ksh protocol: the web client by default, stdio with --stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			return c.runServe(cmd, stdio, httpAddr, token, allowBash, paranoid)
		},
	}
	cmd.Flags().BoolVar(&stdio, "stdio", true, "serve JSONL records on stdin/stdout (a bare serve runs the web client instead)")
	cmd.Flags().StringVar(&httpAddr, "http", "", "serve the web client on this address, e.g. 127.0.0.1:8787 (a bare serve listens on 0.0.0.0:8787)")
	cmd.Flags().StringVar(&token, "token", "", "access token for the web client (generated when empty)")
	cmd.Flags().BoolVar(&allowBash, "allow-bash", false, "let the web client run shell commands")
	cmd.Flags().BoolVar(&paranoid, "paranoid", false,
		"ask the web client for approval before a mutating tool runs (web transport only)")
	return cmd
}

func (c *cli) runDefault(cmd *cobra.Command, args []string) error {
	return c.runServe(cmd, false, "", "", false, false)
}

func (c *cli) runServe(cmd *cobra.Command, stdio bool, httpAddr, token string, allowBash, paranoid bool) error {
	stdio, httpAddr, err := resolveServeTransports(stdio, httpAddr, cmd.Flags().Changed)
	if err != nil {
		return err
	}

	// The gate is a web thing: a stdio client is a program the user
	// started, and an approval modal has no window to open in.
	var gates *transport.PermissionSet
	if !stdio {
		gates = transport.NewPermissionSet()
		if paranoid {
			c.decorate = gates.DecoratingForAll
		} else {
			c.decorate = gates.DecorateFor
		}
	}

	var managerHolder atomic.Pointer[taskmgr.Manager]
	c.taskControl = func() tools.TaskController {
		if mgr := managerHolder.Load(); mgr != nil {
			return mgr
		}
		return nil
	}
	c.taskConfigApply = func(cfg config.TasksConfig) {
		if mgr := managerHolder.Load(); mgr != nil {
			mgr.ApplyConfig(cfg)
		}
	}
	// The server runs many projects. The one it started on carries the
	// flags of the run, session file included; the registry adopts it, so
	// a client that names its root addresses the running app and not a
	// second one built over the same directory.
	application, err := c.newApp()
	if err != nil {
		return err
	}

	registry := app.NewRegistry(app.Options{
		ModelID:         c.model,
		LenientVars:     c.lenient,
		ToolDecorator:   c.decorate,
		TaskControl:     c.taskControl,
		TaskConfigApply: c.taskConfigApply,
	})
	registry.Adopt(application)
	defer func() { _ = registry.Close() }()

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	tasks := taskManagerRef{ptr: &managerHolder}
	base := serveProject(ctx, application, registry.Switcher(application.Root()), gates, tasks)
	// The router lives as long as the server: a project it opens for one
	// request keeps its event fan-out after that request is answered.
	router := transport.NewRouter(ctx, application.Root(), func(life context.Context, root string) (*transport.Project, error) {
		opened, err := registry.Open(root)
		if err != nil {
			return nil, err
		}
		printMCPReport(opened)

		return serveProject(life, opened, registry.Switcher(opened.Root()), gates, tasks), nil
	})
	router.Seed(base)

	var manager *taskmgr.Manager
	var taskStore *taskmgr.Store
	if httpAddr != "" {
		globalDir, _ := config.DefaultPaths(application.Root())
		globalConfig := filepath.Join(globalDir, "config.json")
		taskStore, err = taskmgr.Open(filepath.Join(globalDir, "tasks.db"))
		if err != nil {
			return err
		}
		cfg, err := config.LoadTasks(globalConfig)
		if err != nil {
			_ = taskStore.Close()
			return err
		}
		manager, err = taskmgr.New(ctx, taskmgr.Options{
			Store:        taskStore,
			Router:       router,
			Projects:     registry,
			GlobalConfig: globalConfig,
			Config:       cfg,
		})
		if err != nil {
			_ = taskStore.Close()
			return err
		}
		defer func() { _ = manager.Close() }()
		managerHolder.Store(manager)
	}

	out := cmd.ErrOrStderr()
	if httpAddr != "" {
		if token == "" {
			// The token is the only thing between a browser and the
			// agent, so it is generated rather than left empty.
			if token, err = randomToken(); err != nil {
				return err
			}
		}
		listener, err := net.Listen("tcp", httpAddr)
		if err != nil {
			return fmt.Errorf("listening on %s: %w", httpAddr, err)
		}
		// A bind outside loopback is answered under any name: a
		// client on another machine types an address the server
		// cannot know up front. The token and Origin checks stay.
		bindHost, _, _ := net.SplitHostPort(httpAddr)
		loopback := isLoopbackBind(bindHost)
		web := httpsrv.New(ctx, router, httpsrv.Options{
			Token:       token,
			AllowBash:   allowBash,
			ExtraHosts:  []string{bindHost},
			AnyHost:     !loopback,
			TaskHub:     manager.Events(),
			Attachments: taskStore,
		})
		if !loopback {
			_, _ = fmt.Fprintf(out, "ksh web: listening on %s, reachable from every "+
				"interface; the token is the only gate\n", httpAddr)
		}
		_, _ = fmt.Fprintf(out, "ksh web: http://%s/?token=%s\n", displayAddr(bindHost, listener.Addr()), token)
		go func() {
			if err := web.Serve(ctx, listener); err != nil {
				_, _ = fmt.Fprintf(out, "ksh web: %v\n", err)
			}
		}()
	}

	if !stdio {
		<-ctx.Done()
		return nil
	}

	// The stdio client owns the process it talks to, so its switch moves the
	// running project in place - and the switch reports where it went, which
	// is what keeps a web window on the project it addressed.
	server := transport.NewServer(
		serveDeps(application, &localSwitch{app: application, registry: registry, router: router, base: base}, nil, tasks),
		base.Hub, os.Stdin, os.Stdout,
	)
	return server.Serve(ctx)
}

// acpCommand is the entry point an editor launches: `ksh acp` speaks Agent
// Client Protocol v1 on stdin/stdout. The project is the cwd of session/new,
// not --root: the editor names the directory of the worktree it opened. Every
// mutating tool asks the editor for permission before it runs.
func (c *cli) acpCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "acp",
		Short: "Serve Agent Client Protocol (ACP) v1 on stdin/stdout for an editor (Zed, JetBrains)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			// The gate is built before the registry: the tools of every project
			// the registry opens are wrapped in it, and the server binds the
			// gate to the connection for the life of the run.
			gate := acp.NewGate()
			registry := app.NewRegistry(app.Options{
				ModelID:     c.model,
				LenientVars: c.lenient,
				// One ACP connection serves one project, so the root the factory is
				// asked for is the one the gate already answers.
				ToolDecorator: func(root string) func(tools.Tool) tools.Tool {
					gate.SetRoot(root)
					return gate.Decorate
				},
			})
			defer func() { _ = registry.Close() }()

			server := acp.NewServer(acp.Options{
				Opener:    &acpOpener{registry: registry, errOut: cmd.ErrOrStderr()},
				Gate:      gate,
				AgentInfo: acp.AgentInfo{Name: "ksh", Version: buildVersion()},
				ErrOut:    cmd.ErrOrStderr(),
			}, os.Stdin, os.Stdout)

			return server.Serve(ctx)
		},
	}
}

// acpOpener opens the project of a session/new cwd through the registry, the
// way the web server opens a project: built once, kept for the life of the
// process, its events fanned out by one hub for the life of the connection.
type acpOpener struct {
	mu       sync.Mutex
	registry *app.Registry
	errOut   io.Writer
	opened   bool
}

// Open implements acp.Opener. One connection opens one project: a second call
// is refused rather than building a second hub on the agent's event channel.
// The client MCP servers ride into the first build; a project that is open
// already keeps its servers, because a rebuild would move the prefix.
func (o *acpOpener) Open(ctx context.Context, cwd string, servers []acp.MCPServer) (acp.Project, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.opened {
		if len(servers) > 0 {
			_, _ = fmt.Fprintf(o.errOut, "ksh acp: the project is open already; %d client mcpServers were not applied\n", len(servers))
		}

		return acp.Project{}, fmt.Errorf("the project of this connection is already open")
	}
	o.opened = true
	overrides := make([]app.MCPServerOverride, 0, len(servers))
	for _, server := range servers {
		overrides = append(overrides, app.MCPServerOverride{
			Name:    server.Name,
			Command: server.Command,
			Args:    server.Args,
			Env:     server.Env,
		})
	}
	application, err := o.registry.OpenWith(cwd, func(opts *app.Options) {
		opts.ExtraMCP = overrides
	})
	if err != nil {
		return acp.Project{}, err
	}
	for _, line := range application.MCPReport() {
		_, _ = fmt.Fprintln(o.errOut, line)
	}

	return acp.Project{
		Root: application.Root(),
		// The ACP connection asks through its own gate, not the web one.
		Dispatcher: transport.NewDispatcher(serveDeps(application, nil, nil, nil)),
		Hub:        transport.NewHub(ctx, application.Agent.Events()),
	}, nil
}

// buildVersion names the binary in the initialize answer: the version the
// module was built as, else the revision it was built from.
func buildVersion() string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "dev"
	}
	if info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	for _, setting := range info.Settings {
		if setting.Key == "vcs.revision" && setting.Value != "" {
			return setting.Value
		}
	}

	return "dev"
}

// resolveServeTransports turns the two transport flags into what a run opens.
// A bare `ksh serve` serves the web client on the default address; naming a
// flag hands the choice back to the caller.
func resolveServeTransports(stdio bool, httpAddr string, changed func(string) bool) (bool, string, error) {
	if !changed("stdio") && !changed("http") {
		return false, defaultWebAddr, nil
	}
	// A web server has no stdin to read: with --http given and --stdio not
	// asked for, the stdio loop stays off, or its EOF would end the process
	// and take the web server down with it.
	if httpAddr != "" && !changed("stdio") {
		stdio = false
	}
	if !stdio && httpAddr == "" {
		return false, "", fmt.Errorf("choose a transport: --stdio, or --http with an address")
	}

	return stdio, httpAddr, nil
}

// isLoopbackBind reports whether the web server is bound to this machine only,
// which is what keeps the Host allowlist on the rebinding rules.
func isLoopbackBind(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// displayAddr is the link the run prints: a wildcard bind is not a place a
// browser can open, so the link names the loopback address of this machine.
func displayAddr(bindHost string, addr net.Addr) string {
	_, port, err := net.SplitHostPort(addr.String())
	if err != nil || !isWildcardBind(bindHost) {
		return addr.String()
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// isWildcardBind reports a bind that is no single address: every interface.
func isWildcardBind(host string) bool {
	ip := net.ParseIP(host)
	return host == "" || (ip != nil && ip.IsUnspecified())
}

// projectCatalog reads the model catalog of the project the app is on. A project
// switch replaces that catalog, so the dispatcher asks the app instead of the
// catalog it was handed at startup.
type projectCatalog struct {
	app *app.App
}

// Get implements transport.ModelCatalog.
func (c projectCatalog) Get(id string) (provider.Model, bool) {
	return c.app.Catalog().Get(id)
}

// List implements transport.ModelCatalog.
func (c projectCatalog) List() []provider.Model {
	return c.app.Catalog().List()
}

// randomToken returns a 128 bit hex token for the web client.
func randomToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generating an access token: %w", err)
	}

	return hex.EncodeToString(buf), nil
}

func (c *cli) printCommand() *cobra.Command {
	var promptText string

	cmd := &cobra.Command{
		Use:   "print",
		Short: "Run one prompt and print the answer",
		RunE: func(cmd *cobra.Command, args []string) error {
			if promptText == "" && len(args) > 0 {
				promptText = args[0]
			}
			if promptText == "" {
				return fmt.Errorf("pass -p or a positional prompt")
			}

			application, err := c.newApp()
			if err != nil {
				return err
			}
			defer func() { _ = application.Close() }()

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			out := cmd.OutOrStdout()
			errOut := cmd.ErrOrStderr()
			if err := application.Agent.Prompt(ctx, promptText); err != nil {
				return err
			}

			for event := range application.Agent.Events() {
				switch event.Type {
				case protocol.EventTextDelta:
					var data protocol.TextDeltaData
					if err := json.Unmarshal(event.Data, &data); err == nil {
						_, _ = fmt.Fprint(out, data.Text)
					}
				case protocol.EventToolEnd:
					var data protocol.ToolEndData
					if err := json.Unmarshal(event.Data, &data); err == nil {
						_, _ = fmt.Fprintf(errOut, "[tool %s]\n", data.Name)
					}
				case protocol.EventLog:
					var data protocol.LogData
					if err := json.Unmarshal(event.Data, &data); err == nil {
						_, _ = fmt.Fprintf(errOut, "[%s] %s\n", data.Level, data.Message)
					}
				case protocol.EventAgentSettled:
					_, _ = fmt.Fprintln(out)
					return nil
				}
			}
			return nil
		},
	}
	cmd.Flags().StringVarP(&promptText, "prompt", "p", "", "prompt text")
	return cmd
}

func (c *cli) analyzeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "analyze",
		Short: "Print structural analytics for the next request without sending it",
		RunE: func(cmd *cobra.Command, args []string) error {
			application, err := c.newApp()
			if err != nil {
				return err
			}
			defer func() { _ = application.Close() }()

			report, verdict, err := application.Agent.Preview()
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			if len(report) > 0 {
				_, _ = fmt.Fprintln(out, string(report))
			} else {
				_, _ = fmt.Fprintln(out, `{"verdict":"ok"}`)
			}
			if verdict == "block" {
				return fmt.Errorf("request blocked")
			}
			return nil
		},
	}
}

func (c *cli) modelsCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "models",
		Short: "List configured models",
		RunE: func(cmd *cobra.Command, args []string) error {
			application, err := c.newApp()
			if err != nil {
				return err
			}
			defer func() { _ = application.Close() }()

			out := cmd.OutOrStdout()
			for _, model := range application.Catalog().List() {
				_, _ = fmt.Fprintf(out, "%s\t%s\twindow=%d\tvision=%t\n",
					model.ID, model.Provider, model.ContextWindow, model.Vision)
			}
			return nil
		},
	}
}
