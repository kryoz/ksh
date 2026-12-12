package analysis_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/analysis"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
)

const (
	bigSchema  = `{"type":"object","properties":{"path":{"type":"string"}}}`
	smallSchem = `{"type":"object"}`
	sharedText = "guideline "
)

// ruleCase is one scenario for one rule code: a plan, options, and whether
// the code is expected to fire.
type ruleCase struct {
	name      string
	code      string
	plan      prompt.Plan
	opts      analysis.Options
	wantFired bool
	severity  string
}

// basePlan is a clean request: no rule fires on it.
func basePlan() prompt.Plan {
	return prompt.Plan{
		Layers: []prompt.Layer{{
			Slot:      prompt.SlotSystem,
			Scope:     prompt.ScopeGlobal,
			Path:      "/cfg/SYSTEM.md",
			Bytes:     400,
			Tokens:    100,
			Hash:      "layerhash",
			Cacheable: true,
			Text:      "static guideline text for the agent",
		}},
		SystemTokens:  100,
		Tools:         []provider.ToolSpec{toolSpec("read", "read a file", bigSchema), toolSpec("grep", "search files", smallSchem)},
		ToolsTokens:   200,
		History:       []provider.Message{{Role: provider.RoleUser, Content: "first request"}, {Role: provider.RoleAssistant, Content: "first answer"}},
		HistoryTokens: 1000,
		Model: provider.Model{
			ID: "test-model", Provider: "openai", BaseURL: "https://api.example.com",
			ContextWindow: 100000, CacheFormat: "openai",
		},
		PrefixHash:      "prefix-1",
		PrevPrefixHash:  "prefix-1",
		CacheableTokens: 300,
		PromptTokens:    1300,
		WindowUsed:      0.013,
	}
}

func toolSpec(name, description, schema string) provider.ToolSpec {
	return provider.ToolSpec{Name: name, Description: description, Parameters: json.RawMessage(schema)}
}

func findSignal(signals []analysis.Signal, code string) (analysis.Signal, bool) {
	for _, signal := range signals {
		if signal.Code == code {
			return signal, true
		}
	}
	return analysis.Signal{}, false
}

func codes(signals []analysis.Signal) []string {
	out := make([]string, 0, len(signals))
	for _, signal := range signals {
		out = append(out, signal.Code)
	}
	return out
}

