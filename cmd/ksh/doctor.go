package main

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/deps"
)

// doctorCommand checks the external programs ksh shells out to. It is the entry
// point of a fresh machine: it reads the two config files and the PATH, and it
// needs no model catalog, so it runs before models.json exists.
func (c *cli) doctorCommand() *cobra.Command {
	var fix bool

	cmd := &cobra.Command{
		Use:   "doctor",
		Short: "Check the external programs ksh calls; --fix installs the safe ones",
		RunE: func(cmd *cobra.Command, args []string) error {
			root := c.root
			if root == "" {
				root = "."
			}
			absRoot, err := filepath.Abs(root)
			if err != nil {
				return fmt.Errorf("resolving project root: %w", err)
			}
			// The environment files carry the switches the config sections read,
			// KSH_RTK_BINARY among them, so the report names the machine the
			// session will actually run on.
			if _, err := config.LoadEnv(absRoot); err != nil {
				return err
			}

			globalDir, projectDir := config.DefaultPaths(absRoot)
			options, err := deps.OptionsFromConfig(globalDir, projectDir)
			if err != nil {
				return err
			}

			ctx := cmd.Context()
			checker := deps.New(deps.Detect(), options)
			out := cmd.OutOrStdout()
			if fix {
				_, _ = fmt.Fprintln(out, checker.Fix(ctx))
			} else {
				_, _ = fmt.Fprintln(out, checker.Report(ctx))
			}

			// A required program that stays missing is a failure a setup script
			// can gate on; the report above already named the command that fixes it.
			if missing := deps.RequiredMissing(ctx); len(missing) > 0 {
				return fmt.Errorf("required programs missing: %s", strings.Join(missing, ", "))
			}

			return nil
		},
	}
	cmd.Flags().BoolVar(&fix, "fix", false, "run the install commands that need no administrator shell")

	return cmd
}
