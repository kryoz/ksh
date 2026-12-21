// Package deps reports the external programs the harness calls and installs the
// ones a fresh machine lacks. ksh ships as one binary; every program it shells
// out to belongs to the machine, not to the build, so the doctor names them,
// says which tool calls them, and offers the command that installs them.
package deps

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/kryoz/ksh/internal/config"
)

// Timeouts of the external calls the doctor itself makes. A PATH lookup is
// instant; npm is a node process, so it is the one that can hang.
const (
	probeTimeout = 5 * time.Second
	fixTimeout   = 10 * time.Minute
)

// Manager is the system package manager the machine offers.
type Manager string

// The managers the doctor knows how to speak to. A machine with none of them
// gets a report with no install commands, which is the honest answer.
const (
	ManagerNone   Manager = ""
	ManagerBrew   Manager = "brew"
	ManagerApt    Manager = "apt"
	ManagerDnf    Manager = "dnf"
	ManagerPacman Manager = "pacman"
)

// Command is one install command: its argv, and whether it needs an
// administrator shell. An admin command is printed, never run.
type Command struct {
	Args  []string
	Admin bool
}

// String renders the command the way it has to be typed.
func (c Command) String() string {
	if c.Admin {
		return "sudo " + strings.Join(c.Args, " ")
	}

	return strings.Join(c.Args, " ")
}

// Requirement is one external program the harness calls.
type Requirement struct {
	// Name is the executable the harness looks for.
	Name string
	// Consumer names the tool that calls it, in words.
	Consumer string
	// Required is true when a tool stops working without the program.
	Required bool
	// Note is the guidance the report prints when no install command exists.
	Note string
	// Plan builds the install commands for one machine.
	Plan func(System) []Command
}

// Server is one language server the harness can start, as the LSP section names it.
type Server struct {
	Name    string
	Command string
}

// Options carries what the configuration says about the binaries: the rtk path
// the optimizer was told to call, the servers the LSP section declares, and the
// editor the client opens.
type Options struct {
	RTKBinary string
	Servers   []Server
	Editor    string
}

// System is what the machine offers: the platform, its package manager, and the
// per-user toolchains an install command can ride on.
type System struct {
	OS      string
	Arch    string
	Manager Manager
	Go      bool
	Npm     bool
	// NpmSafe is the npm global prefix being writable without an administrator
	// shell: a prefix under /usr/local needs sudo, one under the home does not.
	NpmSafe bool
	Rustup  bool
}

// Status is one requirement probed on this machine.
type Status struct {
	Req      Requirement
	Path     string
	Detail   string
	Commands []Command
}

// Found reports whether the program is where the harness can reach it.
func (s Status) Found() bool {
	return s.Path != ""
}

// Checker probes the requirements of one machine.
type Checker struct {
	sys  System
	reqs []Requirement
}

// Requirements returns the programs the harness calls, in report order. A
// program joins this table when a tool in the harness shells out to it; the
// install plan of a program the system manager owns is built by packagePlan.
func Requirements(sys System, opts Options) []Requirement {
	rtkBinary := strings.TrimSpace(opts.RTKBinary)
	if rtkBinary == "" {
		rtkBinary = "rtk"
	}

	reqs := []Requirement{
		{
			Name:     "rg",
			Consumer: "grep, find, the @ file list",
			Required: true,
			Plan:     packagePlan("ripgrep"),
		},
		{
			Name:     "/bin/sh",
			Consumer: "bash, /bash, the todoist role",
			Required: true,
			Note:     "the system shell: the platform ships it, and ksh has no shell of its own",
		},
		{
			Name:     "git",
			Consumer: "memory: the commit baseline of the stale check",
			Note:     "optional: without it the memory compares sources against the working copy",
		},
		{
			Name:     rtkBinary,
			Consumer: "bash command rewrite and output compaction",
			Note:     "the optimizer is optional: without it commands run unchanged",
			Plan:     packagePlan("rtk"),
		},
	}
	reqs = append(reqs, serverRequirements(opts.Servers)...)

	editor := strings.TrimSpace(opts.Editor)
	if editor == "" {
		editor = "nano"
	}
	reqs = append(reqs,
		Requirement{
			Name:     strings.Fields(editor)[0],
			Consumer: "the ctrl+g editor",
			Note:     "set editor.command in config.json to the editor this machine has",
		},
		Requirement{
			Name:     "golangci-lint",
			Consumer: "make lint, the check a contributor runs",
			Note:     "the lint step is a contributor's tool, not a runtime need",
			Plan:     goPlan("github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest"),
		},
	)

	return reqs
}

