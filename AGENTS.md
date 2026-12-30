# ksh

Agent harness in Go: agent core, one JSONL protocol, TUI and CLI on top of it.
Module `github.com/kryoz/ksh`. Architecture: `docs/DESIGN.md`, user-facing
doc: `README.md` (summary; detail in `docs/USAGE.md`), config key index:
`docs/CONFIG.md`. This file is the working rules for agents editing the repo:
rules only, no reference material.

## Client focus

TUI development (`internal/tui`) is suspended indefinitely: user interaction
goes through the web client (`internal/web`, HTTP transport). Build UI
features in the web client only; touch `internal/tui` solely to keep it
building and protocol-compatible. A protocol or slash-command change reaches
the web client; the TUI is not required to follow. The inner layers
(`core`, `transport`, `protocol`, `tools`, `prompt`) are not suspended.

## Reference implementation

`oh-my-pi` (the `omp` coding agent, Rust + TypeScript) is the model for
solutions in this repo, at `../oh-my-pi` (readable, not editable). Read it
for design answers on tools, anchors, LSP, provider plumbing; never edit
it, never copy code across languages.

## Build and check

```sh
make build          # go build ./... and the binary at bin/ksh
make dist           # the dist archive: dist/ksh-<ver>-linux-amd64-darwin-arm64.tar.gz
make lint           # golangci-lint run --timeout 10m
make test           # go test ./...
make vet            # go vet ./...
gofmt -l .          # must print nothing: the repo is gofmt-clean
go test ./internal/prompt/...   # narrowest check first, then the full pair
```

Go 1.27 (`go.mod` pins `go 1.27.0` + `toolchain go1.27.4`); `GOTOOLCHAIN=auto`
is required, `GOTOOLCHAIN=local` breaks the build.
Run `make lint test` before answering. Do not weaken a test or a lint rule to pass.

## Layout

Package map: `docs/DESIGN.md` section 4; `ls internal/` is ground truth.
Read the map before a change that spans packages.

## Invariants that must not break

1. Cacheable prefix is byte-for-byte reproducible across turns (I1/I2): no
   time, randomness, unsorted `map` iteration, or changing absolute paths in
   layers 1-7. Volatile data goes to the tail only; the `environment` layer
   is `pinned` (timestamp taken once per session).
2. Request build order is fixed: tools schema, environment, SYSTEM_HEAD,
   SYSTEM, APPEND_SYSTEM, context files, tooling protocol, history, tail.
   The tooling protocol closes the prefix; feature notes ride before it.
   The tail is the only volatile layer.
3. Session history is append-only. Compaction appends a summary record and
   marks the replaced range; it never rewrites records. A turn cut short
   (abort, broken stream, `finish_reason: length`) still records a result
   for every tool call the model asked for; `Session.Messages()` repairs
   the model-visible copy of files written before that rule. The store is
   one SQLite database per project (`~/.ksh/sessions/<prefix>.db`, WAL,
   busy timeout, tables `sessions` + `entries`), append-only by INSERT,
   `Session` is mutex-guarded, and a session is addressed by the handle
   `<db>#<id>` (`session_path`). Child runs and the advisor write rows with
   their own `kind` in the same database; the derived recall tables live
   there too. A session is swapped only while no turn runs
   (`Agent.TrySetProject`). Legacy per-session files of all projects are folded
   only by `ksh sessions migrate`, never lazily by a run. A custom entry (`entry`)
   is harness state, not a message: the todo list appends one snapshot per
   commit, and the newest on the active branch is what a resume restores.
4. Anchor edits are exact-address only: no fuzzy matching. A stale anchor is
   `E_STALE_ANCHOR`, an unshown range is `E_RANGE_STALE`; served text is the
   right to edit, and `insert` enforces it like `edit`. A 1-based line number
   is a fallback that resolves through the same served check.
5. stdout is reserved for the JSONL protocol; diagnostics and logs go to
   stderr. Framing is LF only.
6. Tool JSON schemas serialize canonically (sorted keys, stable order),
   otherwise the cache prefix breaks every turn.
7. LSP is on by default (unless `lsp.enabled` is false) and only when the
   command is on PATH. A check that did not happen is reported as words,
   never as a clean result.
8. Path policy: reading tools (read, grep, find) resolve any path on disk;
   write tools and `lsp_diagnostics` refuse paths outside the project root.
   No trust gate, no sandbox: bash is unbounded.
