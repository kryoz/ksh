package deps

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
)

// Usage is the one-line help of the /doctor command.
func Usage() string {
	return "usage: /doctor [show|fix]"
}

// Report renders the probe of this machine: every program the harness calls, the
// tool that calls it, and the command that installs the ones it lacks.
func (c *Checker) Report(ctx context.Context) string {
	return renderReport(c.sys, c.Scan(ctx))
}

// renderReport lays one probe out. It is a free function so a test can render a
// machine it invented, without a PATH to probe.
func renderReport(sys System, statuses []Status) string {
	nameWidth, consumerWidth := reportWidths(statuses)

	lines := []string{"ksh doctor", "  " + systemLine(sys)}
	for _, status := range statuses {
		state := "ok: " + status.Path
		if !status.Found() {
			state = "missing: " + status.Detail
		}
		lines = append(lines, "  "+fmt.Sprintf("%-*s  %-*s  %-*s  %s",
			nameWidth, status.Req.Name,
			len("required"), level(status.Req.Required),
			consumerWidth, status.Req.Consumer,
			state))
		lines = append(lines, installLines(status)...)
	}
	lines = append(lines, "  "+summary(statuses))
	lines = append(lines, "  ksh doctor --fix runs the safe commands and prints the ones that need sudo")

	return strings.Join(lines, "\n")
}

// Fix runs the install commands that need no administrator shell and reports what
// it did. An admin command is never run: the doctor does not raise its own
// privileges, and a password prompt it cannot answer would park the client that
// asked.
func (c *Checker) Fix(ctx context.Context) string {
	return c.fixStatuses(ctx, c.Scan(ctx))
}

func (c *Checker) fixStatuses(ctx context.Context, statuses []Status) string {
	lines := []string{"ksh doctor --fix", "  " + systemLine(c.sys)}
	var admin []string
	var installed, failed int

	for _, status := range statuses {
		if status.Found() {
			continue
		}
		lines = append(lines, "  "+status.Req.Name+": "+status.Req.Consumer)
		block, sudo, done, broken := fixOne(ctx, status, admin)
		lines = append(lines, block...)
		admin = append(admin, sudo...)
		installed += done
		failed += broken
	}

	if len(admin) > 0 {
		lines = append(lines, "  needs an administrator shell, run these yourself:")
		for _, command := range admin {
			lines = append(lines, "    "+command)
		}
	}
	lines = append(lines, fmt.Sprintf("  summary: %d installed, %d failed, %d need sudo",
		installed, failed, len(admin)))

	return strings.Join(lines, "\n")
}

// fixOne installs one missing program. It returns the report lines of that
// program, the admin commands it refused to run, and the counts of what it
// installed and what failed.
func fixOne(ctx context.Context, status Status, seen []string) (lines, sudo []string, installed, failed int) {
	if len(status.Commands) == 0 {
		note := "no install command for this machine"
		if status.Req.Note != "" {
			note = status.Req.Note
		}

		return []string{"    " + note}, nil, 0, 0
	}

	for _, command := range status.Commands {
		if command.Admin {
			if !contains(seen, command.String()) && !contains(sudo, command.String()) {
				sudo = append(sudo, command.String())
			}

			continue
		}
		if err := ctx.Err(); err != nil {
			return append(lines, "    stopped: "+err.Error()), sudo, installed, failed
		}

		out, err := runInstall(ctx, command)
		if err != nil {
			lines = append(lines, "    failed: "+command.String()+": "+lastLine(out, err))
			failed++

			return lines, sudo, installed, failed
		}
		path, lookErr := exec.LookPath(status.Req.Name)
		if lookErr != nil {
			lines = append(lines,
				"    ran "+command.String()+": the program is not in PATH afterwards",
				"    add the install directory of the toolchain to PATH and run /doctor again")
			failed++

			return lines, sudo, installed, failed
		}

		lines = append(lines, "    installed "+command.String()+" -> "+path)
		installed++

		return lines, sudo, installed, failed
	}

	return lines, sudo, installed, failed
}

// systemLine names the machine the report was built for.
func systemLine(sys System) string {
	manager := "none (ksh knows brew, apt, dnf, pacman)"
	if sys.Manager != ManagerNone {
		manager = string(sys.Manager)
	}

	return "system: " + sys.OS + " " + sys.Arch + ", package manager: " + manager
}

// installLines renders what a missing program offers: its install commands, or
// the note that says why there are none.
func installLines(status Status) []string {
	if status.Found() {
		return nil
	}
	if len(status.Commands) == 0 {
		if status.Req.Note == "" {
			return nil
		}

		return []string{"    " + status.Req.Note}
	}

	lines := make([]string, 0, len(status.Commands))
	for _, command := range status.Commands {
		lines = append(lines, "    install: "+command.String())
	}

	return lines
}

// reportWidths returns the widths of the name and consumer columns.
func reportWidths(statuses []Status) (int, int) {
	nameWidth, consumerWidth := len("rg"), 0
	for _, status := range statuses {
		if len(status.Req.Name) > nameWidth {
			nameWidth = len(status.Req.Name)
		}
		if len(status.Req.Consumer) > consumerWidth {
			consumerWidth = len(status.Req.Consumer)
		}
	}

	return nameWidth, consumerWidth
}

// level names how much a requirement matters, in one column.
func level(required bool) string {
	if required {
		return "required"
	}

	return "optional"
}

// summary counts what the probe found.
func summary(statuses []Status) string {
	var required, optional int
	for _, status := range statuses {
		if status.Found() {
			continue
		}
		if status.Req.Required {
			required++
		} else {
			optional++
		}
	}

	if required == 0 && optional == 0 {
		return "all clear: every program the harness calls is on PATH"
	}

	return fmt.Sprintf("missing: %d required, %d optional of %d checked", required, optional, len(statuses))
}

// runInstall executes one install command. The command is argv, never a shell
// line: the table is fixed, and a shell would give a typo in it the power to run
// anything.
func runInstall(ctx context.Context, command Command) (string, error) {
	if len(command.Args) == 0 {
		return "", fmt.Errorf("empty install command")
	}
	runCtx, cancel := context.WithTimeout(ctx, fixTimeout)
	defer cancel()

	run := exec.CommandContext(runCtx, command.Args[0], command.Args[1:]...)
	var buf bytes.Buffer
	run.Stdout = &buf
	run.Stderr = &buf
	if err := run.Run(); err != nil {
		return buf.String(), fmt.Errorf("running %s: %w", command, err)
	}

	return buf.String(), nil
}

// lastLine returns the line of output that carries the reason: the last non-blank
// line, which is where a package manager writes its failure.
func lastLine(out string, err error) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			return clip(line)
		}
	}

	return clip(err.Error())
}

func contains(haystack []string, needle string) bool {
	for _, item := range haystack {
		if item == needle {
			return true
		}
	}

	return false
}

// clip bounds one report line.
func clip(line string) string {
	const max = 200
	line = strings.Join(strings.Fields(line), " ")
	if len(line) <= max {
		return line
	}

	return line[:max] + "..."
}
