package rtk

import (
	"encoding/json"
	"strings"
)

// Optimizer is the harness's view of the feature: it rewrites shell commands
// and compacts the output that goes into the conversation.
type Optimizer struct {
	cfg      Config
	rewriter *Rewriter
	metrics  *Metrics
	// configPaths names the config files the optimizer was built from, so
	// /rtk path can name them.
	configPaths []string
}

// New returns an optimizer for the given configuration.
func New(cfg Config) *Optimizer {
	normalized := cfg.Normalized()

	return &Optimizer{
		cfg:      normalized,
		rewriter: NewRewriter(normalized),
		metrics:  &Metrics{},
	}
}

// Config returns the configuration in force.
func (o *Optimizer) Config() Config {
	return o.cfg
}

// SetConfig replaces the configuration of a running optimizer.
func (o *Optimizer) SetConfig(cfg Config) {
	o.cfg = cfg.Normalized()
	o.rewriter.SetConfig(o.cfg)
}

// Rewriter returns the command rewriter the optimizer drives.
func (o *Optimizer) Rewriter() *Rewriter {
	return o.rewriter
}

// Metrics returns the savings counters.
func (o *Optimizer) Metrics() *Metrics {
	return o.metrics
}

// Compact shortens one tool result before the model reads it. It is lossy by
// design, so every stage is gated, the read path is exact by default, and the
// result always says which stages ran.
func (o *Optimizer) Compact(tool string, args json.RawMessage, content string) string {
	comp := o.cfg.Compaction
	if !o.cfg.Enabled || !comp.Enabled || strings.TrimSpace(content) == "" {
		return content
	}

	var (
		text    = content
		applied []string
	)
	stage := func(name string, apply func(string) (string, bool)) {
		out, changed := apply(text)
		if changed {
			applied = append(applied, name)
			text = out
		}
	}
	command := commandArg(args)
	path := pathArg(args)

	switch tool {
	case "bash":
		if comp.StripAnsi {
			stage("ansi", stripStage)
		}
		if comp.FilterBuildOutput {
			stage("build", bind(filterBuildOutput, command))
		}
		if comp.AggregateTestOutput {
			stage("test", bind(aggregateTestOutput, command))
		}
		if comp.CompactGitOutput {
			stage("git", bind(compactGitOutput, command))
		}
		if comp.AggregateLinterOutput {
			stage("linter", bind(aggregateLinterOutput, command))
		}
		if comp.TruncateEnabled {
			stage("truncate", hardTruncateStage(comp.TruncateMaxChars))
		}
	case "grep":
		if comp.StripAnsi {
			stage("ansi", stripStage)
		}
		if comp.GroupSearchOutput {
			stage("search", groupSearchOutput)
		}
		if comp.TruncateEnabled {
			stage("truncate", hardTruncateStage(comp.TruncateMaxChars))
		}
	case "find":
		if comp.StripAnsi {
			stage("ansi", stripStage)
		}
	case "read":
		text, applied = o.compactRead(comp, path, args, text)
	default:
		return content
	}

	return o.settled(tool, content, text, applied)
}

