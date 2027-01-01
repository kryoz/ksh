package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/spf13/cobra"
	"io"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/kryoz/ksh/internal/app"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/memory"
)

// memoryCommand is the review of the project memory: a thin client over the
// service layer, so a terminal and a review screen take the same actions and
// mean the same thing.
func (c *cli) memoryCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "mem",
		Short: "Review the project memory: the inbox, the records and the index",
	}

	cmd.AddCommand(
		c.memInboxCommand(),
		c.memPromoteCommand(),
		c.memRejectCommand(),
		c.memRememberCommand(),
		c.memConsolidateCommand(),
		c.memApplySuggestionCommand(),
		c.memImportCommand(),
		c.memReindexCommand(),
		c.memStaleCommand(),
		c.memConfirmCommand(),
		c.memShowCommand(),
		c.memSupersedeCommand(),
		c.memArchiveCommand(),
		c.memUnarchiveCommand(),
		c.memDeleteCommand(),
	)

	// A refusal of the Gate is an operational answer, not a usage mistake: the
	// flag block after it buries the reason.
	for _, sub := range cmd.Commands() {
		sub.SilenceUsage = true
	}
	return cmd
}

// openMemory builds the memory of the project the command runs on. A project
// that never turned it on is an error and not an empty list: a review that shows
// nothing because the feature is off is a review that lies.
func (c *cli) openMemory(cmd *cobra.Command) (*memory.Service, error) {
	root := c.root
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}
	if _, err := config.LoadEnv(absRoot); err != nil {
		return nil, err
	}

	service, err := app.LoadMemory(absRoot)
	if err != nil {
		return nil, err
	}
	return service, nil
}

// openMemoryClient opens the memory with the consolidator above it: the
// command that runs the small model needs the client, not only the service.
func (c *cli) openMemoryClient(cmd *cobra.Command) (*app.MemoryClient, error) {
	root := c.root
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolving project root: %w", err)
	}
	if _, err := config.LoadEnv(absRoot); err != nil {
		return nil, err
	}

	client, err := app.LoadMemoryClient(absRoot)
	if err != nil {
		return nil, err
	}
	if client == nil {
		return nil, errors.New("память не включена: задайте memory.enabled в config.json")
	}

	return client, nil
}

func (c *cli) memInboxCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "inbox",
		Short: "List the proposals that wait for a review",
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			items, err := service.Inbox(cmd.Context())
			if err != nil {
				return err
			}
			if len(items) == 0 {
				_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Входящих нет.")

				return nil
			}

			out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(out, "ID\tТИП\tСТАТУС\tВОЗРАСТ\tОБНОВЛЕНИЕ\tПОДСКАЗКА")
			for _, item := range items {
				update := "новая"
				if item.UpdateOf != "" {
					update = "обновление " + item.UpdateOf
				}
				advice := ""
				if item.Suggestion != nil {
					advice = item.Suggestion.Action
					if item.Suggestion.Target != "" {
						advice += " -> " + item.Suggestion.Target
					}
					if item.Suggestion.Reason != "" {
						advice += " (" + item.Suggestion.Reason + ")"
					}
				}
				_, _ = fmt.Fprintf(out, "%s\t%s\t%s\t%s\t%s\t%s\n",
					item.Record.ID, item.Record.Type, item.Record.Status,
					memory.HumanAge(item.Age), update, advice)
			}

			if err := out.Flush(); err != nil {
				return err
			}
			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Подробнее о записи: ksh mem show <id>.")

			return nil
		},
	}
}

// memShowCommand prints one record in full: the fields the inbox table leaves
// out, so a review reads a proposal before it decides over it.
func (c *cli) memShowCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "show <id>",
		Short: "Print one record in full: the claim, the reason, the impact, the body",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			view, err := service.Record(cmd.Context(), args[0])
			if err != nil {
				return err
			}

			out := cmd.OutOrStdout()
			record := view.Record
			_, _ = fmt.Fprintf(out, "%s [%s] %s\n", record.ID, record.Type, record.Title)
			_, _ = fmt.Fprintf(out, "статус: %s, автор: %s, обновлена: %s\n",
				record.Status, record.Origin, memory.HumanAge(time.Since(record.Updated)))
			for _, field := range memory.DetailFields(view) {
				_, _ = fmt.Fprintf(out, "%s: %s\n", field.Label, field.Value)
			}

			return nil
		},
	}
}

func (c *cli) memPromoteCommand() *cobra.Command {
	var confirmWeb bool

	cmd := &cobra.Command{
		Use:   "promote <id>",
		Short: "Move a proposal from the inbox into the notes, through the Gate",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			record, violations, err := service.Promote(cmd.Context(), args[0], nil, confirmWeb)
			if err != nil {
				return err
			}
			if len(violations) > 0 {
				return fmt.Errorf("запись отклонена:\n%s", renderMemoryViolations(violations))
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Принято: %s\n", record.ID)

			return nil
		},
	}
	cmd.Flags().BoolVar(&confirmWeb, "confirm-web", false,
		"promote a record the web wrote; without it such a record is refused")

	return cmd
}

