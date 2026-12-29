package prompt

// Fixation is the built-in rule that fixes a significant change in the project
// record: AGENTS.md carries the rule the change introduces, the project memory
// carries the knowledge behind it.
//
// It rides the tooling slot, ahead of the anchor protocol, because it is the one
// place of the system prompt that no authored file replaces: a rule in
// APPEND_SYSTEM.md is gone the moment a project writes its own copy of that
// file, which is exactly the project that needs the rule.
const Fixation = `Fixation:
- A change is significant when the next reader has to respect something it
  introduces: a new boundary (package, dependency, contract, wire format,
  schema, migration, build entry point) or a constraint (which field
  addresses what, which path is allowed where, what a value means). Being
  optional or additive does not make it insignificant.
- When your work makes one, fix it in the same turn you made it: write the rule
  the change introduces into AGENTS.md, in that file's own style - rules, not
  history - and offer the durable knowledge to the project memory with
  memory_propose. Documentation in docs/ is not a record: it addresses
  humans, not the agent.
- The prompt reads AGENTS.md and the memory once per session: what you write now
  lands in the next conversation, not in this one. Do not go looking for your own
  edit in the text above.
- Nothing significant changed: fixate nothing. A change that only follows the rules
  already written down in AGENTS.md or the memory needs no record.`