// compactRead compacts read output. A read is the one tool whose output the
// model edits from, so it stays exact unless the user switched compaction on,
// a page was requested, or the file is short.
func (o *Optimizer) compactRead(comp Compaction, path string, args json.RawMessage, content string) (string, []string) {
	var applied []string
	if !comp.ReadCompaction || pagedRead(args) || len(linesOf(content)) <= readExactLines {
		return content, nil
	}

	text := content
	if comp.StripAnsi {
		if stripped := stripANSI(text); stripped != text {
			text = stripped
			applied = append(applied, "ansi")
		}
	}

	anchored, isAnchored := detectAnchoredRead(text)
	if isAnchored {
		if comp.SourceFilteringOn && comp.SourceFiltering != FilterNone {
			filtered := filterSource(strings.Join(anchored.contents, "\n"), comp.SourceFiltering, path)
			if filtered != strings.Join(anchored.contents, "\n") {
				anchored = filterAnchoredContents(anchored, filtered)
				applied = append(applied, "source:"+comp.SourceFiltering)
			}
		}
		if comp.SmartTruncateEnabled {
			body := smartTruncate(strings.Join(anchored.contents, "\n"), comp.SmartTruncateMaxLines)
			if body != strings.Join(anchored.contents, "\n") {
				anchored = filterAnchoredContents(anchored, body)
				applied = append(applied, "smart-truncate")
			}
		}
		if comp.TruncateEnabled {
			before := anchored.render()
			anchored = truncateAnchored(anchored, comp.TruncateMaxChars)
			if anchored.render() != before {
				applied = append(applied, "truncate")
			}
		}

		return anchored.render(), applied
	}

	if comp.SourceFilteringOn && comp.SourceFiltering != FilterNone &&
		shouldFilterRead(text, comp) {
		filtered := filterSource(text, comp.SourceFiltering, path)
		if filtered != text {
			text = filtered
			applied = append(applied, "source:"+comp.SourceFiltering)
		}
	}
	if comp.SmartTruncateEnabled && len(linesOf(text)) > comp.SmartTruncateMaxLines {
		shortened := smartTruncate(text, comp.SmartTruncateMaxLines)
		if shortened != text {
			text = shortened
			applied = append(applied, "smart-truncate")
		}
	}
	if comp.TruncateEnabled {
		shortened := hardTruncate(text, comp.TruncateMaxChars)
		if shortened != text {
			text = shortened
			applied = append(applied, "truncate")
		}
	}

	return text, applied
}

// shouldFilterRead is the economy gate: filtering a read that fits the budget
// buys nothing and only costs information.
func shouldFilterRead(text string, comp Compaction) bool {
	if comp.SmartTruncateEnabled && len(linesOf(text)) > comp.SmartTruncateMaxLines {
		return true
	}

	return comp.TruncateEnabled && runeLen(text) > comp.TruncateMaxChars
}

// settled records the savings and says in the output which stages ran. A
// model that sees a shortened result must be able to tell it was shortened.
func (o *Optimizer) settled(tool, original, compacted string, applied []string) string {
	if len(applied) == 0 || compacted == original {
		return original
	}
	if o.cfg.Compaction.TrackSavings {
		o.metrics.Record(tool, runeLen(original), runeLen(compacted))
	}

	marker := "[rtk compacted output: " + strings.Join(applied, ", ") + "]"
	if lossy(applied) {
		// The uncompacted original stays on disk, so the missing fragment
		// can be read back instead of re-running the command.
		if path, ok := storeFull(original); ok {
			marker += " uncompacted output saved: " + path +
				" (read it with read offset/limit or grep; do not re-run the command)"
		} else {
			marker += " (re-run narrower for the missing part)"
		}
	}
	return marker + "\n" + compacted
}

// lossy reports whether any applied stage dropped information an ansi-only
// strip keeps. Only a lossy compaction needs a way back to the original.
func lossy(applied []string) bool {
	for _, stage := range applied {
		if stage != "ansi" {
			return true
		}
	}
	return false
}

func stripStage(text string) (string, bool) {
	stripped := stripANSI(text)

	return stripped, stripped != text
}

func hardTruncateStage(maxChars int) func(string) (string, bool) {
	return func(text string) (string, bool) {
		shortened := hardTruncate(text, maxChars)

		return shortened, shortened != text
	}
}

// bind fixes the command a bash-output technique detects on.
func bind(technique func(string, string) (string, bool), command string) func(string) (string, bool) {
	return func(text string) (string, bool) { return technique(command, text) }
}

func commandArg(args json.RawMessage) string {
	var input struct {
		Command string `json:"command"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return ""
	}

	return input.Command
}

func pathArg(args json.RawMessage) string {
	var input struct {
		Path string `json:"path"`
	}
	if err := json.Unmarshal(args, &input); err != nil {
		return ""
	}

	return input.Path
}

// pagedRead reports a read that asked for a window: an offset or a limit is
// the model saying it wants exactly those lines, not a summary of them.
func pagedRead(args json.RawMessage) bool {
	var input map[string]json.RawMessage
	if err := json.Unmarshal(args, &input); err != nil {
		return false
	}
	for _, key := range []string{"offset", "limit"} {
		if raw, ok := input[key]; ok && string(raw) != "null" {
			return true
		}
	}

	return false
}
