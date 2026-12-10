package app

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/tools"
	"github.com/kryoz/ksh/internal/web"
)

// childSource adapts a runner to the tools' Runner interface: the runner
// returns its own result shape, the tool renders a plain one.
type childSource struct {
	runner *child.Runner
}

// Run implements tools.Runner.
func (s childSource) Run(ctx context.Context, req tools.RunRequest) (tools.RunReport, error) {
	result, err := s.runner.Run(ctx, req.Goal, req.Scope, req.Report)
	if err != nil {
		return tools.RunReport{}, err
	}

	return tools.RunReport{
		Role:             result.Role,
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
// client shows it without knowing the shape of a child result.
func (a *App) Research(ctx context.Context, goal, scope, report string) (json.RawMessage, error) {
	if !a.runner.Config().Enabled {
		return nil, fmt.Errorf("the research mode is switched off: set research.enabled in config.json")
	}

	result, err := childSource{runner: a.runner}.Run(ctx, tools.RunRequest{Goal: goal, Scope: scope, Report: report})
	if err != nil {
		return nil, fmt.Errorf("research run: %w", err)
	}

	raw, err := json.Marshal(map[string]any{
		"role":              result.Role,
		"mode":              result.Mode,
		"prefix_pinned":     result.PrefixPinned,
		"prefix_reason":     result.PrefixReason,
		"requests":          result.Requests,
		"prompt_tokens":     result.PromptTokens,
		"completion_tokens": result.CompletionTokens,
		"budget_exhausted":  result.BudgetExhausted,
		"text":              tools.RenderRun(result),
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

// webSource returns the web layer for the child tools, nil when the page
// reader is switched off: a child run gets exactly what the parent has.
func webSource(pages *web.Service) tools.WebSource {
	if pages == nil || !pages.Config().Enabled {
		return nil
	}

	return pages
}