func TestRules(t *testing.T) {
	t.Parallel()

	home, homeErr := os.UserHomeDir()

	cases := []ruleCase{
		{
			name: "no rule fires on a clean plan",
			code: "any", plan: basePlan(),
			wantFired: false,
		},

		// K001 volatile content in the cacheable prefix.
		{
			name: "K001 date in a cached layer", code: analysis.CodeVolatilePrefix,
			plan:      withLayerText(basePlan(), "agent guidelines, refreshed 2024-05-06"),
			wantFired: true, severity: analysis.SeverityBlock,
		},
		{
			name: "K001 uuid in a cached layer", code: analysis.CodeVolatilePrefix,
			plan:      withLayerText(basePlan(), "session 3f2504e0-4f89-41d3-9a0c-0305e82c3301 guidelines"),
			wantFired: true, severity: analysis.SeverityBlock,
		},
		{
			name: "K001 static layer is clean", code: analysis.CodeVolatilePrefix,
			plan: basePlan(),
		},
		{
			name: "K001 date outside the cache is clean", code: analysis.CodeVolatilePrefix,
			plan: withLayerText(func() prompt.Plan {
				plan := basePlan()
				plan.Layers[0].Cacheable = false
				return plan
			}(), "guidelines refreshed 2024-05-06"),
		},
		{
			name: "K001 pinned layer is clean", code: analysis.CodeVolatilePrefix,
			plan: withLayerText(func() prompt.Plan {
				plan := basePlan()
				plan.Layers[0].Pinned = true
				return plan
			}(), "root /srv/app, session started 2024-05-06"),
		},
		{
			name: "K001 date in a context file is clean", code: analysis.CodeVolatilePrefix,
			plan: withLayerText(func() prompt.Plan {
				plan := basePlan()
				plan.Layers[0].Slot = prompt.SlotContext
				plan.Layers[0].Scope = prompt.ScopeProject
				plan.Layers[0].Path = "/proj/AGENTS.md"
				return plan
			}(), "gate node up since 2024-05-06"),
			wantFired: false,
		},

		// K002 prefix hash changed.
		{
			name: "K002 prefix changed", code: analysis.CodePrefixChanged,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.PrevPrefixHash = "prefix-0"
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K002 first request has no previous prefix", code: analysis.CodePrefixChanged,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.PrevPrefixHash = ""
				return plan
			}(),
		},

		// K003 tool schemas dominate the prompt.
		{
			name: "K003 tools above the share", code: analysis.CodeHeavyTools,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.ToolsTokens = 600
				plan.PromptTokens = 1700
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K003 tools below a raised threshold", code: analysis.CodeHeavyTools,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.ToolsTokens = 600
				plan.PromptTokens = 1700
				return plan
			}(),
			opts: analysis.Options{WarnToolShare: 0.9},
		},
		{
			name: "K003 no tools is clean", code: analysis.CodeHeavyTools,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Tools = nil
				plan.ToolsTokens = 0
				plan.PromptTokens = 1100
				return plan
			}(),
		},

		// K004 history fills the window.
		{
			name: "K004 history above the share", code: analysis.CodeHeavyHistory,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.HistoryTokens = 80000
				plan.PromptTokens = 80300
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K004 short history is clean", code: analysis.CodeHeavyHistory,
			plan: basePlan(),
		},

		// K005 window nearly full.
		{
			name: "K005 window above the threshold", code: analysis.CodeWindowUsedHigh,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.PromptTokens = 95000
				plan.WindowUsed = 0.95
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K005 window below the threshold", code: analysis.CodeWindowUsedHigh,
			plan: basePlan(),
		},

		// K006 one heavy history entry.
		{
			name: "K006 one entry outweighs the prompt", code: analysis.CodeHeavyResult,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.History = append(plan.History, provider.Message{
					Role: provider.RoleTool, Content: strings.Repeat("x", 4000),
				})
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K006 small entries are clean", code: analysis.CodeHeavyResult,
			plan: basePlan(),
		},
		{
			name: "K006 respects a raised threshold", code: analysis.CodeHeavyResult,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.History = append(plan.History, provider.Message{
					Role: provider.RoleTool, Content: strings.Repeat("x", 4000),
				})
				return plan
			}(),
			opts: analysis.Options{WarnSingleResultShare: 0.9},
		},

		// K007 the same file read again and again.
		{
			name: "K007 file read three times", code: analysis.CodeRepeatedRead,
			plan:      basePlan(),
			opts:      analysis.Options{RecentReads: []string{"a.go", "b.go", "a.go", "a.go", "b.go"}},
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K007 file read twice is clean", code: analysis.CodeRepeatedRead,
			plan: basePlan(),
			opts: analysis.Options{RecentReads: []string{"a.go", "b.go", "a.go"}},
		},

		// K008 model without a cache format.
		{
			name: "K008 model without cache format", code: analysis.CodeNoCacheFormat,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Model.CacheFormat = ""
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityInfo,
		},
		{
			name: "K008 model with cache format", code: analysis.CodeNoCacheFormat,
			plan: basePlan(),
		},

		// K009 too many tools for a local model.
		{
			name: "K009 local model with many tools", code: analysis.CodeLocalToolLimit,
			plan:      localPlan(21),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K009 local model within the default limit", code: analysis.CodeLocalToolLimit,
			plan: localPlan(20),
		},
		{
			name: "K009 remote model with many tools", code: analysis.CodeLocalToolLimit,
			plan: func() prompt.Plan {
				plan := localPlan(21)
				plan.Model.Provider = "openai"
				plan.Model.BaseURL = "https://api.example.com"
				return plan
			}(),
		},
		{
			name: "K009 honours a configured limit", code: analysis.CodeLocalToolLimit,
			plan: localPlan(3),
			opts: analysis.Options{LocalModelToolLimit: 10},
		},
		{
			name: "K009 localhost endpoint counts as local", code: analysis.CodeLocalToolLimit,
			plan: func() prompt.Plan {
				plan := localPlan(21)
				plan.Model.Provider = "openai"
				plan.Model.BaseURL = "http://127.0.0.1:8080/v1"
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},

		// K010 duplicated guideline text between system layers.
		{
			name: "K010 shared block between layers", code: analysis.CodeDuplicateText,
			plan:      duplicatedPlan(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K010 distinct layers are clean", code: analysis.CodeDuplicateText,
			plan:      distinctPlan(),
			wantFired: false,
		},

		// K011 empty cacheable prefix.
		{
			name: "K011 no system and no tools", code: analysis.CodeEmptyPrefix,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Layers = nil
				plan.SystemTokens = 0
				plan.Tools = nil
				plan.ToolsTokens = 0
				plan.CacheableTokens = 0
				plan.PromptTokens = 1000
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityInfo,
		},
		{
			name: "K011 tools alone make a prefix", code: analysis.CodeEmptyPrefix,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Layers = nil
				plan.SystemTokens = 0
				return plan
			}(),
		},

		// K012 model without a context window.
		{
			name: "K012 window not declared", code: analysis.CodeNoContextWindow,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Model.ContextWindow = 0
				plan.WindowUsed = 0
				return plan
			}(),
			wantFired: true, severity: analysis.SeverityWarn,
		},
		{
			name: "K012 window declared", code: analysis.CodeNoContextWindow,
			plan: basePlan(),
		},
		// K014 child request whose shared boundary the engine did not confirm.
		{
			name: "K014 child without a confirmed pin", code: analysis.CodePrefixUnpinned,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Prefix = prompt.PrefixPin{Child: true, Reason: "engine has no shared_prefix"}

				return plan
			}(),
			wantFired: true, severity: analysis.SeverityInfo,
		},
		{
			name: "K014 child with a confirmed pin", code: analysis.CodePrefixUnpinned,
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.Prefix = prompt.PrefixPin{Child: true, Confirmed: true}

				return plan
			}(),
		},
		{
			name: "K014 a plain request has no boundary to pin", code: analysis.CodePrefixUnpinned,
			plan: basePlan(),
		},
	}

	if homeErr == nil {
		cases = append(cases, ruleCase{
			name: "K001 home path in a cached layer", code: analysis.CodeVolatilePrefix,
			plan:      withLayerText(basePlan(), "notes are at "+filepath.Join(home, "notes", "todo.md")),
			wantFired: true, severity: analysis.SeverityBlock,
		})
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			report := analysis.Analyze(tc.plan, tc.opts)
			if tc.code == "any" {
				if len(report.Signals) != 0 {
					t.Fatalf("clean plan yielded signals %v, want none", codes(report.Signals))
				}
				return
			}

			signal, found := findSignal(report.Signals, tc.code)
			if found != tc.wantFired {
				t.Fatalf("signal %s found = %v, want %v (signals %v)",
					tc.code, found, tc.wantFired, codes(report.Signals))
			}
			if !tc.wantFired {
				return
			}
			if tc.severity != "" && signal.Severity != tc.severity {
				t.Fatalf("signal %s severity = %q, want %q", tc.code, signal.Severity, tc.severity)
			}
			if signal.Message == "" || signal.Fix == "" {
				t.Fatalf("signal %s must carry a message and a fix, got %+v", tc.code, signal)
			}
			if strings.ContainsAny(signal.Message, "\t\n") {
				t.Fatalf("signal %s message must be one line: %q", tc.code, signal.Message)
			}
		})
	}
}

