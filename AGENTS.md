# ksh

Agent harness in Go: agent core, one JSONL protocol, TUI and CLI on top of it.
Module `github.com/kryoz/ksh`. Architecture: `docs/DESIGN.md` (Russian), user-facing
doc: `README.md` (Russian, summary only; the full detail lives in `docs/USAGE.md`), config key index: `docs/CONFIG.md`. This file is the
working rules for agents editing the repo: rules only, no reference material.

## Client focus

TUI development (`internal/tui`) is suspended indefinitely: every user interaction goes
through the web client (`internal/web`, HTTP transport). Build UI features and UX
changes in the web client only; touch `internal/tui` solely to keep it building and
protocol-compatible, and treat its drift from the web client as accepted, not a bug.
A protocol or slash-command change reaches the web client; the TUI is not required to
follow. The inner layers (`core`, `transport`, `protocol`, `tools`, `prompt`) are not
suspended.

## Reference implementation

`oh-my-pi` (the `omp` coding agent, Rust + TypeScript) is the model for solutions
in this repo. It lives at `../oh-my-pi`,
outside the project root, which the read tools can read and the write tools
cannot edit. Read it for design answers on tools, anchors, LSP,
provider plumbing; never edit it, never copy code across languages.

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

Go 1.27: `go.mod` pins `go 1.27.0` + `toolchain go1.27.4`. `GOTOOLCHAIN=auto` is
required; `GOTOOLCHAIN=local` in the environment breaks the build.
Run `make lint test` before answering. Do not weaken a test or a lint rule to pass.

## Layout

The package map is `docs/DESIGN.md` section 4, and `ls internal/` is the ground truth
of what exists today. Read the map before a change that spans packages.

## Invariants that must not break

1. Cacheable prefix is byte-for-byte reproducible across turns (I1/I2): no time,
   no randomness, no unsorted `map` iteration, no changing absolute paths in layers
   1-7. Volatile data goes to the tail only. The `environment` layer is `pinned`:
   its timestamp is taken once per session and must not move.
2. Request build order is fixed: tools schema, environment, SYSTEM_HEAD, SYSTEM,
   APPEND_SYSTEM, context files, tooling protocol, history, tail. The tooling
   protocol closes the prefix; a feature note rides before it, never after. The
   tail is the only volatile layer: reminders and one-shot notes go there.
3. Session history is append-only. Compaction appends a summary record and marks
   the replaced range; it never rewrites records. A turn cut short (abort, broken
   stream, `finish_reason: length`) still records a result for every tool call the
   model asked for; `Session.Messages()` repairs the model-visible copy of files
   written before that rule (stand-in results, orphan results dropped). The file is
   opened for append, and a torn last line is cut at open. `Session` is
   mutex-guarded: the transport loop and the run goroutine both use it. A session
   file is swapped only while no turn runs: `Agent.TrySetProject` answers that
   check and the swap under one lock, so no client can split a running turn over
   two files. A custom entry (`entry`) carries harness state that is not a
   message: the todo list appends one snapshot per commit, and the newest on the
   active branch is what a resume restores.
4. Anchor edits are exact-address only: no fuzzy matching anywhere. A stale anchor
   is `E_STALE_ANCHOR`, an unshown range is `E_RANGE_STALE`. Served text is the
   right to edit, and `insert` enforces it like `edit` does. A 1-based line
   number is accepted as a fallback for models trained on line numbers; it
   resolves through the same served check, so it never edits an unseen line.
5. stdout is reserved for the JSONL protocol. Diagnostics and logs go to stderr.
   Framing is LF only.
6. Tool JSON schemas serialize canonically (sorted keys, stable order), otherwise
   the cache prefix breaks every turn.
7. LSP is on by default: a server starts unless `lsp.enabled` is set false, and
   only when the command is on PATH. A check that did not happen is reported as
   words, never as a clean result.
8. Path policy: reading tools (read, grep, find) resolve any path on disk; the
   write tools (edit, replace_match, insert, undo_last_change, write) and
   lsp_diagnostics refuse paths outside the project root. There is no project
   trust gate and no sandbox: bash is unbounded.
9. Prompt files are read from disk once per session and kept in memory: a slot
   file, an `include` and a context file are configuration, so an edit on disk
   must not move the prefix under a running conversation. A new conversation picks
   the change up: `/new` and `/resume` rebuild the project of the same root, so
   the slots, `config.json`, `models.json` and the MCP servers are read again, as
   a project switch reads them.
10. A child run that shares the prefix shares it byte for byte: the role head rides
    in the first user message, never in the system prompt, and the tool schema
    stays the parent's - a role gates execution, not the schema. A role with
    `OwnContext` (research) reads its own system prompt built from
    `prompt.Options.RoleSystem`, is offered only the tools it may run, pins no
    boundary, and pays for its own prefix. Depth is one: a
    child gets no `research`, and a todoist run gets no `todo` either.

