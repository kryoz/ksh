package child

import (
	"strings"

	"github.com/kryoz/ksh/internal/prompt"
)

// Role is one persona a child run can take: the head text it is given, the
// tools it may execute, and the words a refusal and the tooling layer use.
// A role that shares the parent's prefix keeps its head out of the system
// prompt: the head rides in the first user message, so the shared prefix holds.
// A role that owns its context puts the head in the system prompt of its run and
// pays for that prompt itself.
type Role struct {
	// Name labels results and names the transcript directory: research,
	// todoist.
	Name string
	// Head resolves the role text for the run.
	Head func(globalDir, projectDir string) (string, error)
	// OwnContext says the run reads its own system prompt instead of the
	// parent's: the role text is the prompt, the tool schema is the role's own,
	// and there is no shared boundary to pin.
	OwnContext bool
	// Allows reports whether a tool of the parent registry executes here.
	Allows func(name string) bool
	// Refusal is what a tool outside Allows answers, for a role that keeps the
	// parent's schema whole.
	Refusal func(name string) string
	// Note is the tooling-layer guidance, shipped while the role is enabled.
	Note string
	// Door names the entry point the parent calls: the tool or the op the role
	// rides, so the declaration of the agents reaches the callable surface.
	Door string
}

// ResearchRole is the investigation role: read-only tools, one report, its own
// compact prompt instead of the parent's context.
func ResearchRole() Role {
	return Role{
		Name:       "research",
		Head:       prompt.ResearchRole,
		OwnContext: true,
		Allows:     researchAllows,
		Note: "research: the research tool runs one child agent on its own compact prompt, " +
			"on an empty history, with read-only tools. Use it for a question that needs many reads " +
			"and no edits: the child returns one report, and its transcript stays out of this session. " +
			"Depth is one: the child has no research tool.",
		Door: "the research tool (read-only investigation, one report)",
	}
}

// TodoistRole is the work role: one task of the parent's todo list per run,
// the parent's tools except the list itself and the nested delegation.
func TodoistRole() Role {
	return Role{
		Name:    "todoist",
		Head:    prompt.TodoistRole,
		Allows:  todoistAllows,
		Refusal: todoistRefusal,
		Note: "todoist: the todo tool gains the run op. todo run starts one task on a child agent " +
			"that shares this session's prompt prefix, on an empty history, with the parent's tools " +
			"except the list and research. The child returns one report (CHANGES, CHECKS, GAPS); " +
			"review it, then mark the task done or keep iterating. Depth is one: the child has no " +
			"run and no research.",
		Door: "the run op of the todo tool (one task of the list, the parent's tools)",
	}
}

// researchAllows is the read-only set of the investigation role.
func researchAllows(name string) bool {
	switch name {
	case "read", "grep", "find", "lsp_diagnostics", "web_fetch", "web_search", "memory_search", "memory_get":
		return true
	}

	return false
}

// todoistAllows is the work set: everything but the state the parent owns.
func todoistAllows(name string) bool {
	switch name {
	case "todo", "research", "task":
		return false
	}

	return true
}

// todoistRefusal answers a tool the work role cannot run.
func todoistRefusal(name string) string {
	switch name {
	case "todo":
		return "[E_PARENT_STATE] the todo list belongs to the parent session: " +
			"state your progress in the final report instead of touching the list."
	case "research":
		return "[E_READONLY] todoist runs are one level deep: this run has no research tool."
	case "task":
		return "[E_PARENT_STATE] task status belongs to the task manager: only the task run's main agent may call it."
	}

	return "[E_READONLY] this tool does not execute in a todoist run."
}

// GuidanceHeader declares the delegated agents to the parent model and names
// the door of every enabled role: a declaration that does not name the tool
// the parent calls is a policy the model cannot act on. It rides the tooling
// layer only while at least one role is enabled, so a plain run pays nothing
// for agents it does not have.
func GuidanceHeader(roles ...Role) string {
	doorText := doors(roles)
	if doorText == "" {
		return ""
	}

	return "Delegated agents: this harness runs child agents on an empty history, one task each. " +
		"A role that shares this session's prompt prefix reuses its text; a role that owns its " +
		"context pays for its own, smaller prompt. The doors are " + doorText + ". " +
		"Depth is one: a child starts no child. Delegate the work whose reading you do not need to " +
		"keep in this context, and read a child report as its claim, not as verified work."
}

// doors names the entry points of the given roles in the order they were
// enabled, skipping a role that declares no door.
func doors(roles []Role) string {
	names := make([]string, 0, len(roles))
	for _, role := range roles {
		if role.Door != "" {
			names = append(names, role.Door)
		}
	}

	return strings.Join(names, " and ")
}
