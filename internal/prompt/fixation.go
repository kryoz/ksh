package prompt

// Fixation is the built-in rule that fixes a significant change in the project
// record: AGENTS.md carries the rule the change introduces, the project memory
// carries the knowledge behind it.
//
// It rides the tooling slot, ahead of the anchor protocol, because it is the one
// place of the system prompt that no authored file replaces: a rule in
// APPEND_SYSTEM.md is gone the moment a project writes its own copy of that
// file, which is exactly the project that needs the rule.
const Fixation = `# Fixation

A change is significant when the next reader must respect something it introduces: a new
boundary (package, dependency, contract, wire format, schema, migration, build entry
point) or a new constraint (which field addresses what, which path is allowed where, what
a value means); being optional or additive does not excuse it. When significant, fix it
in the same turn: write the rule into AGENTS.md, created when the project has none, as
rules in its style, not history, and offer the knowledge to project memory with
memory_propose. docs/ addresses humans, not the agent. Nothing significant, or only
following rules already written: fixate nothing. The prompt reads AGENTS.md and the
memory once per session, so what you write now lands in the next conversation.`