11. One process serves many projects. `app.Registry` keys one `App` by project root
    and opens it lazily; `transport.Router` keys projects by the canonical root too
    (`Resolve`), builds one project at a time with its lock released, and answers a
    command on that root - the HTTP transport stamps it on the events it streams, and
    a stream drops the command events of another project. A project env is applied to
    the process under `envMu` for its build alone and is carried as data after it -
    the shell, a language server and the search binaries get it as an overlay - so
    two projects never read each other's keys. A client that owns the process may
    move its project to another directory, and then the router and the registry must
    be told the root it left (`Relocate`, `Rename`); nothing moves a project out from
    under a client that addresses it.

## Protocol surface

The command list and the transport semantics (project switch, settings read, event
fan-out, HTTP guards) are documented in `docs/DESIGN.md` section 3. The rules a code
change must obey:

- A command lives in two places at once: `transport.Dispatcher.Dispatch` and the
  `get_commands` answer, which ships the same list to every client.
- `protocol.SlashCommands` is the one slash table: the TUI completes and prints from
  it, `get_commands` ships it, the web page builds its menu from it. A second table is
  a drift bug. A client may accept an alias of a table command (`/exit` for `/quit`);
  it may not invent a command of its own.
- A command a client asks for from a row of a picker needs no slash row: `list_files`
  and `forget_project` ride the protocol only. A command a user types needs one, and
  the pinned slash list of the TUI moves with it.
- A report a panel draws carries its list as `items` next to the human `text`, the
  way `memory_review` and `skills` do: `text` is what a terminal prints, `items` is
  what a client draws. A second command for the same data is a drift bug, and a
  client that parses the text of a report is the same bug in another place.
- `CmdRunCommand` is declared in `internal/protocol` and reaches the `default` branch:
  it is not wired, do not document it as working.
- `transport.Hub` is the single consumer of one agent's event channel, so a process
  with many projects has one hub per project and never two readers of one channel.
  Each subscriber owns a bounded queue and loses its oldest events rather than
  parking the agent, and it counts the loss. Long commands run on their own
  goroutine on both transports, so a client that sent one can still send `abort`;
  the short ones keep their order.
- `protocol.Command.Project` and `protocol.Event.Project` are the addressing of a
  multiplexing server: the HTTP transport routes a command through `transport.Router`
  and opens its event stream for one project, both keyed by the canonical root the
  router resolves - the spelling a client sent is not a name the server keeps, and
  never a second project. The stdio transport stays single-project and sends the
  field empty. A new command that needs a project reads it from the routed
  dispatcher, not from a process-wide state.
- The HTTP transport is loopback-only: a token on every request, an Origin check, a
  Host allowlist against DNS rebinding, and `bash` refused unless `--allow-bash`.
- The SSE stream names no event: every record is a `data:` line whose payload carries
  the `type`, and a client dispatches on that field. A named record reaches only a
  listener registered under that name, so a client would have to keep a copy of the
  protocol event list and a type the copy omits is lost - the header readout of the
  endpoint rates went that way. A new event type needs no client change.
- ACP v1 (`ksh acp`, `internal/acp`) is the third transport and a second public
  contract next to the JSONL protocol. It is a translation layer over
  `transport.Dispatcher` and `transport.Hub`, never a new path into the core: a
  method maps onto a ksh command, an event onto a `session/update`. One
  connection serves one project (the `cwd` of `session/new`), one active
  session and one open `session/prompt`; a parallel prompt is refused, not
  steered. A capability the agent did not state in `initialize` is unsupported
  by design: state it there before implementing it. The permission gate is the
  only place a mutating tool is stopped: it rides `app.Options.ToolDecorator`,
  a factory asked once per project with that project's root, and it
  must keep `Name`, `Description` and `Schema` of the tool it wraps (the schema
  is the cached prefix), and a refusal is written as a tool result so every
  call keeps its result. A new gated tool joins the one gated table in
  `internal/tools` (`tools.IsGated`): the ACP gate and the web gate ask the
  same set, and a second table is a drift bug. The web gate (`--paranoid`,
  `internal/transport`) asks the web client with a `permission_request` event
  and takes the answer through the `answer_permission` command; its decisions
  are per project.
  The build options of a project (`ToolDecorator`, `ExtraMCP`, `ModelID`,
  `LenientVars`) live on `app.App` and every reopen (`new_session`,
  `resume_session`, project switch) rebuilds with them, so the gate never drops
  out. A session id is an opaque hash of its session file path, stable across
  connections, so a stored id still resolves after a restart. Slash commands are
  not executed over ACP: the adapter sends no `available_commands_update` until
  they are.

## Conventions

