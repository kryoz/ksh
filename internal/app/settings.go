package app

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/kryoz/ksh/internal/config"
	"github.com/kryoz/ksh/internal/core"
	"github.com/kryoz/ksh/internal/prompt"
	"github.com/kryoz/ksh/internal/provider"
)

// Lang answers the specialization picker: the specialization whose built-in profile
// opens the system slot of the open project, and the profiles a client can name.
func (a *App) Lang() (string, []string) {
	proj := a.current()

	return proj.lang, prompt.LangProfiles()
}

// Style answers the change-style picker: the style the open project runs on,
// and the styles a client can name. An empty style is restrained.
func (a *App) Style() (string, []string) {
	return a.current().style, prompt.Styles()
}

// SetStyle answers the /style command: it stores the change style in the
// project config, rebuilds the prompt compiler of the open project and swaps
// it into the agent, so the next request of the running session carries the
// chosen style layer. Restrained is the default: the key is removed and the
// restrained layer rules again. The session clock is handed to the new
// compiler, so the environment layer of the cached prefix does not move
// under the conversation. A turn in flight keeps the prompt it started with:
// the swap is queued and lands when the run ends.
func (a *App) SetStyle(name string) (json.RawMessage, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	style := strings.ToLower(strings.TrimSpace(name))
	if !prompt.ValidStyle(style) {
		return nil, fmt.Errorf("unknown change style %q: known styles: %s",
			name, strings.Join(prompt.Styles(), ", "))
	}

	proj := a.current()
	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WritePromptStyle(path, style); err != nil {
		return nil, err
	}

	opts := proj.compiler.ChildOptions()
	opts.Style = style
	compiler := prompt.New(opts)
	now := a.Agent.SetProject(a.applyStyle(compiler, style))

	raw, err := json.Marshal(map[string]any{
		"style":  style,
		"config": path,
		"text": "change style: " + styleLabel(style) +
			"\nconfig: " + path +
			"\n" + langSwapNote(now),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the style report: %w", err)
	}

	return raw, nil
}

// applyStyle makes the new compiler and its style the state of the open
// project and returns the parts the agent swaps together. The project is
// written under the app lock, which every reader of it takes.
func (a *App) applyStyle(compiler *prompt.Compiler, style string) core.ProjectParts {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.proj.compiler = compiler
	a.proj.style = style

	return a.proj.parts()
}

// styleLabel is the style in the words a report shows: an empty style is
// restrained, not a style of zero.
func styleLabel(style string) string {
	if style == "" {
		return prompt.StyleRestrained
	}

	return style
}

// SetLang answers the /lang command: it stores the language in the project config,
// rebuilds the prompt compiler of the open project and swaps it into the agent, so
// the next request of the running session carries the chosen specialization template. An
// empty language asks for no template: the key is removed and the authored slots
// stand alone. The session clock is handed to the new compiler, so the environment
// layer of the cached prefix does not move under the conversation. A turn in flight
// keeps the prompt it started with: the swap is queued and lands when the run ends,
// so the choice is never lost to a busy agent.
func (a *App) SetLang(name string) (json.RawMessage, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	language := strings.ToLower(strings.TrimSpace(name))
	if language == "none" {
		language = ""
	}
	if language != "" {
		if _, ok := prompt.LangPrompt(language); !ok {
			return nil, fmt.Errorf("no built-in prompt template for %q: known templates: %s",
				name, strings.Join(prompt.LangProfiles(), ", "))
		}
	}

	proj := a.current()
	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WritePrimaryLang(path, language); err != nil {
		return nil, err
	}

	opts := proj.compiler.ChildOptions()
	opts.PrimaryLang = language
	compiler := prompt.New(opts)
	now := a.Agent.SetProject(a.applyLang(compiler, language))

	raw, err := json.Marshal(map[string]any{
		"language": language,
		"config":   path,
		"text": "specialization: " + langLabel(language) +
			"\nconfig: " + path +
			"\n" + langSwapNote(now),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the language report: %w", err)
	}

	return raw, nil
}

// applyLang makes the new compiler and its language the state of the open project
// and returns the parts the agent swaps together. The project is written under the
// app lock, which every reader of it takes.
func (a *App) applyLang(compiler *prompt.Compiler, language string) core.ProjectParts {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.proj.compiler = compiler
	a.proj.lang = language

	return a.proj.parts()
}

// langLabel is the language in the words a report shows: an empty name is no
// template, not a template of zero.
func langLabel(language string) string {
	if language == "" {
		return "none (authored slots only)"
	}

	return language
}

// langSwapNote says what the running session does with the choice: a swap that
// landed is carried by the next request, and one queued for a turn in flight
// lands when that turn ends.
func langSwapNote(now bool) string {
	if now {
		return "The running session recompiles its prompt; the next request carries it."
	}

	return "A turn is running: it keeps its prompt, and the new template lands when it ends."
}

// SetEffort answers the /effort command: it sets the reasoning effort of the model
// the agent runs on and stores it in the project config, so the choice survives the
// restart and every model of this project asks the endpoint for it. An empty effort
// removes the project key, and the catalog value of the model rules again. A model
// with reasoning switched off refuses a non-empty effort: the switch wins over the
// level, so accepting it would announce a setting the wire never sends.
func (a *App) SetEffort(effort string) (json.RawMessage, error) {
	a.configMu.Lock()
	defer a.configMu.Unlock()
	if !provider.ValidEffort(effort) {
		return nil, fmt.Errorf("unknown reasoning effort %q: known efforts: %s",
			effort, strings.Join(provider.Efforts(), ", "))
	}
	model := a.Agent.Model()
	if effort != "" && model.ReasoningDisabled() {
		return nil, fmt.Errorf("reasoning is switched off for model %q: remove \"reasoning\": false from the catalog before setting an effort", model.ID)
	}
	proj := a.current()
	path := filepath.Join(proj.projectDir, "config.json")
	if err := config.WriteReasoningEffort(path, effort); err != nil {
		return nil, err
	}
	a.Agent.SetEffort(effort)

	raw, err := json.Marshal(map[string]any{
		"effort": effort,
		"model":  model.ID,
		"config": path,
		"text": "reasoning effort: " + effortLabel(effort) +
			"\nmodel: " + model.ID +
			"\nconfig: " + path +
			"\n" + effortSavedNote(effort),
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the effort report: %w", err)
	}

	return raw, nil
}

// SwitchModel switches the running model to the catalog entry id, keeping the
// project reasoning effort a fresh start would apply: the config key overrides
// the catalog value of the new model, so an effort saved with SetEffort
// survives a model switch instead of falling back to the new model's catalog
// value (endpoint default for most entries).
func (a *App) SwitchModel(id string) error {
	// The effort read and the model switch hold configMu together, so a
	// concurrent SetEffort cannot land between them and be reverted by a
	// stale read of the config it just wrote.
	a.configMu.Lock()
	defer a.configMu.Unlock()
	proj := a.current()
	model, ok := proj.catalog.Get(id)
	if !ok {
		return fmt.Errorf("model %q is not in the catalog", id)
	}
	effort, err := config.LoadReasoningEffort(
		filepath.Join(proj.globalDir, "config.json"),
		filepath.Join(proj.projectDir, "config.json"),
	)
	if err != nil {
		return err
	}
	if effort != "" {
		if !provider.ValidEffort(effort) {
			return fmt.Errorf("config %s: reasoningEffort %q is not a known effort; known efforts: %s",
				filepath.Join(proj.projectDir, "config.json"), effort, strings.Join(provider.Efforts(), ", "))
		}
		model.ReasoningEffort = effort
	}
	a.Agent.SetModel(model)
	return nil
}

// SetDefaultModel stores a model id as the default of the global catalog, so a
// run started without --model opens on it. The id must be declared by the global
// catalog file itself: the loader refuses a default that file does not know, and
// a default written into a file that lacks the model would stop the next run.
func (a *App) SetDefaultModel(id string) (json.RawMessage, error) {
	name := strings.TrimSpace(id)
	path := filepath.Join(a.current().globalDir, "models.json")

	declared, err := config.LoadCatalog(path)
	if err != nil {
		return nil, err
	}
	if _, ok := declared.Get(name); !ok {
		return nil, fmt.Errorf("model %q is not in the global catalog %s", name, path)
	}

	if err := config.WriteDefaultModel(path, name); err != nil {
		return nil, err
	}

	raw, err := json.Marshal(map[string]any{
		"model":  name,
		"config": path,
		"text": "default model: " + name +
			"\nconfig: " + path +
			"\nSaved to the global catalog: a run without --model opens on it.",
	})
	if err != nil {
		return nil, fmt.Errorf("encoding the default model report: %w", err)
	}

	return raw, nil
}

// effortSavedNote is the line that says what the saved value does: a saved effort
// speaks for the project, a removed key hands the choice back to the model.
func effortSavedNote(effort string) string {
	if effort == "" {
		return "The project key is removed: the catalog value of the model rules again."
	}

	return "Saved to the project config: every request of this project asks for it."
}

// effortLabel is the effort in the words a report shows: an empty effort is the
// endpoint deciding, not a level of zero.
func effortLabel(effort string) string {
	if effort == "" {
		return "endpoint default"
	}

	return effort
}
