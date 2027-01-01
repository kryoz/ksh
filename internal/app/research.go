package app

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kryoz/ksh/internal/child"
	"github.com/kryoz/ksh/internal/tools"
)

// researchCaptureTimeout bounds the small model call that distills a finished
// research report into an inbox proposal.
const researchCaptureTimeout = 30 * time.Second

// childSource adapts a runner to the tools' Runner interface: the runner
// returns its own result shape, the tool renders a plain one.
type childSource struct {
	runner   *atomic.Pointer[child.Runner]
	disabled string
	// after records the outcome outside the child's own context.
	after func(context.Context, tools.RunRequest, tools.RunReport)
}

// Run implements tools.Runner.
func (s childSource) Run(ctx context.Context, req tools.RunRequest) (tools.RunReport, error) {
	runner := s.runner.Load()
	if !runner.Config().Enabled {
		return tools.RunReport{}, fmt.Errorf("%s", s.disabled)
	}
	result, err := runner.Run(ctx, req.Goal, req.Scope, req.Report, child.WithEmit(req.Emit))
	if err != nil {
		return tools.RunReport{}, err
	}
	out := tools.RunReport{
		Role:             result.Role,
		Mode:             result.Mode,
		PrefixPinned:     result.PrefixPinned,
		PrefixReason:     result.PrefixReason,
		OwnContext:       result.OwnContext,
		Model:            result.Model,
		Effort:           result.Effort,
		Requests:         result.Requests,
		PromptTokens:     result.PromptTokens,
		CompletionTokens: result.CompletionTokens,
		TimedOut:         result.TimedOut,
		WrappedUp:        result.WrappedUp,
		Cancelled:        result.Cancelled,
		Report:           result.Report,
		SessionPath:      result.SessionPath,
	}
	if s.after != nil && result.ReportProduced && !result.Cancelled {
		s.after(ctx, req, out)
	}

	return out, nil
}

// Research answers the /research command. The report is pre-rendered text, so a
// client shows it without knowing the shape of a child result.
func (a *App) Research(ctx context.Context, goal, scope, report string, emit func(string)) (json.RawMessage, error) {
	runner := a.current().researchRunner.Load()
	if !runner.Config().Enabled {
		return nil, fmt.Errorf("the research mode is switched off: set research.enabled in config.json")
	}
	result, err := a.current().researchSource.Run(ctx, tools.RunRequest{Goal: goal, Scope: scope, Report: report, Emit: emit})
	if err != nil {
		return nil, fmt.Errorf("research run: %w", err)
	}

	raw, err := json.Marshal(map[string]any{
		"role":              result.Role,
		"mode":              result.Mode,
		"prefix_pinned":     result.PrefixPinned,
		"prefix_reason":     result.PrefixReason,
		"own_context":       result.OwnContext,
		"model":             result.Model,
		"reasoning_effort":  result.Effort,
		"requests":          result.Requests,
		"prompt_tokens":     result.PromptTokens,
		"completion_tokens": result.CompletionTokens,
		"timed_out":         result.TimedOut,
		"wrapped_up":        result.WrappedUp,
		"cancelled":         result.Cancelled,
		"text":              tools.RenderRun(result),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding research report: %w", err)
	}

	return raw, nil
}

// captureResearch distills a finished research report into one inbox proposal.
// A capture failure never fails the research report the caller is waiting for.
func (p *project) captureResearch(ctx context.Context, req tools.RunRequest, rep tools.RunReport) {
	if p.memory == nil || rep.Cancelled || strings.TrimSpace(rep.Report) == "" {
		return
	}
	captureCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), researchCaptureTimeout)
	defer cancel()

	if err := p.memory.OnResearch(captureCtx, req.Goal, req.Scope, rep.Report); err != nil {
		log.Printf("memory: capturing the research result: %v", err)
	}
}

// sessionsDir is the directory of a project's session family.
func sessionsDir(globalDir string) string {
	return filepath.Join(globalDir, "sessions")
}
