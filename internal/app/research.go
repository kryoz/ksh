package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/kryoz/ksh/internal/research"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/web"
)

// researchSource adapts the runner to the tool's source interface: the runner
// returns its own result shape, the tool renders a plain one.
type researchSource struct {
	runner *research.Runner
}

// Run implements tools.ResearchSource.
func (s researchSource) Run(ctx context.Context, goal, scope, report string) (tools.ResearchReport, error) {
	result, err := s.runner.Run(ctx, goal, scope, report)
	if err != nil {
		return tools.ResearchReport{}, err
	}

	return tools.ResearchReport{
		Mode:             result.Mode,
		PrefixPinned:     result.PrefixPinned,
		PrefixReason:     result.PrefixReason,
		Requests:         result.Requests,
		PromptTokens:     result.PromptTokens,
		CompletionTokens: result.CompletionTokens,
		BudgetExhausted:  result.BudgetExhausted,
		Report:           result.Report,
		SessionPath:      result.SessionPath,
	}, nil
}

// Research answers the /research command. The report is pre-rendered text, so a
// client shows it without knowing the shape of a research result.
func (a *App) Research(ctx context.Context, goal, scope, report string) (json.RawMessage, error) {
	if !a.runner.Config().Enabled {
		return nil, fmt.Errorf("the research mode is switched off: set research.enabled in config.json")
	}

	result, err := researchSource{runner: a.runner}.Run(ctx, goal, scope, report)
	if err != nil {
		return nil, fmt.Errorf("research run: %w", err)
	}

	raw, err := json.Marshal(map[string]any{
		"mode":              result.Mode,
		"prefix_pinned":     result.PrefixPinned,
		"prefix_reason":     result.PrefixReason,
		"requests":          result.Requests,
		"prompt_tokens":     result.PromptTokens,
		"completion_tokens": result.CompletionTokens,
		"budget_exhausted":  result.BudgetExhausted,
		"text":              tools.RenderResearch(result),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding research report: %w", err)
	}

	return raw, nil
}

// sessionsDir is the directory of a project's session family.
func sessionsDir(globalDir string) string {
	return filepath.Join(globalDir, "sessions")
}

// webSource returns the web layer for the research tools, nil when the page
// reader is switched off: a child run gets exactly what the parent has.
func webSource(pages *web.Service) tools.WebSource {
	if pages == nil || !pages.Config().Enabled {
		return nil
	}

	return pages
}
