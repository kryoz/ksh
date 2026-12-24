// Package analysis inspects a compiled request plan before it reaches the
// model. Every check is a deterministic Go rule, no LLM is involved, so the
// same plan always yields a byte-identical Report and Verdict.
package analysis

import (
	"sort"
	"strings"

	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
)

// Severities of a Signal, ordered from the one that blocks a request.
const (
	SeverityBlock = "block"
	SeverityWarn  = "warn"
	SeverityInfo  = "info"
)

// Verdicts of a Report.
const (
	VerdictOK    = "ok"
	VerdictWarn  = "warn"
	VerdictBlock = "block"
)

// Sizes of the ranked lists the report carries.
const (
	topTools     = 5
	topResults   = 5
	previewRunes = 80
)

// Report is the pre-flight analytics of one request. The TUI, the CLI and the
// web client render it as is, nothing is recomputed on their side.
type Report struct {
	// RequestID is left empty by Analyze: only the core knows the request
	// identity, so it fills this field before sending the report event.
	RequestID string      `json:"request_id"`
	ModelID   string      `json:"model_id"`
	Sections  []Section   `json:"sections"`
	Tools     ToolsStat   `json:"tools"`
	History   HistoryStat `json:"history"`
	Cache     CacheStat   `json:"cache"`
	Signals   []Signal    `json:"signals"`
	Verdict   string      `json:"verdict"`
	Totals    Totals      `json:"totals"`
}

// Section is one prompt layer with its share of the prompt. Text is the body
// the layer carries into the request: the report is a browser of the prompt, so
// a reader can open the words of a layer instead of only its weight.
type Section struct {
	Slot      string  `json:"slot"`
	Scope     string  `json:"scope"`
	Path      string  `json:"path"`
	Bytes     int     `json:"bytes"`
	Tokens    int     `json:"tokens"`
	Share     float64 `json:"share"`
	Cacheable bool    `json:"cacheable"`
	Hash      string  `json:"hash"`
	Text      string  `json:"text"`
}

// ToolWeight is the schema cost of one tool, with the description the model
// reads for it: the report is a browser of the catalog, so every tool of the
// request carries the words that say what it does, not only the heaviest few.
type ToolWeight struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Tokens      int    `json:"tokens"`
}

// ToolsStat summarizes the tool schemas carried by the request. Top keeps the
// heaviest few for the one-line summary, Tools carries every tool of the request
// in the same ranking, so a reader can open the whole catalog from the report.
type ToolsStat struct {
	Count  int          `json:"count"`
	Tokens int          `json:"tokens"`
	Share  float64      `json:"share"`
	Top    []ToolWeight `json:"top"`
	Tools  []ToolWeight `json:"tools"`
}

// ToolResult is one history entry ranked by weight.
type ToolResult struct {
	Role    string `json:"role"`
	Tokens  int    `json:"tokens"`
	Preview string `json:"preview"`
}

// HistoryStat summarizes the conversation sent with the request.
type HistoryStat struct {
	Messages int          `json:"messages"`
	Tokens   int          `json:"tokens"`
	Share    float64      `json:"share"`
	Heaviest []ToolResult `json:"heaviest"`
}

// CacheStat is the identity and the expected gain of the prompt cache.
type CacheStat struct {
	PrefixHash      string  `json:"prefix_hash"`
	PrevPrefixHash  string  `json:"prev_prefix_hash"`
	Hit             bool    `json:"hit"`
	CacheableTokens int     `json:"cacheable_tokens"`
	EstSavedUSD     float64 `json:"est_saved_usd"`
}

// Totals are the token counts of the request and how full the window is.
type Totals struct {
	PromptTokens  int     `json:"prompt_tokens"`
	SystemTokens  int     `json:"system_tokens"`
	ToolsTokens   int     `json:"tools_tokens"`
	HistoryTokens int     `json:"history_tokens"`
	TailTokens    int     `json:"tail_tokens"`
	ContextWindow int     `json:"context_window"`
	WindowUsed    float64 `json:"window_used"`
	// TokenFactor is the calibration the counts carry: 1 means the bytes/4
	// estimate went out uncalibrated, so a reader knows the share is a guess.
	TokenFactor float64 `json:"token_factor"`
}