func (c *cli) memRejectCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "reject <id> [reason]",
		Short: "Remove a proposal from the inbox; the reason goes to the log",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			reason := "без причины"
			if len(args) == 2 {
				reason = args[1]
			}
			if err := service.Reject(cmd.Context(), args[0], reason); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Отклонено: %s\n", args[0])

			return nil
		},
	}
}

func (c *cli) memRememberCommand() *cobra.Command {
	return &cobra.Command{
		Use:                "remember <type> <key> <title> [--claim ...] [--impact ...]",
		Short:              "Write one record straight into the notes, through the Gate",
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			proposal, err := memory.ParseRemember(args)
			if err != nil {
				return err
			}

			record, violations, err := service.Remember(cmd.Context(), proposal)
			if err != nil {
				return err
			}
			if len(violations) > 0 {
				return fmt.Errorf("запись отклонена:\n%s", renderMemoryViolations(violations))
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Записано: %s\n", record.ID)

			return nil
		},
	}
}

func (c *cli) memConsolidateCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "consolidate",
		Short: "Run the consolidator over the inbox; it leaves suggestions and decides nothing",
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := c.openMemoryClient(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			var report memory.ConsolidationReport
			notes, _ := cmd.Flags().GetBool("notes")
			if notes {
				report, err = client.ConsolidateNotes(cmd.Context())
			} else {
				report, err = client.Consolidate(cmd.Context())
			}
			if err != nil {
				return err
			}
			if report.Suggested == 0 {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(),
					"Просмотрено %d записей, подсказок нет.\n", report.Scanned)

				return nil
			}

			out := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			_, _ = fmt.Fprintln(out, "ДЕЙСТВИЕ\tПОДСКАЗОК")
			actions := make([]string, 0, len(report.ByAction))
			for action := range report.ByAction {
				actions = append(actions, action)
			}
			sort.Strings(actions)
			for _, action := range actions {
				_, _ = fmt.Fprintf(out, "%s\t%d\n", action, report.ByAction[action])
			}
			_ = out.Flush()
			if notes {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(),
					"Просмотрено %d заметок, подсказок %d. Подсказки применены автоматически; лог в consolidations.log.\n",
					report.Scanned, report.Suggested)
				if len(report.StaleConfirmed) > 0 {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Снято stale правилом: %d\n", len(report.StaleConfirmed))
					for _, id := range report.StaleConfirmed {
						_, _ = fmt.Fprintln(cmd.OutOrStdout(), "- "+id)
					}
				}
				if report.StaleError != "" {
					_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Ошибка stale-правила: %s\n", report.StaleError)
				}
				for _, change := range report.Changes {
					line := fmt.Sprintf("- %s: %s", change.Action, change.ID)
					if change.Target != "" {
						line += " -> " + change.Target
					}
					if change.Reason != "" {
						line += " — " + change.Reason
					}
					if change.ApplyError != "" {
						line += " (ошибка применения: " + change.ApplyError + ")"
					} else if change.Applied {
						line += " (применено)"
					}
					_, _ = fmt.Fprintln(cmd.OutOrStdout(), line)
				}
			} else {
				_, _ = fmt.Fprintf(cmd.OutOrStdout(),
					"Просмотрено %d записей, оставлено %d подсказок. Решение за человеком: ksh mem inbox.\n",
					report.Scanned, report.Suggested)
			}
			return nil
		},
	}
	cmd.Flags().Bool("notes", false, "consolidate the active notes instead of the inbox")
	return cmd
}

func (c *cli) memApplySuggestionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "apply-suggestion <id>",
		Short: "Apply the consolidator's suggestion on one note",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.ApplySuggestion(cmd.Context(), args[0]); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Подсказка применена: %s\n", args[0])
			return nil
		},
	}
}

func (c *cli) memImportCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "import [dir]",
		Short: "Draft records from the pages of an LLM wiki into the inbox",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			client, err := c.openMemoryClient(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = client.Close() }()

			dir := ".llm-wiki"
			if len(args) == 1 {
				dir = args[0]
			}
			if !filepath.IsAbs(dir) {
				root := c.root
				if root == "" {
					root = "."
				}
				dir = filepath.Join(root, dir)
			}

			report, err := client.Import(cmd.Context(), dir)
			out := cmd.OutOrStdout()
			_, _ = fmt.Fprintf(out,
				"Прочитано страниц: %d, предложено записей: %d (принято %d, дублей %d, отклонено %d).\n",
				report.Scanned, report.Proposed, report.Accepted, report.Duplicate, report.Rejected)
			if report.Failed > 0 {
				_, _ = fmt.Fprintf(out,
					"Ответ модели не разобран для %d страниц - они остались не прочитанными.\n",
					report.Failed)
			}
			if err != nil {
				return err
			}
			if report.Capped > 0 || report.Left > 0 {
				_, _ = fmt.Fprintf(out,
					"Достигнут предел на прогон (write.maxImportPerRun): не записано %d, страниц не прочитано %d. Запустите команду ещё раз.\n",
					report.Capped, report.Left)
			}
			_, _ = fmt.Fprintln(out, "Решение за человеком: ksh mem inbox.")

			return nil
		},
	}
}

