package app

import (
	"github.com/kryoz/ksh/internal/tools"
)

// reminderVoices is the whole tail of one run: every voice that speaks it. The
// agent takes one voice, so the notes of the todo list and of the fixation watch
// are fanned out and joined here.
type reminderVoices struct {
	todo     *tools.TodoReminders
	fixation *tools.FixationReminders
}

// ResetCycle starts the prompt's budget from zero for every voice.
func (v *reminderVoices) ResetCycle() {
	v.todo.ResetCycle()
	v.fixation.ResetCycle()
}

// Observe hands one finished tool result to every voice.
func (v *reminderVoices) Observe(name string, mutated bool, path string) {
	v.todo.Observe(name, mutated, path)
	v.fixation.Observe(name, mutated, path)
}

// MidRun is the standing tail: both notes ride when both are due, the list ahead
// of the record.
func (v *reminderVoices) MidRun() string {
	return joinNotes(v.todo.MidRun(), v.fixation.MidRun())
}

// Completion continues a run that stopped early. One note per request: an open
// todo list is the nearer debt than an unfixed change, and a run called back
// twice for one answer pays for two.
func (v *reminderVoices) Completion(final string) string {
	if note := v.todo.Completion(final); note != "" {
		return note
	}

	return v.fixation.Completion(final)
}

// projectRoot is the current project root seen by the fixation voice: the voice
// checks paths while a run is in flight, so a project switch has to move the root
// with the agent.
type projectRoot struct {
	app *App
}

// path returns the root of the project the app is on, "" while none is open.
func (h *projectRoot) path() string {
	if h.app == nil {
		return ""
	}
	proj := h.app.current()
	if proj == nil {
		return ""
	}

	return proj.root
}
