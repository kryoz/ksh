package main

import (
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/kryoz/ksh/internal/provider"
)

// codexLoginCommand signs ksh into ChatGPT with the device-code flow: the
// user opens the URL and enters the code, the command polls until the
// sign-in completes and stores the grant for openai-codex models.
func (c *cli) codexLoginCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "codex-login",
		Short: "Sign in to ChatGPT for openai-codex models (device-code flow)",
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			out := cmd.OutOrStdout()
			auth, err := provider.LoginCodex(ctx, func(code, url string) {
				_, _ = fmt.Fprintf(out, "Open %s and enter code %s\n", url, code)
			})
			if err != nil {
				return err
			}
			if auth.Email != "" {
				_, _ = fmt.Fprintf(out, "Signed in as %s\n", auth.Email)
			} else {
				_, _ = fmt.Fprintln(out, "Signed in")
			}
			return nil
		},
	}
}
