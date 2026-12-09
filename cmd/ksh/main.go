package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/transport"
	"github.com/kryoz/ksh/internal/tui"
)

type cli struct {
	root    string
	model   string
	session string
	cont    bool
	lenient bool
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
		RunE:  c.runTUI,
	}
	root.PersistentFlags().StringVar(&c.root, "root", ".", "project root directory")
	root.PersistentFlags().StringVar(&c.model, "model", "", "model id from models.json")
	root.PersistentFlags().StringVar(&c.session, "session", "", "open this session JSONL file instead of a new one")
	root.PersistentFlags().BoolVar(&c.cont, "continue", false, "continue the most recent session of this project")
	root.PersistentFlags().BoolVar(&c.lenient, "lenient-vars", false, "leave unresolved template variables as literals")

	root.AddCommand(
		c.tuiCommand(),
		c.serveCommand(),
		c.printCommand(),
		c.analyzeCommand(),
		c.modelsCommand(),
	)

	// Runtime failures are operational, not usage mistakes: printing the
	// whole flag block after them buries the real message.
	for _, command := range root.Commands() {
		command.SilenceUsage = true
	}
	return root
}

func (c *cli) tuiCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "tui",
		Short: "Run the terminal client",
		RunE:  c.runTUI,
	}
}

// runTUI starts the client and spawns this same binary as the stdio backend.
func (c *cli) runTUI(cmd *cobra.Command, args []string) error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("resolving executable path: %w", err)
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	backend := append([]string{exe, "serve", "--stdio"}, c.backendFlags()...)
	opts, err := c.clientOptions(backend)
	if err != nil {
		return err
	}

	return tui.Run(ctx, opts)
}

// clientOptions builds the settings the terminal owns: the project root @
// completion lists files from, and the editor ctrl+g opens. Both belong to the
// client, not to the backend: the editor is the one the user types in, and the
// file list is walked from the terminal's working directory.
func (c *cli) clientOptions(backend []string) (tui.Options, error) {
	root := c.root
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return tui.Options{}, fmt.Errorf("resolving project root: %w", err)
	}

	globalDir, projectDir := config.DefaultPaths(absRoot)
	editor, err := config.LoadEditor(
		filepath.Join(globalDir, "config.json"),
		filepath.Join(projectDir, "config.json"),
	)
	if err != nil {
		return tui.Options{}, err
	}

	return tui.Options{Command: backend, Title: "ksh", Root: absRoot, Editor: editor}, nil
}

// backendFlags repeats the global flags for the spawned backend process.
func (c *cli) backendFlags() []string {
	var out []string
	if c.root != "" {
		out = append(out, "--root", c.root)
	}
	if c.model != "" {
		out = append(out, "--model", c.model)
	}
	if c.session != "" {
		out = append(out, "--session", c.session)
	}
	if c.cont {
		out = append(out, "--continue")
	}
	if c.lenient {
		out = append(out, "--lenient-vars")
	}
	return out
}

func (c *cli) newApp() (*app.App, error) {
	return app.New(app.Options{
		Root:        c.root,
		ModelID:     c.model,
		SessionPath: c.session,
		Continue:    c.cont,
		LenientVars: c.lenient,
	})
}

func (c *cli) serveCommand() *cobra.Command {
	var stdio bool

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve the ksh protocol over stdio",
		RunE: func(cmd *cobra.Command, args []string) error {
			if !stdio {
				return fmt.Errorf("only --stdio transport is implemented")
			}
			application, err := c.newApp()
			if err != nil {
				return err
			}
			defer func() { _ = application.Close() }()

			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()

			server := transport.NewServer(application.Agent, application.Catalog, application, application, application, application, os.Stdin, os.Stdout)
			return server.Serve(ctx)
		},
	}
	cmd.Flags().BoolVar(&stdio, "stdio", true, "serve JSONL records on stdin/stdout")
	return cmd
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
			for _, model := range application.Catalog.List() {
				_, _ = fmt.Fprintf(out, "%s\t%s\twindow=%d\tcache=%s\tvision=%t\n",
					model.ID, model.Provider, model.ContextWindow, model.CacheFormat, model.Vision)
			}
			return nil
		},
	}
}
