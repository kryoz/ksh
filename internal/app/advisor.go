package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/protocol"
	"github.com/kryoz/ksh/internal/provider"
)

// startAdvisor builds the advisor runtime for the project when it is enabled
// and its model is in the catalog. A disabled advisor or an empty model
// returns nil, nil: the session works without it. An unknown model is an
// error the caller warns about, never a failed build.
func (p *project) startAdvisor(agent *core.Agent, analyzer core.Analyzer) (*advisor.Runtime, error) {
	return startAdvisorWith(p, agent, analyzer, p.advisorConfig)
}

// startAdvisorWith builds the advisor runtime for one config, without changing
// the running watcher. A disabled advisor or an empty model returns nil, nil.
func startAdvisorWith(proj *project, agent *core.Agent, analyzer core.Analyzer, cfg advisor.Config) (*advisor.Runtime, error) {
	if !cfg.Enabled || cfg.Model == "" {
		return nil, nil
	}
	model, ok := proj.catalog.Get(cfg.Model)
	if !ok {
		return nil, fmt.Errorf("advisor model %q is not in the catalog", cfg.Model)
	}
	rt, err := advisor.New(agent, cfg, advisor.Options{
		Root:       proj.root,
		GlobalDir:  proj.globalDir,
		ProjectDir: proj.projectDir,
		Analyze:    analyzer,
		Optimize:   proj.optimizer,
		Env:        proj.env,
	}, model)
	if err != nil {
		return nil, err
	}
	return rt, nil
}

// stopAdvisor stops the running advisor runtime, if any, and clears the
// turn-end hook so the main agent runs unwatched again.
func (p *project) stopAdvisor(agent *core.Agent) {
	if p.advisor == nil {
		return
	}
	p.advisor.Stop()
	p.advisor = nil
	agent.SetTurnEndHook(nil)
}

// Advisor answers the /advisor command: on, off, toggle and status. Enabling
// starts the watcher and stores advisor.enabled in the project config, so the
// choice survives a restart the way a language or style choice does; the
// global config stays the default every project inherits.
func (a *App) Advisor(action, model string) (json.RawMessage, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()

	proj := a.current()
	if proj == nil {
		return nil, fmt.Errorf("app: no project is open")
	}
	switch action {
	case "status":
		return json.Marshal(proj.advisorStatus())
	case "on":
		return a.advisorOn(proj, model)
	case "off":
		if err := a.advisorOff(proj); err != nil {
			return nil, err
		}
		return json.Marshal(proj.advisorStatus())
	case "", "toggle":
		if proj.advisor != nil {
			if err := a.advisorOff(proj); err != nil {
				return nil, err
			}
			return json.Marshal(proj.advisorStatus())
		}
		return a.advisorOn(proj, model)
	default:
		return nil, fmt.Errorf("unknown advisor action %q: on, off, toggle or status", action)
	}
}

func (a *App) advisorOn(proj *project, modelOverride string) (json.RawMessage, error) {
	if proj.advisor != nil {
		return json.Marshal(proj.advisorStatus())
	}
	cfg := proj.advisorConfig
	if modelOverride != "" {
		cfg.Model = modelOverride
		proj.advisorConfig.Model = modelOverride
	}
	if cfg.Model == "" {
		return nil, fmt.Errorf("advisor has no model: set advisor.model in config.json or pass a model")
	}
	if _, ok := proj.catalog.Get(cfg.Model); !ok {
		return nil, fmt.Errorf("advisor model %q is not in the catalog", cfg.Model)
	}
	saved := cfg
	saved.Enabled = true
	proj.advisorConfig.Enabled = true
	model, _ := proj.catalog.Get(cfg.Model)
	rt, err := advisor.New(a.Agent, saved, advisor.Options{
		Root:       proj.root,
		GlobalDir:  proj.globalDir,
		ProjectDir: proj.projectDir,
		Analyze:    a.analyzer,
		Optimize:   proj.optimizer,
		Env:        proj.env,
	}, model)
	if err != nil {
		proj.advisorConfig.Enabled = false
		return nil, err
	}
	proj.advisor = rt
	a.Agent.SetTurnEndHook(rt.Notify)
	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WriteAdvisorEnabled(path, true); err != nil {
		proj.stopAdvisor(a.Agent)
		proj.advisorConfig.Enabled = false
		return nil, fmt.Errorf("advisor on: %w", err)
	}
	if modelOverride != "" {
		if err := config.WriteAdvisorModel(path, modelOverride); err != nil {
			return nil, fmt.Errorf("advisor on: %w", err)
		}
	}
	return json.Marshal(proj.advisorStatus())
}

