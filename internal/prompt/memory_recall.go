package prompt

// MemoryRecall is the built-in rule that makes the model search the project
// memory on its own. It rides the tooling slot next to the fixation rule, so
// no authored slot file removes it, the same way the fixation rule does.
const MemoryRecall = `Project memory search:
- Before the first substantive action on a non-trivial task or question (for
  a task, right after its todo plan), search the project memory with
  memory_search using the topic keywords of the request, in the language the
  records are written in. The system prompt carries the core and, for a small
  memory, all fresh active notes; memory_search reaches a larger memory and
  shows the current stale marks.
- Read a relevant hit with memory_get before acting on it; do not act on a
  title alone. One search per distinct topic: do not repeat the same query in
  one turn, and search again only when the task moves to a new topic.
- Skip the search only for trivial requests: greetings, status checks and pure
  formatting. An empty result is a go-ahead, not a reason to search again with
  the same words. The rule applies when memory_search is in the tool list.`
