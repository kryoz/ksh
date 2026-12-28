package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/kryoz/ksh/internal/advisor"
	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
)

// startAdvisor builds the advisor runtime for the project when it is enabled
// and its model is in the catalog. A disabled advisor or an empty model
// returns nil, nil: the session works without it. An unknown model is an
// error the caller warns about, never a failed build.
func (p *project) startAdvisor(agent *core.Agent, analyzer core.Analyzer) (*advisor.Runtime, error) {
	cfg := p.advisorConfig
	if !cfg.Enabled || cfg.Model == "" {
		return nil, nil
	}
	model, ok := p.catalog.Get(cfg.Model)
	if !ok {
		return nil, fmt.Errorf("advisor model %q is not in the catalog", cfg.Model)
	}
	rt, err := advisor.New(agent, cfg, advisor.Options{
		Root:        p.root,
		GlobalDir:   p.globalDir,
		ProjectDir:  p.projectDir,
		SessionsDir: sessionsDir(p.globalDir),
		Analyze:     analyzer,
		Optimize:    p.optimizer,
		Env:         p.env,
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
		Root:        proj.root,
		GlobalDir:   proj.globalDir,
		ProjectDir:  proj.projectDir,
		SessionsDir: sessionsDir(proj.globalDir),
		Analyze:     a.analyzer,
		Optimize:    proj.optimizer,
		Env:         proj.env,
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
		return advisor.Status{Enabled: false, Model: cfg.Model, ReviewMode: cfg.ReviewMode, ReviewInterval: cfg.ReviewInterval, State: advisor.StateDisabled}
	}
	return advisor.Status{Enabled: true, Model: cfg.Model, ReviewMode: cfg.ReviewMode, ReviewInterval: cfg.ReviewInterval, State: advisor.StateNoModel}
}

// AdvisorState reports the advisor for the settings answer: whether it is on,
// its model and its state, so the tools-main button paints what runs now.
func (a *App) AdvisorState() (enabled bool, model, state string) {
	proj := a.current()
	if proj == nil {
		return false, "", advisor.StateDisabled
	}
	st := proj.advisorStatus()
	return st.Enabled, st.Model, st.State
}