func TestVerdict(t *testing.T) {
	t.Parallel()

	blocking := withLayerText(basePlan(), "guidelines as of 2024-05-06")
	warning := basePlan()
	warning.ToolsTokens = 600
	warning.PromptTokens = 1700
	onlyInfo := basePlan()
	onlyInfo.Model.CacheFormat = ""

	cases := []struct {
		name string
		plan prompt.Plan
		want string
	}{
		{name: "clean plan is ok", plan: basePlan(), want: analysis.VerdictOK},
		{name: "info only is ok", plan: onlyInfo, want: analysis.VerdictOK},
		{name: "warn signal warns", plan: warning, want: analysis.VerdictWarn},
		{name: "block signal blocks", plan: blocking, want: analysis.VerdictBlock},
		{name: "block wins over warn", plan: func() prompt.Plan {
			plan := blocking
			plan.ToolsTokens = 600
			plan.PromptTokens = 1700
			return plan
		}(), want: analysis.VerdictBlock},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			if got := analysis.Analyze(tc.plan, analysis.Options{}).Verdict; got != tc.want {
				t.Fatalf("Verdict = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSignalsSortedBySeverityThenCode(t *testing.T) {
	t.Parallel()

	plan := withLayerText(basePlan(), "guidelines as of 2024-05-06")
	plan.ToolsTokens = 600
	plan.PromptTokens = 1700
	plan.PrevPrefixHash = "prefix-0"
	plan.Model.CacheFormat = ""

	report := analysis.Analyze(plan, analysis.Options{})
	want := []string{
		analysis.CodeVolatilePrefix,
		analysis.CodePrefixChanged,
		analysis.CodeHeavyTools,
		analysis.CodeNoCacheFormat,
	}
	got := codes(report.Signals)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("codes = %v, want %v", got, want)
	}
}

func TestReportStats(t *testing.T) {
	t.Parallel()

	plan := basePlan()
	plan.History = append(plan.History, provider.Message{
		Role:    provider.RoleTool,
		Content: "line one\nline two\t" + strings.Repeat("y", 200),
	})
	plan.WindowUsed = 0
	report := analysis.Analyze(plan, analysis.Options{})

	if report.ModelID != "test-model" {
		t.Fatalf("ModelID = %q, want %q", report.ModelID, "test-model")
	}
	if len(report.Sections) != 1 {
		t.Fatalf("Sections = %d, want 1", len(report.Sections))
	}
	section := report.Sections[0]
	if section.Slot != prompt.SlotSystem || section.Path != "/cfg/SYSTEM.md" || section.Hash != "layerhash" {
		t.Fatalf("Section = %+v, want the plan layer", section)
	}
	if want := 100.0 / 1300.0; section.Share != want {
		t.Fatalf("Section.Share = %v, want %v", section.Share, want)
	}

	if report.Tools.Count != 2 || report.Tools.Tokens != 200 {
		t.Fatalf("Tools = %+v, want 2 tools and 200 tokens", report.Tools)
	}
	if want := 200.0 / 1300.0; report.Tools.Share != want {
		t.Fatalf("Tools.Share = %v, want %v", report.Tools.Share, want)
	}
	if len(report.Tools.Top) != 2 || report.Tools.Top[0].Name != "read" || report.Tools.Top[1].Name != "grep" {
		t.Fatalf("Tools.Top = %+v, want read then grep", report.Tools.Top)
	}
	if report.Tools.Top[0].Tokens <= report.Tools.Top[1].Tokens {
		t.Fatalf("Tools.Top is not ranked by weight: %+v", report.Tools.Top)
	}

	if report.History.Messages != 3 || report.History.Tokens != 1000 {
		t.Fatalf("History = %+v, want 3 messages and 1000 tokens", report.History)
	}
	if len(report.History.Heaviest) == 0 {
		t.Fatal("History.Heaviest is empty")
	}
	if report.History.Heaviest[0].Role != provider.RoleTool {
		t.Fatalf("heaviest message role = %q, want tool", report.History.Heaviest[0].Role)
	}
	if strings.ContainsAny(report.History.Heaviest[0].Preview, "\n\t") {
		t.Fatalf("preview must be one line: %q", report.History.Heaviest[0].Preview)
	}
	if !strings.HasSuffix(report.History.Heaviest[0].Preview, "...") {
		t.Fatalf("a truncated preview must end with an ellipsis: %q", report.History.Heaviest[0].Preview)
	}
	if runes := len([]rune(report.History.Heaviest[0].Preview)); runes != 83 {
		t.Fatalf("preview length = %d runes, want 80 plus the ellipsis", runes)
	}

	if report.Totals.PromptTokens != 1300 || report.Totals.ContextWindow != 100000 {
		t.Fatalf("Totals = %+v, want the plan counts", report.Totals)
	}
	if want := 1300.0 / 100000.0; report.Totals.WindowUsed != want {
		t.Fatalf("WindowUsed = %v, want the recomputed %v", report.Totals.WindowUsed, want)
	}
}

func TestCacheStat(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name       string
		plan       prompt.Plan
		opts       analysis.Options
		wantHit    bool
		wantSaved  float64
		wantFormat string
	}{
		{
			name: "same prefix is a hit", plan: basePlan(),
			wantHit: true, wantSaved: 0, wantFormat: "openai",
		},
		{
			name: "first request is not a hit",
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.PrevPrefixHash = ""
				return plan
			}(),
			wantHit: false, wantSaved: 0, wantFormat: "openai",
		},
		{
			name: "changed prefix is not a hit",
			plan: func() prompt.Plan {
				plan := basePlan()
				plan.PrevPrefixHash = "prefix-0"
				return plan
			}(),
			wantHit: false, wantSaved: 0, wantFormat: "openai",
		},
		{
			name: "price turns cached tokens into savings", plan: basePlan(),
			opts:    analysis.Options{CachePricePerToken: 0.0000005},
			wantHit: true, wantSaved: 300 * 0.0000005, wantFormat: "openai",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cache := analysis.Analyze(tc.plan, tc.opts).Cache
			if cache.Hit != tc.wantHit {
				t.Fatalf("Hit = %v, want %v", cache.Hit, tc.wantHit)
			}
			if cache.EstSavedUSD != tc.wantSaved {
				t.Fatalf("EstSavedUSD = %v, want %v", cache.EstSavedUSD, tc.wantSaved)
			}
			if cache.Format != tc.wantFormat {
				t.Fatalf("Format = %q, want %q", cache.Format, tc.wantFormat)
			}
			if cache.PrefixHash != tc.plan.PrefixHash || cache.CacheableTokens != tc.plan.CacheableTokens {
				t.Fatalf("Cache = %+v, want the plan prefix values", cache)
			}
		})
	}
}