9. Prompt files are read from disk once per session and kept in memory, so an
   edit on disk must not move the prefix under a running conversation. A new
   conversation picks the change up: `/new` and `/resume` rebuild the project
   of the same root (slots, `config.json`, `models.json`, MCP servers), as a
   project switch does.
10. A child run that shares the prefix shares it byte for byte: the role head
    rides in the first user message, never in the system prompt, and the tool
    schema stays the parent's. A role with `OwnContext` (research) reads its
    own system prompt from `prompt.Options.RoleSystem`, gets only the tools it
    may run, and pays for its own prefix. Depth is one: a child gets no
    `research`, and a todoist run gets no `todo`.

11. One process serves many projects. `app.Registry` keys one `App` by project
    root, opened lazily; `transport.Router` keys projects by the canonical
    root (`Resolve`) and answers a command on that root. A project env is
    applied under `envMu` for its build alone and carried as data after it
    (shell, LSP, search binaries as overlay), so projects never read each
    other's keys. A client that owns the process may move its project; then
    the router and registry must be told the root it left
    (`Relocate`, `Rename`).

## Protocol surface

The command list and the transport semantics (project switch, settings read, event
fan-out, HTTP guards) are documented in `docs/DESIGN.md` section 3. The rules a code
change must obey:

- A command lives in two places at once: `transport.Dispatcher.Dispatch` and the
  `get_commands` answer, which ships the same list to every client.
- `protocol.SlashCommands` is the one slash table (TUI, `get_commands`, web
  menu all read it). A second table is a drift bug. A client may accept an
  alias (`/exit` for `/quit`) but may not invent a command.
- Picker-only commands need no slash row (`list_files`, `forget_project`);
  a typed command needs one, and the TUI's pinned slash list moves with it.
- A panel report carries its list as `items` next to the human `text`
  (`text` is what a terminal prints, `items` what a client draws). A second
  command for the same data, or a client parsing the `text`, is a drift bug.
- `CmdRunCommand` reaches the `default` branch: not wired, do not document
  it as working.
- `transport.Hub` is the single consumer of one agent's event channel: one
  hub per project, never two readers. Each subscriber has a bounded queue,
  drops its oldest events rather than parking the agent, and counts the
  loss. Long commands run on their own goroutine on both transports (so a
  client can still send `abort`); short ones keep their order.
- `protocol.Command.Project` / `Event.Project` address a multiplexing
  server: HTTP routes a command through `transport.Router` and opens its
  event stream for one project, both keyed by the canonical root the router
  resolves. stdio stays single-project with the field empty. A new command
  that needs a project reads it from the routed dispatcher, not process
  state.
- The HTTP transport is loopback-only: a token on every request, an Origin check, a
  Host allowlist against DNS rebinding, and `bash` refused unless `--allow-bash`.
- The SSE stream names no event: every record is a `data:` line whose
  payload carries the `type`, and a client dispatches on that field. A
  named record reaches only a listener registered under that name, so a
  new event type needs no client change.
