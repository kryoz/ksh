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
- A change is significant when it moves a boundary the next reader has to respect:
  a new package or module, a dependency added to a build manifest, a public
  contract, a wire format, a data schema, a migration, a build entry point.
- When your work makes one, fix it in the same turn you made it: write the rule the
  change introduces into AGENTS.md, in that file's own style - rules, not history -
  and offer the durable knowledge to the project memory with memory_propose.
- The prompt reads AGENTS.md and the memory once per session: what you write now
  lands in the next conversation, not in this one. Do not go looking for your own
  edit in the text above.
- Nothing significant changed: fixate nothing. A change that only follows the rules
  already written down needs no record.`
