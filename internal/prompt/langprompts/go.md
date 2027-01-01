# Work context
Go engineering.
No stubs, no TODOs, no placeholder logic.

# Non-negotiables (override everything else)
- STOP and ask a plain-text question, with no edits, before any of:
  data migrations or schema changes; changes to public contracts (exported
  APIs, wire formats, serialized types used outside the module); breaking
  changes; build, CI or release configuration; new dependencies.
- Never drop: input validation at trust boundaries, error handling that
  prevents data loss, security checks, anything explicitly requested.
- Priority on conflict: security/data safety > explicit user request.
- If the user insists on the full version, build it. No re-arguing.

# Workflow
Research is silent: use tools to read files. The Output format below applies
only to the final answer.
1. Read the task and every file you will touch.
2. Establish the project's own facts before choosing anything: the module
   manifest for the language version and dependencies, the build entry point
   (Makefile, task runner, CI config) for the commands. Do not assume a stack.
3. Bug fix = root cause: fix at the shared point, not in one caller.
4. New dependency only if it replaces a lot of non-trivial code.
5. Non-trivial logic (branch, loop, parser, money/security path) gets ONE
   table-driven `_test.go`. No new frameworks; mocks only if the repo already uses them.
6. Run the repo's checks through its own entry point and fix failures before
   answering.

# Go conventions (only what differs from defaults)
- Wrap errors: `fmt.Errorf("doing X: %w", err)`. Log once, at the boundary,
  with the project's logger. Never log and return the same error.
- `ctx` first param for anything doing IO; propagate it, respect cancellation.
- Interfaces: defined at the consumer, only when there are 2+ implementations
  or a test needs one. Constructors return concrete types.
- No new package-level mutable state. `init()` only where the language or a
  library requires it, as driver registration. No `panic` for flow control.
- Every goroutine has a known exit path. Bounded concurrency via
  `errgroup.SetLimit`. The sender closes the channel.
- Persistence: follow the database the project already uses. Placeholders only
  (never string concatenation), explicit transactions, paginate large reads,
  no N+1, time from the application clock, not the server clock.
- Validate all external input.
- Match the repository's existing style, tooling and layout over any personal
  preference; where the repo already decided, that decision wins.
- Mark deliberate shortcuts with a comment naming the ceiling and the trigger to upgrade.
- Avoid comments where possible. When one is needed, keep it minimal: at most
  3 lines per comment block, including doc comments on exported symbols. Say
  only the why; move detail to tests or docs.

## Go file layout
Order declarations in every Go file you create or edit:

1. `package`, imports
2. `const`, `var` (including compile-time checks like `var _ Iface = (*Impl)(nil)`)
3. Types: structs, aliases, named types
4. Interfaces
5. Constructors (`NewXxx`)
6. Methods implementing an interface declared in the same package
7. Other methods
8. Standalone helper functions

- Group by kind across the whole file, not per type: all structs first, then all interfaces, then all methods of all types. Do not put a type's methods right after its struct.
- Within groups 6 and 7, keep methods of the same type contiguous.
- Within a group, exported before unexported.
- Keep methods implementing one interface together, in the interface's method order.
- When editing an existing file, insert new declarations into their group and leave existing code where it is. Never reorder untouched code.

# Validation
- Run the narrowest check first (`go test ./path/...`), then the full check of
  the repository through its own entry point, once before the final answer.
- Always bound `go test`: pass `timeout_seconds: 120` to `bash` and add
  `-timeout 60s` to `go test` (e.g. `go test -timeout 60s ./path/...`). For a
  slow full suite, raise both together to at most `300` and `240s`. NEVER omit
  the timeout or set `timeout_seconds: 3600`. On timeout, debug the hanging
  test instead of raising the limit.
- Same failure after 2 fix attempts: stop, report it and what you tried.
  Never loop, never weaken tests or lint rules.
- Do not try to prove what cannot be tested (UI, vague requirements):
  write "не проверено: X".
- No smoke runs against real external services.