func TestOptionsDefaultsApplied(t *testing.T) {
	t.Parallel()

	// The same plan must cross the default tool share and stay under a raised
	// one, which proves the zero value resolves to DefaultWarnToolShare.
	plan := basePlan()
	plan.ToolsTokens = 600
	plan.PromptTokens = 1700

	if _, found := findSignal(analysis.Analyze(plan, analysis.Options{}).Signals, analysis.CodeHeavyTools); !found {
		t.Fatal("default tool share must fire at 35% of the prompt")
	}
	raised := analysis.Analyze(plan, analysis.Options{WarnToolShare: 0.9})
	if _, found := findSignal(raised.Signals, analysis.CodeHeavyTools); found {
		t.Fatal("a raised tool share must suppress the signal")
	}

	// Window default is 0.85: 0.86 fires, 0.84 does not.
	near := basePlan()
	near.PromptTokens = 86000
	near.WindowUsed = 0.86
	if _, found := findSignal(analysis.Analyze(near, analysis.Options{}).Signals, analysis.CodeWindowUsedHigh); !found {
		t.Fatal("default window threshold 0.85 must fire at 0.86")
	}
	under := basePlan()
	under.PromptTokens = 84000
	under.WindowUsed = 0.84
	if _, found := findSignal(analysis.Analyze(under, analysis.Options{}).Signals, analysis.CodeWindowUsedHigh); found {
		t.Fatal("default window threshold 0.85 must not fire at 0.84")
	}
}

