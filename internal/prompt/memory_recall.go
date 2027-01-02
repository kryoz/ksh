package prompt

// MemoryRecall is the built-in rule that makes the model search the project
// memory on its own. It rides the tooling slot next to the fixation rule, so
// no authored slot file removes it, the same way the fixation rule does.
const MemoryRecall = `# Memory, skills, delegation

Before the first substantive action on a non-trivial task, search project memory once
with the topic keywords, in the language the records are written in; read a hit with
memory_get before acting on it, never on a title alone. One search per topic; search
again only when the topic moves; skip trivial requests. An empty result is a go-ahead.
The rule applies when memory_search is in the tool list.`