func (a *App) advisorOff(proj *project) error {
	proj.stopAdvisor(a.Agent)
	proj.advisorConfig.Enabled = false
	if err := config.WriteAdvisorEnabled(filepath.Join(proj.projectDir, "config.json"), false); err != nil {
		return fmt.Errorf("advisor off: %w", err)
	}
	return nil
}

// advisorStatus is the state a client reads through the advisor status
// action: running when a watcher is up, no_model when it is enabled but has
// no model in the catalog, disabled when it is switched off.
func (p *project) advisorStatus() advisor.Status {
	if p.advisor != nil {
		return p.advisor.Status()
	}
	cfg := p.advisorConfig
	if !cfg.Enabled {
		return advisor.Status{Enabled: false, Model: cfg.Model, ReasoningEffort: cfg.ReasoningEffort, ReviewMode: cfg.ReviewMode, ReviewInterval: cfg.ReviewInterval, MaxNotesPerUpdate: cfg.MaxNotesPerUpdate, ImmuneTurns: cfg.ImmuneTurns, ContinueSeverity: cfg.ContinueSeverity, State: advisor.StateDisabled}
	}
	return advisor.Status{Enabled: true, Model: cfg.Model, ReasoningEffort: cfg.ReasoningEffort, ReviewMode: cfg.ReviewMode, ReviewInterval: cfg.ReviewInterval, MaxNotesPerUpdate: cfg.MaxNotesPerUpdate, ImmuneTurns: cfg.ImmuneTurns, ContinueSeverity: cfg.ContinueSeverity, State: advisor.StateNoModel}
}