func TestReportIsDeterministic(t *testing.T) {
	t.Parallel()

	plans := map[string]prompt.Plan{
		"clean": basePlan(),
		"noisy": func() prompt.Plan {
			plan := duplicatedPlan()
			volatile := "guidelines as of 2024-05-06, session 3f2504e0-4f89-41d3-9a0c-0305e82c3301"
			plan.Layers = append(plan.Layers, prompt.Layer{
				Slot: prompt.SlotSystemHead, Scope: prompt.ScopeGlobal, Path: "/cfg/SYSTEM_HEAD.md",
				Bytes: len(volatile), Tokens: 30, Hash: "h3", Cacheable: true, Text: volatile,
			})
			plan.ToolsTokens = 600
			plan.PromptTokens = 1700
			plan.PrevPrefixHash = "prefix-0"
			plan.Model.CacheFormat = ""
			plan.Model.ContextWindow = 0
			plan.History = append(plan.History, provider.Message{Role: provider.RoleTool, Content: strings.Repeat("z", 5000)})
			return plan
		}(),
	}
	opts := []analysis.Options{
		{},
		{CachePricePerToken: 0.0000005, WarnToolShare: 0.1, WarnHistoryShare: 0.2, WarnWindowUsed: 0.3,
			WarnSingleResultShare: 0.05, LocalModelToolLimit: 1, RecentReads: []string{"a.go", "a.go", "a.go"}},
	}

	for name, plan := range plans {
		for i, opt := range opts {
			first, err := json.Marshal(analysis.Analyze(plan, opt))
			if err != nil {
				t.Fatalf("marshal report: %v", err)
			}
			second, err := json.Marshal(analysis.Analyze(plan, opt))
			if err != nil {
				t.Fatalf("marshal report: %v", err)
			}
			if string(first) != string(second) {
				t.Fatalf("%s opts %d: reports differ\n%s\n%s", name, i, first, second)
			}
			var decoded map[string]any
			if err := json.Unmarshal(first, &decoded); err != nil {
				t.Fatalf("unmarshal report: %v", err)
			}
			for _, key := range []string{"request_id", "model_id", "sections", "tools", "history", "cache", "signals", "verdict", "totals"} {
				if _, ok := decoded[key]; !ok {
					t.Fatalf("%s opts %d: report JSON misses %q", name, i, key)
				}
			}
		}
	}
}