// Signal is one finding of one rule, with the action that removes it.
type Signal struct {
	Code     string `json:"code"`
	Severity string `json:"severity"`
	Section  string `json:"section"`
	Message  string `json:"message"`
	Fix      string `json:"fix"`
	Tokens   int    `json:"tokens"`
}

// Options tunes the rule thresholds. A zero threshold means "use the
// documented default" from rules.go. CachePricePerToken is the exception:
// zero means "report no savings", there is no default price.
type Options struct {
	CachePricePerToken    float64 // USD per token served from the prompt cache
	WarnToolShare         float64 // default DefaultWarnToolShare
	WarnHistoryShare      float64 // default DefaultWarnHistoryShare
	WarnWindowUsed        float64 // default DefaultWarnWindowUsed
	WarnSingleResultShare float64 // default DefaultWarnSingleResultShare
	LocalModelToolLimit   int     // default DefaultLocalModelToolLimit
	// RecentReads lists file paths the agent read in recent turns, oldest
	// first; the core trims it to the window it wants K007 to see.
	RecentReads []string
}

// Analyze inspects a compiled plan and returns the report clients render.
func Analyze(plan prompt.Plan, opts Options) Report {
	resolved := opts.withDefaults()
	report := Report{
		ModelID:  plan.Model.ID,
		Sections: sections(plan),
		Tools:    toolsStat(plan),
		History:  historyStat(plan),
		Cache:    cacheStat(plan, resolved),
		Totals:   totalsOf(plan),
	}
	report.Signals = runRules(ruleInput{
		Plan:    plan,
		Opts:    resolved,
		Tools:   report.Tools,
		History: report.History,
		Cache:   report.Cache,
		Totals:  report.Totals,
	}, ruleSet())
	report.Verdict = verdictOf(report.Signals)
	return report
}

// withDefaults applies the documented default to every threshold left at zero.
func (o Options) withDefaults() Options {
	if o.WarnToolShare <= 0 {
		o.WarnToolShare = DefaultWarnToolShare
	}
	if o.WarnHistoryShare <= 0 {
		o.WarnHistoryShare = DefaultWarnHistoryShare
	}
	if o.WarnWindowUsed <= 0 {
		o.WarnWindowUsed = DefaultWarnWindowUsed
	}
	if o.WarnSingleResultShare <= 0 {
		o.WarnSingleResultShare = DefaultWarnSingleResultShare
	}
	if o.LocalModelToolLimit <= 0 {
		o.LocalModelToolLimit = DefaultLocalModelToolLimit
	}
	return o
}

// sections lists the prompt layers in plan order.
func sections(plan prompt.Plan) []Section {
	out := make([]Section, 0, len(plan.Layers))
	for _, layer := range plan.Layers {
		out = append(out, Section{
			Slot:      layer.Slot,
			Scope:     layer.Scope,
			Path:      layer.Path,
			Bytes:     layer.Bytes,
			Tokens:    layer.Tokens,
			Share:     share(layer.Tokens, plan.PromptTokens),
			Cacheable: layer.Cacheable,
			Hash:      layer.Hash,
			Text:      layer.Text,
		})
	}
	return out
}

// toolsStat ranks tool schemas by weight, heaviest first, name as tie-break.
func toolsStat(plan prompt.Plan) ToolsStat {
	weights := make([]ToolWeight, 0, len(plan.Tools))
	for _, tool := range plan.Tools {
		weights = append(weights, ToolWeight{Name: tool.Name, Description: tool.Description, Tokens: toolTokens(tool, plan.TokenFactor)})
	}
	sort.SliceStable(weights, func(i, j int) bool {
		if weights[i].Tokens != weights[j].Tokens {
			return weights[i].Tokens > weights[j].Tokens
		}
		return weights[i].Name < weights[j].Name
	})
	return ToolsStat{
		Count:  len(plan.Tools),
		Tokens: plan.ToolsTokens,
		Share:  share(plan.ToolsTokens, plan.PromptTokens),
		Top:    top(weights, topTools),
		Tools:  weights,
	}
}

