package rtk

import (
	"context"
	"fmt"
	"strings"
)

// Usage is the one-line help of the /rtk command.
func Usage() string {
	return "usage: /rtk [show|path|verify|stats|clear-stats|reset|help]"
}

// SetConfigPaths records the config files the optimizer was built from, so
// /rtk path can name them.
func (o *Optimizer) SetConfigPaths(paths ...string) {
	o.configPaths = paths
}

// ConfigPaths returns the config files the optimizer was built from.
func (o *Optimizer) ConfigPaths() []string {
	out := make([]string, len(o.configPaths))
	copy(out, o.configPaths)

	return out
}

// Status renders /rtk show: the configuration in force and what the runtime
// resolved, so a user can tell an off switch from a missing binary.
func (o *Optimizer) Status(ctx context.Context) string {
	cfg, comp := o.cfg, o.cfg.Compaction
	available, detail := o.rewriter.Available(ctx)

	rtkLine := "rtk: missing (" + detail + ")"
	if available {
		rtkLine = "rtk: available at " + detail
	}

	lines := []string{
		"rtk optimizer",
		"  enabled=" + yesNo(cfg.Enabled) + " mode=" + cfg.Mode +
			" notices=" + yesNo(cfg.ShowRewriteNotices) + " guard=" + yesNo(cfg.GuardWhenMissing),
		"  " + rtkLine,
		"  compaction=" + yesNo(comp.Enabled) + " ansi=" + yesNo(comp.StripAnsi) +
			" build=" + yesNo(comp.FilterBuildOutput) + " tests=" + yesNo(comp.AggregateTestOutput) +
			" git=" + yesNo(comp.CompactGitOutput) + " linter=" + yesNo(comp.AggregateLinterOutput) +
			" search=" + yesNo(comp.GroupSearchOutput),
		"  truncate=" + yesNo(comp.TruncateEnabled) + " maxChars=" + itoa(comp.TruncateMaxChars) +
			" smart=" + yesNo(comp.SmartTruncateEnabled) + " maxLines=" + itoa(comp.SmartTruncateMaxLines),
		"  read compaction=" + yesNo(comp.ReadCompaction) + " (reads stay exact when off)" +
			" source filter=" + comp.SourceFiltering,
		"  config: " + o.configPathsLine(),
		"  " + Usage(),
	}

	return strings.Join(lines, "\n")
}

func (o *Optimizer) configPathsLine() string {
	if len(o.configPaths) == 0 {
		return "no config file (built-in defaults)"
	}

	return strings.Join(o.configPaths, ", ") + ` (section "rtk")`
}

// Verify reports the rtk binary the harness would call.
func (o *Optimizer) Verify(ctx context.Context) string {
	available, detail := o.rewriter.Available(ctx)
	if available {
		return "rtk binary is available at " + detail + "."
	}

	return "rtk binary is not available: " + detail + "."
}

// Stats renders the savings of this session.
func (o *Optimizer) Stats() string {
	return o.metrics.Summary()
}

// ClearStats resets the counters of this session.
func (o *Optimizer) ClearStats() string {
	o.metrics.Reset()

	return "rtk metrics cleared."
}

// Reset restores the built-in configuration of the running optimizer. It
// writes nothing: config.json is a file the user owns, and a slash command
// that rewrites it can destroy choices it never made.
func (o *Optimizer) Reset() string {
	o.SetConfig(DefaultConfig())

	return "rtk settings reset to defaults for this session. config.json is unchanged."
}

// Note is the guidance the prompt carries about output compaction. It is
// deterministic per session, so it cannot move the cached prefix.
func (o *Optimizer) Note() string {
	if !o.cfg.Enabled || !o.cfg.Compaction.Enabled {
		return ""
	}
	note := "rtk: tool output may be compacted and shortened. A result marked " +
		"[rtk compacted output: ...] is not the whole output. Two ways back to the " +
		"full log, in order: (1) if the marker names an `uncompacted output saved: " +
		"<path>`, read that file with read (offset/limit) or grep - it holds the " +
		"result before harness compaction (for a rewritten command, the rtk " +
		"binary's filtered output, whose `rtk recall <hash>` hint still applies " +
		"inside it), do not re-run the command; (2) inside a bash result, a " +
		"`rtk recall <hash>` hint names output the rtk binary elided - run " +
		"`rtk recall <hash>` via bash for just the elided part, `--full` for the " +
		"whole output, `--from N` / `--lines N` to page it, `--grep <regex>` to " +
		"filter it, `--list` to see what is stored. Only when neither handle is " +
		"present re-run narrower: grep with a narrower pattern or path, bash " +
		"piped through grep, head or tail, or read with an explicit offset and " +
		"limit - to get the missing fragment."
	if o.cfg.lossyReadCompaction() {
		note += " Read output compaction is on and lossy. If an edit fails because " +
			"the served text no longer matches, re-read the file with an explicit " +
			"offset and limit - a paged read is never compacted - and apply the " +
			"edit from that."
	}
	return note
}

func yesNo(value bool) string {
	if value {
		return "on"
	}

	return "off"
}

// RewriteNotice is what the model is told when its command was changed. A
// model that cannot see the command that ran cannot reason about the output.
func RewriteNotice(original, rewritten string) string {
	return fmt.Sprintf("[rtk: command rewritten: %q -> %q]", clipOneLine(original, 100), clipOneLine(rewritten, 120))
}

// SuggestNotice is what the model is told in suggest mode.
func SuggestNotice(rewritten string) string {
	return fmt.Sprintf("[rtk suggests: %s (command left unchanged)]", clipOneLine(rewritten, 120))
}

func clipOneLine(text string, n int) string {
	oneLine := strings.Join(strings.Fields(text), " ")

	return clip(oneLine, n)
}