func withLayerText(plan prompt.Plan, text string) prompt.Plan {
	plan.Layers[0].Text = text
	plan.Layers[0].Bytes = len(text)
	return plan
}

func localPlan(tools int) prompt.Plan {
	plan := basePlan()
	plan.Model.Provider = "local"
	plan.Model.BaseURL = "http://localhost:8080/v1"
	plan.Tools = nil
	for i := 0; i < tools; i++ {
		plan.Tools = append(plan.Tools, toolSpec(fmt.Sprintf("tool-%02d", i), "do work", smallSchem))
	}
	return plan
}

// duplicatedPlan builds two system layers that repeat the same block of well
// over 120 bytes, at a different offset in each layer.
func duplicatedPlan() prompt.Plan {
	block := strings.Repeat(sharedText, 20)
	return twoLayerPlan("alpha "+block+" tail a", "beta "+block+" tail b")
}

// distinctPlan builds two system layers of comparable size that share no block.
func distinctPlan() prompt.Plan {
	return twoLayerPlan(
		"alpha "+strings.Repeat("guideline ", 20)+" tail a",
		"beta "+strings.Repeat("policy note ", 20)+" tail b")
}

func twoLayerPlan(first, second string) prompt.Plan {
	plan := basePlan()
	plan.Layers = []prompt.Layer{
		{Slot: prompt.SlotSystem, Scope: prompt.ScopeGlobal, Path: "/cfg/SYSTEM.md",
			Text: first, Bytes: len(first), Tokens: 100, Hash: "h1", Cacheable: true},
		{Slot: prompt.SlotAppend, Scope: prompt.ScopeProject, Path: "/proj/APPEND_SYSTEM.md",
			Text: second, Bytes: len(second), Tokens: 80, Hash: "h2", Cacheable: true},
	}
	return plan
}
