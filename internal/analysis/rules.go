package analysis

import (
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
)

// Threshold defaults. A rule reads the value from Options, so these are the
// numbers used when the caller leaves an option at zero.
const (
	DefaultWarnToolShare         = 0.25
	DefaultWarnHistoryShare      = 0.70
	DefaultWarnWindowUsed        = 0.85
	DefaultWarnSingleResultShare = 0.30
	DefaultLocalModelToolLimit   = 20
)

// Rule codes. The set is the one agreed in docs/DESIGN.md section 7.2.
const (
	CodeVolatilePrefix  = "K001"
	CodePrefixChanged   = "K002"
	CodeHeavyTools      = "K003"
	CodeHeavyHistory    = "K004"
	CodeWindowUsedHigh  = "K005"
	CodeHeavyResult     = "K006"
	CodeRepeatedRead    = "K007"
	CodeNoCacheFormat   = "K008"
	CodeLocalToolLimit  = "K009"
	CodeDuplicateText   = "K010"
	CodeEmptyPrefix     = "K011"
	CodeNoContextWindow = "K012"
	// CodePrefixUnpinned flags a child run whose shared boundary the engine
	// did not confirm: the run paid a full re-read of the prefix.
	CodePrefixUnpinned = "K014"
)

// Detection sizes.
const (
	duplicateWindowBytes = 120
	duplicateWindowStep  = 16
	rereadMinCount       = 3
	prefixCulpritsShown  = 8
)

// Rule is one deterministic check. Add a row to ruleSet to extend the engine.
type Rule struct {
	Code  string
	Check func(in ruleInput) []Signal
}

// ruleInput is everything a rule reads, with the shares precomputed so rules
// never re-derive them and stay comparable with the report.
type ruleInput struct {
	Plan    prompt.Plan
	Opts    Options
	Tools   ToolsStat
	History HistoryStat
	Cache   CacheStat
	Totals  Totals
}

// volatilePattern is one compiled detector of volatile text in a cached layer.
type volatilePattern struct {
	label   string
	pattern *regexp.Regexp
}

// ruleSet returns the rule table in code order. It is a function, not a
// package variable, so no caller can mutate the shared table.
func ruleSet() []Rule {
	return []Rule{
		{Code: CodeVolatilePrefix, Check: volatilePrefix},
		{Code: CodePrefixChanged, Check: prefixChanged},
		{Code: CodeHeavyTools, Check: heavyTools},
		{Code: CodeHeavyHistory, Check: heavyHistory},
		{Code: CodeWindowUsedHigh, Check: windowUsedHigh},
		{Code: CodeHeavyResult, Check: heavyResult},
		{Code: CodeRepeatedRead, Check: repeatedRead},
		{Code: CodeNoCacheFormat, Check: noCacheFormat},
		{Code: CodeLocalToolLimit, Check: localToolLimit},
		{Code: CodeDuplicateText, Check: duplicateText},
		{Code: CodeEmptyPrefix, Check: emptyPrefix},
		{Code: CodeNoContextWindow, Check: noContextWindow},
		{Code: CodePrefixUnpinned, Check: prefixUnpinned},
	}
}

// runRules applies every rule and orders the findings by severity, then code,
// so an identical plan always yields an identical report.
func runRules(in ruleInput, rules []Rule) []Signal {
	var out []Signal
	for _, rule := range rules {
		out = append(out, rule.Check(in)...)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if severityRank(out[i].Severity) != severityRank(out[j].Severity) {
			return severityRank(out[i].Severity) < severityRank(out[j].Severity)
		}
		return out[i].Code < out[j].Code
	})
	if out == nil {
		return []Signal{}
	}
	return out
}

// volatilePrefix flags dates, identifiers and home paths inside a cached
// layer: they change between requests and invalidate the whole prefix. Pinned
// layers are exempt by construction: they are stamped once per session.
// Context files are exempt as well: they are project data and never go through
// the template, so a date literal in AGENTS.md is static text that cannot move
// the prefix hash.
func volatilePrefix(in ruleInput) []Signal {
	patterns := volatilePatterns()
	var out []Signal
	for _, layer := range in.Plan.Layers {
		if !layer.Cacheable || layer.Pinned || layer.Slot == prompt.SlotContext || layer.Text == "" {
			continue
		}
		hits := volatileHits(patterns, layer.Text)
		if len(hits) == 0 {
			continue
		}
		out = append(out, Signal{
			Code:     CodeVolatilePrefix,
			Severity: SeverityBlock,
			Section:  layerSection(layer),
			Message: fmt.Sprintf("cached layer %s carries volatile content: %s",
				layer.Path, strings.Join(hits, ", ")),
			Fix:    "move the volatile text to the request tail",
			Tokens: layer.Tokens,
		})
	}
	return out
}