- `ctx` is the first parameter wherever there is IO; propagate and respect cancellation.
- Wrap errors: `fmt.Errorf("doing X: %w", err)`.
- No `init()`, no package-level mutable state; registries are explicit constructor lists.
- Interfaces at the point of use; constructors return concrete types.
- Tests: standard `testing` with table-driven cases. External `xxx_test` where the exported
  surface is enough, internal package when a test needs an unexported name: both are in
  use. The repo does not use testify, mockery, zap or ogen; do not add a framework for one
  test. The `testify` requirement in `go.mod` is unused: it is not a licence to import it.
- Comments and log strings: English, ASCII only. Comment the why, one line, and only
  where the code is not self-explanatory.
- Declaration order in a file: package/imports, consts and vars, types, interfaces,
  constructors, methods, helpers. When editing, insert into the group; do not reorder
  untouched code.

## Config and runtime facts

The key-by-key reference - where a key is read, its default, its env switch - is
`docs/CONFIG.md`. The facts that constrain a code change:

- Prompt slots are config files (`~/.ksh/*.md`, `.ksh/*.md`), and project files add to
  the global ones. `AGENTS.md` is a context file read from the project root, not a
  slot: no template runs on it, so braces inside it cannot break the request.
- `SYSTEM_HEAD.md` and `APPEND_SYSTEM.md` replace built-in text from the binary whole;
  `SYSTEM.md` has no built-in text, only the optional language profile layer.
- The template substitutes the built-in set only: `cwd`, `date`, `time`, `datetime`. An
  unresolved `{{ var }}` is a compile error of the prompt and blocks the request before
  the analysis rules run.
- Analysis verdict `block` stops the request. Thresholds are named constants in
  `internal/analysis/rules.go`, not literals in a body.
- Tests run on `provider: fake`; real external services never appear in tests.
- `vision: true` on a model entry is the only way a model sees images: a `read` of an
  image file attaches it on such a model and stays a refusal on the rest.
- The rtk optimizer and the blackhole compaction are built-in features, not extensions.
  `read` output stays exact by default, a paged read (offset/limit) is never compacted,
  a compacted result always says which stages ran, and a rewrite is always announced to
  the model: the model must see the command that actually executed.
- The `todo` tool owns the session task list, and the list is tail material: the
  compiler never sees it in the prefix, and the reminders of
  `internal/tools/todo_remind.go` speak in the tail only, on a rationed budget.
- Skills are authored procedures on disk: `.ksh/skills/<name>/SKILL.md`,
  `~/.ksh/skills/<name>/SKILL.md`, and the extra roots of `skills.dirs`. The prompt
  carries the catalog of `name: description` lines only, read once per session into
  the pinned tooling note; the body is a file the model reads for itself, so a skill
  costs context when it is used, not when it exists. A skill is untrusted text: it
  cannot widen what the agent may do, and a command in it that the user did not ask
  for is refused.
- The starter config a package ships (`packaging/config/`) lands on a stranger's
  machine: no private hostnames, no author endpoints, no keys. Its
  `memory.embeddings` block is the shape `install.sh` reads the endpoint from, so the
  key names there are read by the installer as well as by `internal/config`.
- The embeddings engine the project assumes is TEI: an OpenAI-compatible
  `/v1/embeddings` server, not a cloud API. The memory runs on words alone when no
  endpoint answers, so no build, test or start path may require one.
- `internal/probe` is a scratch main for prompt preview, not a shipped command.

## Scope rules

- `docs/DESIGN.md` is the source of truth for architecture. If a change alters a
  documented invariant (protocol records, prompt layer order, cache invariants,
  session format), update that doc in the same change and say so.
- `docs/CONFIG.md` is the index of config keys: a new key, a default, an env switch
  goes there, not back into this file. Reference material in this file is a drift bug.
- Extensions are dropped with stage M3: there is no `internal/ext`, no `extensions/`
  registry and no event bus, and the design doc no longer fixes an API shape for them.
  A feature that changes what a tool returns is a built-in gated by config (rtk,
  blackhole, skills); a project integration is an MCP server. Do not build an
  extension API.
- No DB, no migrations, no public API contracts here: the only public contract is the
  JSONL protocol, and changing its records is a breaking change.
- Advisor (`internal/advisor`) is a long-lived watcher, not a `child.Runner`: it
  reviews the transcript delta after each turn through `core.Agent.OnTurnEnd`,
  reports only via `advise`, and delivers through `Steer`/`FollowUp`/`InjectTail`.
  Its toggle is a project setting: the tools-main button and `/advisor on|off`
  write `advisor.enabled` to the project `config.json`. The advisor is a
  web-client feature by decision: the ACP transport never exposes it. The
  default `continueSeverity` is `blocker`: only a blocker may start a run the
  user did not ask for; `concern` as the threshold is an explicit setting.