// historyStat ranks history entries by weight; equal weights keep plan order.
func historyStat(plan prompt.Plan) HistoryStat {
	weights := make([]ToolResult, 0, len(plan.History))
	for _, msg := range plan.History {
		weights = append(weights, ToolResult{
			Role:    msg.Role,
			Tokens:  messageTokens(msg, plan.TokenFactor),
			Preview: preview(msg.Content),
		})
	}
	sort.SliceStable(weights, func(i, j int) bool {
		return weights[i].Tokens > weights[j].Tokens
	})
	return HistoryStat{
		Messages: len(plan.History),
		Tokens:   plan.HistoryTokens,
		Share:    share(plan.HistoryTokens, plan.PromptTokens),
		Heaviest: top(weights, topResults),
	}
}

// cacheStat reports the prefix identity. EstSavedUSD is
// CacheableTokens * CachePricePerToken: the price of the tokens a cache hit
// serves instead of a full read. With no price configured it stays 0.
func cacheStat(plan prompt.Plan, opts Options) CacheStat {
	return CacheStat{
		PrefixHash:      plan.PrefixHash,
		PrevPrefixHash:  plan.PrevPrefixHash,
		Hit:             plan.PrevPrefixHash != "" && plan.PrevPrefixHash == plan.PrefixHash,
		CacheableTokens: plan.CacheableTokens,
		EstSavedUSD:     float64(plan.CacheableTokens) * opts.CachePricePerToken,
	}
}

// totalsOf reports the plan counts. WindowUsed is recomputed when the compiler
// left it empty, so a report never shows an empty window for a full request.
func totalsOf(plan prompt.Plan) Totals {
	used := plan.WindowUsed
	if used == 0 && plan.Model.ContextWindow > 0 {
		used = float64(plan.PromptTokens) / float64(plan.Model.ContextWindow)
	}
	factor := plan.TokenFactor
	if factor <= 0 {
		factor = 1
	}
	return Totals{
		PromptTokens:  plan.PromptTokens,
		SystemTokens:  plan.SystemTokens,
		ToolsTokens:   plan.ToolsTokens,
		HistoryTokens: plan.HistoryTokens,
		TailTokens:    plan.TailTokens,
		ContextWindow: plan.Model.ContextWindow,
		WindowUsed:    used,
		TokenFactor:   factor,
	}
}

// messageTokens weights one history entry the same way the compiler prices the
// whole history, framing overhead included, on the engine's tokenizer.
func messageTokens(msg provider.Message, factor float64) int {
	return prompt.ScaleTokens(prompt.EstimateHistoryTokens([]provider.Message{msg}), factor)
}

// toolTokens estimates one tool schema: name, description and parameter
// schema are the bytes that reach the provider, scaled the way the plan scales
// its counts.
func toolTokens(tool provider.ToolSpec, factor float64) int {
	return prompt.ScaleTokens(prompt.EstimateTokens(tool.Name+tool.Description+string(tool.Parameters)), factor)
}

// preview renders the first previewRunes runes of content on one line so a TUI
// row stays readable; a truncated preview ends with an ASCII ellipsis.
func preview(text string) string {
	oneLine := strings.Join(strings.Fields(text), " ")
	runes := []rune(oneLine)
	if len(runes) <= previewRunes {
		return oneLine
	}
	return string(runes[:previewRunes]) + "..."
}

// share is part/total, 0 when there is nothing to divide by.
func share(part, total int) float64 {
	if total <= 0 || part <= 0 {
		return 0
	}
	return float64(part) / float64(total)
}

// top keeps the first n items of an already ranked list.
func top[T any](in []T, n int) []T {
	if len(in) <= n {
		return in
	}
	return in[:n:n]
}

// severityRank orders signals for the report.
func severityRank(severity string) int {
	switch severity {
	case SeverityBlock:
		return 0
	case SeverityWarn:
		return 1
	case SeverityInfo:
		return 2
	default:
		return 3
	}
}

// verdictOf is block on any block signal, warn on any warn, ok otherwise.
func verdictOf(signals []Signal) string {
	verdict := VerdictOK
	for _, signal := range signals {
		switch signal.Severity {
		case SeverityBlock:
			return VerdictBlock
		case SeverityWarn:
			verdict = VerdictWarn
		}
	}
	return verdict
}