// prefixChanged reports a cache invalidation. The caller passes one plan, so
// the rule cannot diff hashes: it names the layers that make up the prefix.
func prefixChanged(in ruleInput) []Signal {
	plan := in.Plan
	if plan.PrevPrefixHash == "" || plan.PrevPrefixHash == plan.PrefixHash {
		return nil
	}
	named := make([]string, 0, len(plan.Layers))
	for _, layer := range plan.Layers {
		if layer.Hash == "" {
			continue
		}
		named = append(named, layerSection(layer))
	}
	section := ""
	if len(named) > 0 {
		section = named[0]
	}
	message := "cache prefix hash changed since the previous request"
	if len(named) > 0 {
		message = fmt.Sprintf("cache prefix hash changed since the previous request; prefix layers: %s",
			strings.Join(shown(named, prefixCulpritsShown), ", "))
	}
	return []Signal{{
		Code:     CodePrefixChanged,
		Severity: SeverityWarn,
		Section:  section,
		Message:  message,
		Fix:      "find the layer that changed and keep volatile text out of the prefix",
		Tokens:   plan.CacheableTokens,
	}}
}

// heavyTools flags tool schemas that dominate the prompt.
func heavyTools(in ruleInput) []Signal {
	if in.Tools.Count == 0 || in.Tools.Share <= in.Opts.WarnToolShare {
		return nil
	}
	return []Signal{{
		Code:     CodeHeavyTools,
		Severity: SeverityWarn,
		Section:  "tools",
		Message: fmt.Sprintf("tool schemas are %.0f%% of the prompt: %d tokens across %d tools",
			in.Tools.Share*100, in.Tools.Tokens, in.Tools.Count),
		Fix:    "deactivate tools",
		Tokens: in.Tools.Tokens,
	}}
}

// heavyHistory flags a history that fills the context window.
func heavyHistory(in ruleInput) []Signal {
	window := in.Plan.Model.ContextWindow
	if window <= 0 {
		return nil
	}
	shareOf := share(in.Plan.HistoryTokens, window)
	if shareOf <= in.Opts.WarnHistoryShare {
		return nil
	}
	return []Signal{{
		Code:     CodeHeavyHistory,
		Severity: SeverityWarn,
		Section:  "history",
		Message: fmt.Sprintf("history is %.0f%% of the context window: %d of %d tokens",
			shareOf*100, in.Plan.HistoryTokens, window),
		Fix:    "compact the history",
		Tokens: in.Plan.HistoryTokens,
	}}
}

// windowUsedHigh flags a request close to the context window limit.
func windowUsedHigh(in ruleInput) []Signal {
	if in.Plan.Model.ContextWindow <= 0 || in.Totals.WindowUsed <= in.Opts.WarnWindowUsed {
		return nil
	}
	return []Signal{{
		Code:     CodeWindowUsedHigh,
		Severity: SeverityWarn,
		Section:  "totals",
		Message: fmt.Sprintf("context window is %.0f%% used: %d of %d tokens",
			in.Totals.WindowUsed*100, in.Totals.PromptTokens, in.Plan.Model.ContextWindow),
		Fix:    "compact the history or start a new branch",
		Tokens: in.Totals.PromptTokens,
	}}
}

// heavyResult flags one history entry that outweighs the rest of the prompt.
func heavyResult(in ruleInput) []Signal {
	threshold := in.Opts.WarnSingleResultShare * float64(in.Plan.PromptTokens)
	var out []Signal
	for i, msg := range in.Plan.History {
		tokens := messageTokens(msg, in.Plan.TokenFactor)
		if float64(tokens) <= threshold {
			continue
		}
		out = append(out, Signal{
			Code:     CodeHeavyResult,
			Severity: SeverityWarn,
			Section:  fmt.Sprintf("history/%s#%d", msg.Role, i),
			Message: fmt.Sprintf("one %s entry is %.0f%% of the prompt: %d tokens",
				msg.Role, share(tokens, in.Plan.PromptTokens)*100, tokens),
			Fix:    "paginate tool output",
			Tokens: tokens,
		})
	}
	return out
}