func (c *cli) memReindexCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "reindex",
		Short: "Rebuild the search index from the record files",
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.Reindex(context.Background()); err != nil {
				return err
			}

			_, _ = fmt.Fprintln(cmd.OutOrStdout(), "Индекс пересобран.")

			return nil
		},
	}
}
func (c *cli) memStaleCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stale",
		Short: "List the records whose sources no longer match the disk",
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			stale, err := service.Stale(cmd.Context())
			if err != nil {
				return err
			}
			return printStale(cmd.OutOrStdout(), stale)
		},
	}
}

// memConfirmCommand is the human answer to a stale record: the code was read and
// the record still holds, so the source hashes move to what the disk says now.
// The --auto flag answers the marks a rule settles by itself and leaves the rest
// of the list to the human.
func (c *cli) memConfirmCommand() *cobra.Command {
	var auto bool

	cmd := &cobra.Command{
		Use:   "confirm [<id>] [--auto]",
		Short: "Refresh the source hashes of a stale record, or of every record a rule settles",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if auto {
				return confirmAuto(cmd, service, args)
			}
			if len(args) == 0 {
				return errors.New("нужен идентификатор записи или флаг --auto")
			}

			if _, err := service.Confirm(cmd.Context(), args[0]); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Подтверждено: %s, хеши источников обновлены\n", args[0])

			return nil
		},
	}
	cmd.Flags().BoolVar(&auto, "auto", false,
		"снять пометки, которые решает правило: тихая правка с живыми свидетелями")

	return cmd
}

// confirmAuto prints what the rule settled and what still waits for a human.
func confirmAuto(cmd *cobra.Command, service *memory.Service, args []string) error {
	if len(args) > 0 {
		return errors.New("--auto снимает пометки списком: идентификатор не нужен")
	}

	confirmed, err := service.ConfirmAuto(cmd.Context())
	if err != nil {
		return err
	}

	out := cmd.OutOrStdout()
	_, _ = fmt.Fprintf(out, "Снято правилом: %d\n", len(confirmed))
	for _, id := range confirmed {
		_, _ = fmt.Fprintln(out, id)
	}

	stale, err := service.Stale(cmd.Context())
	if err != nil {
		return err
	}

	return printStale(out, stale)
}

// printStale lists the records a check marked: the same table for the stale
// command and for what a rule could not settle.
func printStale(out io.Writer, stale []memory.StaleRecord) error {
	if len(stale) == 0 {
		_, _ = fmt.Fprintln(out, "Устаревших записей нет.")

		return nil
	}

	table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	_, _ = fmt.Fprintln(table, "ID\tТИП\tПРИЧИНА\tОБНОВЛЕНА")
	for _, item := range stale {
		_, _ = fmt.Fprintf(table, "%s\t%s\t%s\t%s\n",
			item.Record.ID, item.Record.Type, item.Reason,
			memory.HumanAge(time.Since(item.Record.Updated)))
	}

	return table.Flush()
}

func (c *cli) memSupersedeCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "supersede <old> <new>",
		Short: "Mark an old record as replaced by a new one; the file stays",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.Supersede(cmd.Context(), args[0], args[1]); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Помечено устаревшим: %s, заменена на %s\n", args[0], args[1])

			return nil
		},
	}
}

func (c *cli) memArchiveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "archive <id>",
		Short: "Move a record out of the recall; the file moves to archive/",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.Archive(cmd.Context(), args[0]); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "В архив: %s\n", args[0])

			return nil
		},
	}
}

func (c *cli) memUnarchiveCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "unarchive <id>",
		Short: "Move a record back from archive/ into the notes; it re-enters the recall",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.Unarchive(cmd.Context(), args[0]); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Из архива: %s\n", args[0])

			return nil
		},
	}
}

// memDeleteCommand forgets one approved record. The action destroys a file, so
// it asks for an explicit --yes: a command repeated from the shell history must
// not erase a record by itself.
func (c *cli) memDeleteCommand() *cobra.Command {
	var yes bool

	cmd := &cobra.Command{
		Use:   "delete <id>",
		Short: "Forget an approved record for good; the reversible door is archive",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !yes {
				return fmt.Errorf("memory: удаление записи необратимо: добавьте --yes")
			}
			service, err := c.openMemory(cmd)
			if err != nil {
				return err
			}
			defer func() { _ = service.Close() }()

			if err := service.Delete(cmd.Context(), args[0]); err != nil {
				return err
			}

			_, _ = fmt.Fprintf(cmd.OutOrStdout(), "Удалено: %s\n", args[0])

			return nil
		},
	}
	cmd.Flags().BoolVar(&yes, "yes", false, "confirm the irreversible removal")

	return cmd
}

func renderMemoryViolations(violations []memory.Violation) string {
	var out strings.Builder

	for _, violation := range violations {
		fmt.Fprintf(&out, "- %s: %s\n", violation.Field, violation.Message)
	}

	return strings.TrimRight(out.String(), "\n")
}
