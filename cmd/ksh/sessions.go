package main

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/session"
)

// sessionsCommand is the maintenance of the user's session databases: today
// the one migration utility that folds the legacy per-session files into them.
func (c *cli) sessionsCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "sessions",
		Short: "Manage the project session databases",
	}
	cmd.AddCommand(c.sessionsMigrateCommand())
	for _, sub := range cmd.Commands() {
		sub.SilenceUsage = true
	}

	return cmd
}

// sessionsMigrateCommand folds every legacy per-session file of every project
// into the project database it belongs to and removes the old files. The run
// reads the old files itself and is idempotent: a run interrupted before the
// cleanup can be repeated without duplicating entries.
func (c *cli) sessionsMigrateCommand() *cobra.Command {
	var dryRun bool

	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Fold legacy session files of all projects into their databases and remove them",
		RunE: func(cmd *cobra.Command, args []string) error {
			globalDir, _ := config.DefaultPaths(".")
			report, err := session.Migrate(globalDir, dryRun)
			if err != nil {
				return err
			}
			out := cmd.OutOrStdout()
			sessionsDir := filepath.Join(globalDir, "sessions")
			if report.Sessions == 0 && report.Failed == 0 {
				_, _ = fmt.Fprintf(out, "Устаревших файлов сессий в %s нет.\n", sessionsDir)
			} else if report.Sessions > 0 && dryRun {
				_, _ = fmt.Fprintf(out, "Пробный запуск: будет перенесено проектов: %d, сессий: %d, записей: %d, удалено старых файлов: %d (в %s).\n",
					report.Projects, report.Sessions, report.Entries, report.Files, sessionsDir)
			} else if report.Sessions > 0 {
				_, _ = fmt.Fprintf(out, "Перенесено проектов: %d, сессий: %d, записей: %d, удалено старых файлов: %d (в %s).\n",
					report.Projects, report.Sessions, report.Entries, report.Files, sessionsDir)
			}
			if report.Skipped > 0 {
				_, _ = fmt.Fprintf(out, "Пропущено сиротских файлов без проекта с таким хешем: %d.\n", report.Skipped)
			}
			for _, problem := range report.Problems {
				_, _ = fmt.Fprintf(out, "Не перенесено: %s\n", problem)
			}
			if report.Failed > 0 {
				return fmt.Errorf("не удалось перенести групп: %d; старые файлы оставлены на месте", report.Failed)
			}

			return nil
		},
	}
	cmd.Flags().BoolVar(&dryRun, "dry-run", false, "report what would be migrated without changing anything")

	return cmd
}