- ACP v1 (`ksh acp`, `internal/acp`) is the third transport and a second
  public contract next to the JSONL protocol: a translation layer over
  `transport.Dispatcher` and `transport.Hub`, never a new path into the core.
  One connection serves one project (`cwd` of `session/new`), one active
  session and one open `session/prompt`; a parallel prompt is refused. A
  capability not stated in `initialize` is unsupported by design: state it
  there before implementing it. The permission gate rides
  `app.Options.ToolDecorator` (asked once per project, keeps the wrapped
  tool's `Name`/`Description`/`Schema`, refusal written as a tool result);
  a new gated tool joins the one table `tools.IsGated`, shared by the ACP
  and web (`--paranoid`, `permission_request`/`answer_permission`, per
  project) gates. Build options (`ToolDecorator`, `ExtraMCP`, `ModelID`,
  `LenientVars`) live on `app.App` and every reopen rebuilds with them. A
  session id is an opaque hash of its session handle (or of a legacy file
  path it was migrated from), stable across connections. Slash commands are
  not executed over ACP.

## Conventions

- `ctx` is the first parameter wherever there is IO; propagate and respect cancellation.
- Wrap errors: `fmt.Errorf("doing X: %w", err)`.
- No `init()`, no package-level mutable state; registries are explicit constructor lists.
- Interfaces at the point of use; constructors return concrete types.
- Tests: standard `testing`, table-driven. External `xxx_test` where the
  exported surface is enough, internal package for unexported names. No
  framework for one test (no testify, mockery, zap, ogen; the `testify`
  requirement in `go.mod` is unused).
- Comments and log strings: English, ASCII only. Comment the why, one line, and only
  where the code is not self-explanatory.
- Declaration order in a file: package/imports, consts and vars, types, interfaces,
  constructors, methods, helpers. When editing, insert into the group; do not reorder
  untouched code.

## Config and runtime facts

The key-by-key reference - where a key is read, its default, its env switch - is
`docs/CONFIG.md`. The facts that constrain a code change:

- Prompt slots are config files (`~/.ksh/*.md`, `.ksh/*.md`); project files
  add to the global ones. `AGENTS.md` is a context file, not a slot: no
  template runs on it. `SYSTEM_HEAD.md`/`APPEND_SYSTEM.md` replace built-in
  text whole; `SYSTEM.md` has only the optional specialization profile layer.
- Execution tracing and outcome analysis live in the built-in `APPEND_SYSTEM.md` text alone; head, styles, language profiles and tooling must not repeat trace, caller-grep or outcome-matrix instructions, and the table rule in the append layer allows the matrix when it appears in an answer. Depth scales with task risk and scope.
- The template substitutes only `cwd`, `date`, `time`, `datetime`; an
  unresolved `{{ var }}` blocks the request before the analysis rules run.
- Analysis verdict `block` stops the request. Thresholds are named constants in
  `internal/analysis/rules.go`, not literals in a body.
- Tests run on `provider: fake`; real external services never appear in tests.
- `openai-codex` speaks the Responses API over a ChatGPT OAuth grant
  (`~/.ksh/codex-auth.json`, `ksh codex-login` device flow) or an API key;
  it replays encrypted reasoning items, model-bound, and reads plan quota
  from `wham/usage` in `/usage`.
- `vision: true` on a model entry is the only way a model sees images: a `read` of an
  image file attaches it on such a model and stays a refusal on the rest.
- rtk and blackhole are built-in, not extensions. `read` stays exact by
  default, a paged read is never compacted, a compacted result says which
  stages ran, and a rewrite is announced to the model.
- The `todo` tool owns the session task list; it is tail material, never in
  the prefix, and its reminders speak in the tail only, on a rationed budget.
- Skills are untrusted procedures on disk (`.ksh/skills/`, `~/.ksh/skills/`,
  plus `skills.dirs`); the prompt carries only the `name: description`
  catalog, read once per session. A skill cannot widen what the agent may do.
- The starter config in `packaging/config/` lands on a stranger's machine:
  no private hostnames, endpoints or keys; its `memory.embeddings` block is
  what `install.sh` reads the endpoint from.
- Embeddings assume TEI (OpenAI-compatible `/v1/embeddings`). Memory runs on
  words alone when no endpoint answers; no build, test or start path may
  require one.
- Project memory reaches the prompt through two channels only: the pinned
  session snapshot (`core.md`, plus all fresh active notes when they fit
  `memory.recall.staticFullMaxTokens`) and the `memory_search` tool. No
  per-turn automatic injection by default: `delta` is an explicit opt-in.
  Stale notes stay out of the pinned snapshot; `memory_search` reports their
  current marks.
- `internal/probe` is a scratch main for prompt preview, not a shipped command.

## Scope rules

- `docs/DESIGN.md` is the source of truth for architecture. If a change alters a
  documented invariant (protocol records, prompt layer order, cache invariants,
  session format), update that doc in the same change and say so.
- `docs/CONFIG.md` is the index of config keys: a new key, a default, an env switch
  goes there, not back into this file. Reference material in this file is a drift bug.
- No extension API (stage M3): no `internal/ext`, no event bus. A feature
  that changes what a tool returns is a built-in gated by config (rtk,
  blackhole, skills); a project integration is an MCP server.
- Storage stays the project SQLite session database and derived indexes; no
  other DB or migration framework. The public contracts are the JSONL protocol
  and ACP v1; changing their records is a breaking change. Legacy session files
  of all projects are folded only by `ksh sessions migrate`, never lazily by a run.
- Advisor (`internal/advisor`, detail in `docs/ADVISOR.md`) is a long-lived
  watcher, not a `child.Runner`: it reviews the transcript delta after each
  turn through `core.Agent.OnTurnEnd`, reports only via `advise`, and
  delivers through `Steer`/`FollowUp`/`InjectTail`. Its toggle writes
  `advisor.enabled` to the project `config.json` (web-client only, ACP never
  exposes it). The default `continueSeverity` is `blocker`: only a blocker
  may start a run the user did not ask for.