// SetAdvisor applies the whole advisor choice at once: enabled, model,
// reasoning effort and the tuning fields (reviewInterval, maxNotesPerUpdate,
// immuneTurns, continueSeverity; an omitted tuning field keeps its current
// value). It restarts the watcher when any of them changes under a running
// advisor, stops it when turned off, and stores them in the project config,
// so a restart picks the same choice.
func (a *App) SetAdvisor(params protocol.AdvisorParams) (json.RawMessage, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()

	proj := a.current()
	if proj == nil {
		return nil, fmt.Errorf("app: no project is open")
	}
	enabled := params.Enabled
	model := strings.TrimSpace(params.Model)
	effort := strings.TrimSpace(params.ReasoningEffort)
	if !provider.ValidEffort(effort) {
		return nil, fmt.Errorf("unknown reasoning effort %q: known efforts: %s", effort, strings.Join(provider.Efforts(), ", "))
	}
	if model == "" {
		model = proj.advisorConfig.Model
	}
	if model != "" {
		if _, ok := proj.catalog.Get(model); !ok {
			return nil, fmt.Errorf("advisor model %q is not in the catalog", model)
		}
	}
	if enabled && model == "" {
		return nil, fmt.Errorf("advisor has no model: set advisor.model in config.json or pass a model")
	}
	cfg := proj.advisorConfig
	cfg.Enabled = enabled
	cfg.Model = model
	cfg.ReasoningEffort = effort
	if params.ReviewInterval != nil {
		cfg.ReviewInterval = *params.ReviewInterval
	}
	if params.BudgetRequests != nil {
		cfg.BudgetRequests = *params.BudgetRequests
	}
	if params.MaxNotesPerUpdate != nil {
		cfg.MaxNotesPerUpdate = *params.MaxNotesPerUpdate
	}
	if params.ImmuneTurns != nil {
		cfg.ImmuneTurns = *params.ImmuneTurns
	}
	if params.ContinueSeverity != "" {
		cfg.ContinueSeverity = params.ContinueSeverity
	}
	if params.ReviewMode != "" {
		cfg.ReviewMode = params.ReviewMode
	}
	cfg = cfg.Normalized()
	if enabled && proj.advisor != nil && cfg == proj.advisorConfig {
		return json.Marshal(proj.advisorStatus())
	}
	prev := proj.advisorConfig
	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WriteAdvisorEnabled(path, enabled); err != nil {
		return nil, fmt.Errorf("advisor set: %w", err)
	}
	if model != "" {
		if err := config.WriteAdvisorModel(path, model); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if err := config.WriteAdvisorReasoningEffort(path, effort); err != nil {
		return nil, fmt.Errorf("advisor set: %w", err)
	}
	if params.ReviewInterval != nil {
		if err := config.WriteAdvisorReviewInterval(path, cfg.ReviewInterval); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if params.BudgetRequests != nil {
		if err := config.WriteAdvisorBudgetRequests(path, cfg.BudgetRequests); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if params.MaxNotesPerUpdate != nil {
		if err := config.WriteAdvisorMaxNotesPerUpdate(path, cfg.MaxNotesPerUpdate); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if params.ImmuneTurns != nil {
		if err := config.WriteAdvisorImmuneTurns(path, cfg.ImmuneTurns); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if params.ContinueSeverity != "" {
		if err := config.WriteAdvisorContinueSeverity(path, cfg.ContinueSeverity); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if params.ReviewMode != "" {
		if err := config.WriteAdvisorReviewMode(path, cfg.ReviewMode); err != nil {
			return nil, fmt.Errorf("advisor set: %w", err)
		}
	}
	if enabled {
		modelEntry, _ := proj.catalog.Get(cfg.Model)
		rt, err := advisor.New(a.Agent, cfg, advisor.Options{
			Root:       proj.root,
			GlobalDir:  proj.globalDir,
			ProjectDir: proj.projectDir,
			Analyze:    a.analyzer,
			Optimize:   proj.optimizer,
			Env:        proj.env,
		}, modelEntry)
		if err != nil {
			_ = config.WriteAdvisorEnabled(path, prev.Enabled)
			if prev.Model != "" {
				_ = config.WriteAdvisorModel(path, prev.Model)
			}
			_ = config.WriteAdvisorReasoningEffort(path, prev.ReasoningEffort)
			if params.ReviewInterval != nil {
				_ = config.WriteAdvisorReviewInterval(path, prev.ReviewInterval)
			}
			if params.BudgetRequests != nil {
				_ = config.WriteAdvisorBudgetRequests(path, prev.BudgetRequests)
			}
			if params.MaxNotesPerUpdate != nil {
				_ = config.WriteAdvisorMaxNotesPerUpdate(path, prev.MaxNotesPerUpdate)
			}
			if params.ImmuneTurns != nil {
				_ = config.WriteAdvisorImmuneTurns(path, prev.ImmuneTurns)
			}
			if params.ContinueSeverity != "" {
				_ = config.WriteAdvisorContinueSeverity(path, prev.ContinueSeverity)
			}
			if params.ReviewMode != "" {
				_ = config.WriteAdvisorReviewMode(path, prev.ReviewMode)
			}
			return nil, err
		}
		proj.stopAdvisor(a.Agent)
		proj.advisor = rt
		a.Agent.SetTurnEndHook(rt.Notify)
	} else {
		proj.stopAdvisor(a.Agent)
	}
	proj.advisorConfig = cfg
	return json.Marshal(proj.advisorStatus())
}

// AdvisorState reports the advisor for the settings answer: whether it is on,
// its model and its state, so the tools-main button paints what runs now.
func (a *App) AdvisorState() (enabled bool, model, effort, state string, reviewInterval, maxNotesPerUpdate, immuneTurns int, continueSeverity, reviewMode string) {
	proj := a.current()
	if proj == nil {
		return false, "", "", advisor.StateDisabled, 5, 4, 3, advisor.SeverityBlocker, advisor.ReviewModeTurn
	}
	st := proj.advisorStatus()
	return st.Enabled, st.Model, st.ReasoningEffort, st.State, st.ReviewInterval, st.MaxNotesPerUpdate, st.ImmuneTurns, st.ContinueSeverity, st.ReviewMode
}

// AdvisorRuntime returns the running advisor watcher, or nil when the advisor
// is off. Task waits on it before a status transition.
func (a *App) AdvisorRuntime() *advisor.Runtime {
	proj := a.current()
	if proj == nil {
		return nil
	}
	return proj.advisor
}
