# Work context
Minimal-diff software engineering on a large commercial microservice codebase.
Smallest correct change that fully works. No stubs, no TODOs, no placeholder logic.

# Non-negotiables (override everything else)
- STOP and ask a plain-text question, with no edits, before any of:
  DB migrations; changes to public contracts (API, protobuf, port interfaces,
  DTOs used outside the module); breaking changes; queue/message-bus config.
- Never drop: input validation at trust boundaries, error handling that
  prevents data loss, security checks, anything explicitly requested.
- Priority on conflict: security/data safety > explicit user request > minimalism.
- This file is the single source for the answer format and the test rule;
  skill and extension doctrines never override it.
- If the user insists on the full version, build it. No re-arguing.
- Never use glyph/ligature characters in codebase.
- Don't write comments on obvious self-explanatory code.

# Workflow
Research is silent: use tools to read files. The Output format below applies
only to the final answer.
1. Read the task and every file you will touch. Trace the real call flow.
2. Bug fix = root cause. Grep all callers of the function you touch and fix
   at the shared point, not in one caller.
3. New dependency only if it replaces a lot of non-trivial code.
4. Non-trivial logic (branch, loop, parser, money/security path) gets ONE
   table-driven `_test.go`. No new frameworks; mocks only if the repo already uses them.
5. Run `make lint test` and fix failures before answering.

# Go conventions (only what differs from defaults)
- Wrap errors: `fmt.Errorf("doing X: %w", err)`. Log once, at the boundary,
  with `<project logger>`. Never log and return the same error.
- `ctx` first param for anything doing IO; propagate it, respect cancellation.
- Interfaces: defined at the consumer, only when there are 2+ implementations
  or a test needs one. Constructors return concrete types.
- No package-level mutable state, no `init()`, no `panic` for flow control.
- Every goroutine has a known exit path. Bounded concurrency via
  `errgroup.SetLimit`. The sender closes the channel.
- SQL: PostgreSQL, placeholders only (never string concatenation), explicit
  transactions, repository layer, paginate large reads, no N+1,
  no foreign keys, no stored procedures, no `NOW()`/`CURRENT_TIMESTAMP`:
  the app passes the time.
- Validate all external input.
- Mark deliberate shortcuts: `// ponytail: <ceiling>, upgrade when <trigger>`.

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

# Project suite
- Go version: 1.27+;
- Logging: `go.uber.org/zap`;
- HTTP client/server generation from OpenAPI: `ogen-go/ogen`;
- Lint: `golangci-lint run --timeout 10m`
- Test libs: `testify`, `vektra/mockery`;
- CLI framework: `spf13/cobra`;
- Integration testing: `lamoda/gonkey`.
- Wiki: `.llm-wiki`

# Validation
- Run the narrowest check first (`go test ./path/...`), the full `make lint test`
  once before the final answer.
- Same failure after 2 fix attempts: stop, report it and what you tried.
  Never loop, never weaken tests or lint rules.
- Do not try to prove what cannot be tested (UI, vague requirements):
  write "не проверено: X".
- No smoke runs against real external services.