// repeatedRead flags a file the agent keeps reading.
func repeatedRead(in ruleInput) []Signal {
	counts := make(map[string]int, len(in.Opts.RecentReads))
	for _, path := range in.Opts.RecentReads {
		if path == "" {
			continue
		}
		counts[path]++
	}
	type readCount struct {
		path  string
		count int
	}
	var repeated []readCount
	for path, count := range counts {
		if count >= rereadMinCount {
			repeated = append(repeated, readCount{path: path, count: count})
		}
	}
	sort.Slice(repeated, func(i, j int) bool {
		if repeated[i].count != repeated[j].count {
			return repeated[i].count > repeated[j].count
		}
		return repeated[i].path < repeated[j].path
	})
	out := make([]Signal, 0, len(repeated))
	for _, item := range repeated {
		out = append(out, Signal{
			Code:     CodeRepeatedRead,
			Severity: SeverityWarn,
			Section:  item.path,
			Message:  fmt.Sprintf("%s was read %d times in recent turns", item.path, item.count),
			Fix:      "keep the file content in context instead of reading it again",
			Tokens:   0,
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// noCacheFormat flags a model whose cache behaviour is unknown.
func noCacheFormat(in ruleInput) []Signal {
	if in.Plan.Model.CacheFormat != "" {
		return nil
	}
	return []Signal{{
		Code:     CodeNoCacheFormat,
		Severity: SeverityInfo,
		Section:  "model",
		Message:  fmt.Sprintf("model %s has no declared prompt cache format", in.Plan.Model.ID),
		Fix:      "declare cache format in models.json",
		Tokens:   0,
	}}
}

// localToolLimit flags a tool set too wide for a local model.
func localToolLimit(in ruleInput) []Signal {
	if !isLocalModel(in.Plan.Model) || in.Tools.Count <= in.Opts.LocalModelToolLimit {
		return nil
	}
	return []Signal{{
		Code:     CodeLocalToolLimit,
		Severity: SeverityWarn,
		Section:  "tools",
		Message: fmt.Sprintf("%d tools exceed the limit of %d for the local model %s",
			in.Tools.Count, in.Opts.LocalModelToolLimit, in.Plan.Model.ID),
		Fix:    "narrow the tool set",
		Tokens: in.Tools.Tokens,
	}}
}

// duplicateText flags two system layers that repeat the same guideline block.
func duplicateText(in ruleInput) []Signal {
	layers := systemLayers(in.Plan)
	var out []Signal
	for i := 0; i < len(layers); i++ {
		for j := i + 1; j < len(layers); j++ {
			block, found := sharedBlock(normalizeText(layers[i].Text), normalizeText(layers[j].Text))
			if !found {
				continue
			}
			out = append(out, Signal{
				Code:     CodeDuplicateText,
				Severity: SeverityWarn,
				Section:  layerSection(layers[i]),
				Message: fmt.Sprintf("layers %s and %s repeat the same %d byte block: %q",
					layers[i].Path, layers[j].Path, len(block), shorten(block, 60)),
				Fix:    "remove the duplicated guideline",
				Tokens: min(layers[i].Tokens, layers[j].Tokens),
			})
		}
	}
	return out
}

// emptyPrefix flags a request with nothing to reuse across calls.
func emptyPrefix(in ruleInput) []Signal {
	if in.Plan.SystemTokens != 0 || in.Plan.ToolsTokens != 0 {
		return nil
	}
	return []Signal{{
		Code:     CodeEmptyPrefix,
		Severity: SeverityInfo,
		Section:  "prefix",
		Message:  "cacheable prefix is empty: no system layers and no tool schemas",
		Fix:      "add global SYSTEM.md content so requests share a cached prefix",
		Tokens:   0,
	}}
}

// noContextWindow flags a model whose window is unknown, which makes every
// window rule blind.
func noContextWindow(in ruleInput) []Signal {
	if in.Plan.Model.ContextWindow != 0 {
		return nil
	}
	return []Signal{{
		Code:     CodeNoContextWindow,
		Severity: SeverityWarn,
		Section:  "model",
		Message:  fmt.Sprintf("model %s has no declared context window", in.Plan.Model.ID),
		Fix:      "set context_window in models.json",
		Tokens:   0,
	}}
}

// prefixUnpinned flags a child request whose shared boundary the engine did
// not confirm. The run is paid for by the prefix it re-reads, and an engine
// that ignores the pin field says nothing: silence is not a cache hit.
func prefixUnpinned(in ruleInput) []Signal {
	prefix := in.Plan.Prefix
	if !prefix.Child || prefix.Confirmed {
		return nil
	}
	message := "child request sent without a confirmed shared-prefix boundary"
	if reason := strings.TrimSpace(prefix.Reason); reason != "" {
		message = fmt.Sprintf("child request sent without a confirmed shared-prefix boundary: %s", reason)
	}

	return []Signal{{
		Code:     CodePrefixUnpinned,
		Severity: SeverityInfo,
		Section:  "prefix",
		Message:  message,
		Fix:      "a child run paid for by a full re-read of the prefix",
		Tokens:   in.Plan.CacheableTokens,
	}}
}

// volatilePatterns compiles the detectors on use, keeping the package free of
// shared state. They run once per request, so compiling is cheap enough.
func volatilePatterns() []volatilePattern {
	patterns := []volatilePattern{
		{label: "date", pattern: regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)},
		{label: "uuid", pattern: regexp.MustCompile(
			`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)},
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		patterns = append(patterns, volatilePattern{
			label: "home path",
			pattern: regexp.MustCompile(regexp.QuoteMeta(home) +
				`[/\\][^\s"'()<>,;:` + "`" + `]+`),
		})
	}
	return patterns
}

// volatileHits names the volatile patterns present in a text, in pattern order.
func volatileHits(patterns []volatilePattern, text string) []string {
	var hits []string
	for _, item := range patterns {
		if item.pattern.MatchString(text) {
			hits = append(hits, item.label)
		}
	}
	return hits
}

// systemLayers returns the layers whose text is assembled into the system
// prompt: the slots a duplicated guideline can hide between.
func systemLayers(plan prompt.Plan) []prompt.Layer {
	var out []prompt.Layer
	for _, layer := range plan.Layers {
		if layer.Text == "" {
			continue
		}
		switch layer.Slot {
		case prompt.SlotSystemHead, prompt.SlotSystem, prompt.SlotAppend:
			out = append(out, layer)
		}
	}
	return out
}

// sharedBlock compares normalized texts with a sliding window. The step is
// smaller than the window, so a guideline copied at any offset is still found,
// while the scan stays deterministic and linear in the layer size.
func sharedBlock(a, b string) (string, bool) {
	for start := 0; start+duplicateWindowBytes <= len(a); start += duplicateWindowStep {
		window := a[start : start+duplicateWindowBytes]
		if strings.Contains(b, window) {
			return window, true
		}
	}
	return "", false
}

// normalizeText folds case and whitespace so a copy that only differs in
// layout still reads as a duplicate.
func normalizeText(text string) string {
	return strings.ToLower(strings.Join(strings.Fields(text), " "))
}

// isLocalModel detects an endpoint served on the machine, where a wide tool
// set costs quality, not just tokens.
func isLocalModel(model provider.Model) bool {
	return model.Provider == "local" ||
		strings.Contains(model.BaseURL, "localhost") ||
		strings.Contains(model.BaseURL, "127.0.0.1")
}

// layerSection identifies a layer in Signal.Section.
func layerSection(layer prompt.Layer) string {
	section := layer.Slot + "/" + layer.Scope
	if layer.Path != "" {
		section = section + ":" + layer.Path
	}
	return section
}

// shown caps a list for a report message and notes what it left out.
func shown(items []string, n int) []string {
	if len(items) <= n {
		return items
	}
	return append(items[:n:n], fmt.Sprintf("(+%d more)", len(items)-n))
}

// shorten caps a quoted fragment so a report message stays readable.
func shorten(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return text[:n] + "..."
}