// serverRequirements turns the LSP server table into requirements, dropping the
// servers that share a command: typescript-language-server owns two language
// keys, and the machine installs the binary once.
func serverRequirements(servers []Server) []Requirement {
	seen := make(map[string]bool, len(servers))
	out := make([]Requirement, 0, len(servers))
	ordered := make([]Server, len(servers))
	copy(ordered, servers)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Command < ordered[j].Command })

	for _, server := range ordered {
		command := strings.TrimSpace(server.Command)
		if command == "" || seen[command] {
			continue
		}
		seen[command] = true
		out = append(out, Requirement{
			Name:     command,
			Consumer: "language server: " + server.Name,
			Note:     "a missing server is reported as a check that did not happen",
			Plan:     serverPlan(command),
		})
	}

	return out
}

// Detect reads the machine once: the package manager, and the toolchains an
// install command can ride on.
func Detect() System {
	sys := detectBase()
	if sys.Npm {
		sys.NpmSafe = npmPrefixSafe()
	}

	return sys
}

// detectBase is Detect without the npm prefix probe: that probe is a node
// process, and a check that installs nothing must not pay for it.
func detectBase() System {
	sys := System{OS: runtime.GOOS, Arch: runtime.GOARCH, Manager: detectManager()}
	sys.Go = found("go")
	sys.Npm = found("npm")
	sys.Rustup = found("rustup")

	return sys
}

// New returns a checker for one machine and its configuration.
func New(sys System, opts Options) *Checker {
	return &Checker{sys: sys, reqs: Requirements(sys, opts)}
}

// OptionsFromConfig reads the configuration that names the binaries: the rtk
// path the optimizer calls, the servers the LSP section declares, and the editor
// the client opens. It is the options a checker needs, read from the two config
// files of a project, so the doctor of a fresh machine runs without a model
// catalog.
func OptionsFromConfig(globalDir, projectDir string) (Options, error) {
	configs := []string{
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	}

	rtkConfig, err := config.LoadRTK(configs...)
	if err != nil {
		return Options{}, err
	}
	lspConfig, err := config.LoadLSP(configs...)
	if err != nil {
		return Options{}, err
	}
	editor, err := config.LoadEditor(configs...)
	if err != nil {
		return Options{}, err
	}

	servers := make([]Server, 0, len(lspConfig.Servers))
	for _, def := range lspConfig.Servers {
		servers = append(servers, Server{Name: def.Name, Command: def.Command})
	}

	return Options{RTKBinary: rtkConfig.Binary, Servers: servers, Editor: editor}, nil
}

// System returns the machine the checker probes.
func (c *Checker) System() System {
	return c.sys
}

// Scan probes every requirement and pairs it with the install commands this
// machine offers.
func (c *Checker) Scan(ctx context.Context) []Status {
	out := make([]Status, 0, len(c.reqs))
	for _, req := range c.reqs {
		if err := ctx.Err(); err != nil {
			return out
		}
		status := Status{Req: req}
		if path, err := exec.LookPath(req.Name); err == nil {
			status.Path = path
		} else {
			status.Detail = "command " + quote(req.Name) + " is not in PATH"
		}
		if req.Plan != nil {
			status.Commands = req.Plan(c.sys)
		}
		out = append(out, status)
	}

	return out
}

// RequiredMissing names the required programs this machine lacks. It is the
// startup check: no configuration, no install plan, and it speaks only about the
// tools that stop working.
func RequiredMissing(ctx context.Context) []string {
	checker := New(detectBase(), Options{})
	var out []string
	for _, status := range checker.Scan(ctx) {
		if status.Req.Required && !status.Found() {
			out = append(out, status.Req.Name)
		}
	}

	return out
}

// detectManager returns the first package manager the machine has. The order is
// the order of trust: Homebrew installs into a prefix the user owns, the system
// managers write to system directories.
func detectManager() Manager {
	for _, candidate := range []struct {
		command string
		manager Manager
	}{
		{"brew", ManagerBrew},
		{"apt-get", ManagerApt},
		{"dnf", ManagerDnf},
		{"pacman", ManagerPacman},
	} {
		if found(candidate.command) {
			return candidate.manager
		}
	}

	return ManagerNone
}

func found(name string) bool {
	_, err := exec.LookPath(name)

	return err == nil
}

// npmPrefixSafe asks npm where a global install lands and tests that the
// directory is writable by this user. A prefix that cannot be read counts as
// needing an administrator shell: the safe command is the one that cannot touch
// a system directory.
func npmPrefixSafe() bool {
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "npm", "config", "get", "prefix").Output()
	if err != nil {
		return false
	}
	prefix := strings.TrimSpace(string(out))
	if prefix == "" {
		return false
	}

	probe, err := os.MkdirTemp(prefix, ".ksh-doctor")
	if err != nil {
		return false
	}
	_ = os.RemoveAll(probe)

	return true
}

// packagePlan builds the commands for a package the system manager owns.
// Homebrew installs into a prefix the user owns, so it runs without sudo and is
// safe; the system managers write to system directories, so they are printed for
// the user to run.
func packagePlan(pkg string) func(System) []Command {
	return func(sys System) []Command {
		switch sys.Manager {
		case ManagerBrew:
			return []Command{{Args: []string{"brew", "install", pkg}}}
		case ManagerApt:
			return []Command{{Args: []string{"apt-get", "install", "-y", pkg}, Admin: true}}
		case ManagerDnf:
			return []Command{{Args: []string{"dnf", "install", "-y", pkg}, Admin: true}}
		case ManagerPacman:
			return []Command{{Args: []string{"pacman", "-S", "--noconfirm", pkg}, Admin: true}}
		default:
			return nil
		}
	}
}

// goPlan builds the per-user install command of a Go tool.
func goPlan(pkg string) func(System) []Command {
	return func(sys System) []Command {
		if !sys.Go {
			return nil
		}

		return []Command{{Args: []string{"go", "install", pkg}}}
	}
}

// npmPlan builds the global install command of an npm package. The command
// needs an administrator shell when npm's global prefix is not writable.
func npmPlan(pkgs ...string) func(System) []Command {
	return func(sys System) []Command {
		if !sys.Npm {
			return nil
		}
		args := append([]string{"npm", "install", "-g"}, pkgs...)

		return []Command{{Args: args, Admin: !sys.NpmSafe}}
	}
}

// serverPlan returns the install commands of one language server, in the order
// a user should try them.
func serverPlan(command string) func(System) []Command {
	plans := map[string]func(System) []Command{
		"gopls":                      goPlan("golang.org/x/tools/gopls@latest"),
		"typescript-language-server": npmPlan("typescript-language-server", "typescript"),
		"pyright-langserver":         npmPlan("pyright"),
		"rust-analyzer":              rustAnalyzerPlan,
	}
	if plan, ok := plans[command]; ok {
		return plan
	}

	return func(System) []Command { return nil }
}

// rustAnalyzerPlan prefers the rustup component: it is a per-user install of the
// toolchain the machine already has, and it needs no administrator shell.
func rustAnalyzerPlan(sys System) []Command {
	var out []Command
	if sys.Rustup {
		out = append(out, Command{Args: []string{"rustup", "component", "add", "rust-analyzer"}})
	}
	out = append(out, packagePlan("rust-analyzer")(sys)...)

	return out
}

// quote wraps one word in double quotes for the report.
func quote(word string) string {
	return "\"" + word + "\""
}
