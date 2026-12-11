# ksh

Agent harness in Go: agent core, one JSONL protocol, TUI and CLI on top of it.
Module `github.com/kryoz/ksh`. Design doc: `docs/DESIGN.md` (Russian), user-facing
doc: `README.md` (Russian). This file is the working rules for agents editing the repo.

## Reference implementation

`oh-my-pi` (the `omp` coding agent, Rust + TypeScript) is the model for solutions
in this repo. It lives at `../oh-my-pi`,
outside the project root, which the read tools can read and the write tools
cannot edit. Read it for design answers on tools, anchors, LSP,
provider plumbing; never edit it, never copy code across languages.

## Build and check

```sh
make build          # go build ./...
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

```
internal/protocol    records + JSONL codec, id correlation
internal/core        agent loop, steer/follow_up queues, cancellation
internal/session     append-only JSONL tree, branches, compaction, custom entries
internal/prompt      slots, layers, {{ var }} template, cache plan
internal/langdetect  primary project language, counted by source bytes
internal/analysis    rules K001-K012 + K014, report, verdict
internal/provider    OpenAI-compatible SSE (qwen/openai/responses/llama.cpp/vllm/ollama/strata/gufo),
                     fake; vision flag per model
internal/tools       read, grep, find, replace, replace_match, insert, undo_last_change, write, bash, lsp_diagnostics, web_search, web_fetch, research, todo, recall
internal/anchor      line anchors: xxh32, allocation, served registry, edits
internal/lsp         LSP over stdio, server pool, diagnostics window
internal/web         SearXNG search + page fetch with private-address guard
internal/child       child runs, one task each: research on its own context, todoist on the parent prefix
internal/rtk         command rewriting via `rtk rewrite`, output compaction pipeline, savings metrics
internal/blackhole   deterministic session compaction + recall over the raw history
internal/transport   command dispatcher, stdio server, event fan-out hub
internal/httpsrv     SSE event stream + POST command, embedded web page
internal/files       project file index for @ completion, shared by TUI and web
internal/config      ~/.ksh and .ksh, models.json, lsp, web, rtk, blackhole, research, todoist, editor
internal/app         wiring of all parts
internal/tui         bubbletea client
cmd/ksh              CLI: tui | serve | print | analyze | models
```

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
   file is swapped only while no turn runs: `Agent.TrySetSession` answers that
   check and the swap under one lock, so no client can split a running turn over
   two files. A custom entry (`entry`) carries harness state that is not a
   message: the todo list appends one snapshot per commit, and the newest on the
   active branch is what a resume restores.
4. Anchor edits are exact-address only: no fuzzy matching anywhere. A stale anchor
   is `E_STALE_ANCHOR`, an unshown range is `E_RANGE_STALE`. Served text is the
   right to edit, and `insert` enforces it like `replace` does.
5. stdout is reserved for the JSONL protocol. Diagnostics and logs go to stderr.
   Framing is LF only.
6. Tool JSON schemas serialize canonically (sorted keys, stable order), otherwise
   the cache prefix breaks every turn.
7. LSP is on by default: a server starts unless `lsp.enabled` is set false, and
   only when the command is on PATH. A check that did not happen is reported as
   words, never as a clean result.
8. Path policy: reading tools (read, grep, find) resolve any path on disk; the
   write tools (replace, replace_match, insert, undo_last_change, write) and
   lsp_diagnostics refuse paths outside the project root. There is no project
   trust gate and no sandbox: bash is unbounded.
9. Prompt files are read from disk once per session and kept in memory: a slot
   file, an `include` and a context file are configuration, so an edit on disk
   must not move the prefix under a running conversation. A new process picks
   the change up; `/new` and `/resume` swap the session file, not the compiler,
   so they do not re-read the prompt.
10. A child run that shares the prefix shares it byte for byte: the role head rides
    in the first user message, never in the system prompt, and the tool schema
    stays the parent's - a role gates execution, not the schema. A role with
    `OwnContext` (research) reads its own system prompt built from
    `prompt.Options.RoleSystem`, is offered only the tools it may run, pins no
    boundary, and pays for its own prefix. Depth is one: a
    child gets no `research`, and a todoist run gets no `todo` either.

## Protocol surface

`transport.Dispatcher.Dispatch` answers: `prompt`, `steer`, `abort`, `get_state`,
`get_messages`, `set_model`, `list_models`, `analyze_request`, `get_commands`,
`list_files`, `bash`, `rtk`, `research`, `detect_lang`, `compact`, `new_session`,
`list_sessions`, `resume_session`. The same list is what `get_commands` returns, so
a new command has to be added in both places.
`CmdRunCommand` is declared in `internal/protocol` and reaches the `default`
branch: it is not wired, do not document it as working.

The slash-command table is `protocol.SlashCommands`: the TUI completes and prints
from it, `get_commands` ships it to every other client, and the web page builds its
menu from that answer. Adding a command there is enough; adding a second table is a
drift bug. A client may accept an alias of a table command (`/exit` for `/quit`); it
may not invent a command of its own.

Transports share one `transport.Hub`, the single consumer of the agent event
channel: a stdio client and N web streams read the same fan-out. Each subscriber
owns a bounded queue and loses its oldest events rather than parking the agent,
and it counts the loss. Long commands (`bash`, `research`, `detect_lang`, `rtk`,
`analyze_request`, `list_files`) run on their own goroutine on both transports, so
a client that sent one can still send `abort`; the short ones keep their order.
The HTTP transport is loopback-only: a token on every request, an Origin check, a
Host allowlist against DNS rebinding, and `bash` refused unless `--allow-bash`.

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

- Prompt slots are config files (`~/.ksh/*.md`, `.ksh/*.md`); `AGENTS.md` is a project
  file read from the project root. Project slot files add to the global ones, they do
  not replace them.
- Two slots carry built-in text from the binary: `SYSTEM_HEAD.md` replaces
  `prompt.DefaultSystemHead`, `APPEND_SYSTEM.md` replaces `prompt.DefaultAppendSystem`
  (embedded `defaultappend.md`). A file at any scope replaces its built-in whole;
  `SYSTEM.md` has no built-in text, only the optional language profile layer.
- The template engine substitutes the built-in set only: `cwd` (absolute project
  path), `date`, `time`, `datetime`, stamped once per session. An unresolved
  `{{ var }}` is a compile error of the prompt and blocks the request before the
  analysis rules run.
- Context files are data, not slots: no template runs on `AGENTS.md`, so braces inside
  it cannot break the request.
- Analysis verdict `block` stops the request. Thresholds are named constants in
  `internal/analysis/rules.go`, not literals in a body.
- `primaryProjectLang` in `config.json` (project wins) names the project language:
  `/detect-lang` writes it into `.ksh/config.json`, the prompt compiler reads it once
  at startup and puts the built-in profile from `internal/prompt/langprompts/` first
  in the `system` slot. A language with no profile adds nothing, and a running session
  never re-reads the value.
- Model catalog lives in `models.json`; `provider: fake` runs the harness offline and
  is what tests use. Real external services never appear in tests.
- `vision: true` on a model entry is the only way a model sees images: a `read` of
  an image file attaches it on such a model and stays a refusal on the rest, and a
  non-vision model gets a text stand-in in its place. Images stay in the session,
  so switching to a vision model mid-conversation returns them.
- `internal/probe` is a scratch main for prompt preview, not a shipped command.
- The rtk optimizer is a built-in feature, not an extension: `internal/rtk` is wired
  through `core.Config.Optimize` and the `bash` tool, and its config is the `rtk`
  section of `config.json`. `read` output stays exact by default; lossy read
  compaction is opt-in, and a paged read (offset/limit) is never compacted. A
  compacted result always says which stages ran, and a rewrite is always announced
  to the model: the model must see the command that actually executed.
- The blackhole compaction is a built-in feature, not an extension: `internal/blackhole`
  is the deterministic half of pi-blackhole, with no observational memory. `/compact`
  folds the live window of the branch into a structural summary appended as a
  `compaction` entry - no model call, and the folded entries stay in the file - and
  the `recall` tool reads them back: ranked text, regex, `#N`, `#N:text`, `#N:path`,
  `mode:file`, `mode:touched`, `page:N`, inside a response budget. Its config is the
  `blackhole` section of `config.json` and the `KSH_BLACKHOLE_ENABLED` switch; off,
  the tool, the command note and the prompt guidance are all absent.
- Child runs are two roles over one mechanism: `research` investigates read-only and
  ships off, `todoist` executes one todo task and ships on. Their config is the
  `research` / `todoist` section of `config.json` (project wins) and the
  `KSH_RESEARCH_ENABLED` / `KSH_TODOIST_ENABLED` switches; the role head is
  `RESEARCH.md` / `TODOIST.md` at any scope, replacing the built-in text whole.
  `research` is an own-context role (`Role.OwnContext`): its head is the system
  prompt of the run, its schema is only the tools it may run, and it pins no
  shared boundary; `todoist` keeps the parent's prefix and the parent's schema.
  The activity stream of a run is one `protocol.ChildActivity` JSON record per
  line over `tool_update`, so a client draws the run with the blocks of a
  normal run.
- The `todo` tool owns the session task list, and the list is tail material: the
  compiler never sees it in the prefix, and the reminders of
  `internal/tools/todo_remind.go` speak in the tail only, on a rationed budget.
- The external editor resolves from the `editor` section of `config.json`, then
  `VISUAL`, then `EDITOR`, then `nano`.
- `bash` bounds a command at 30s when the model sends no timeout; `timeout_seconds`
  raises it up to one hour.

## Scope rules

- `docs/DESIGN.md` is the source of truth for architecture. If a change alters a
  documented invariant (protocol records, prompt layer order, cache invariants,
  session format), update that doc in the same change and say so.
- Extensions (`internal/ext`, `extensions/`) are stage M3 and not implemented yet;
  do not invent an extension API shape beyond what the design doc fixes.
- No DB, no migrations, no public API contracts here: the only public contract is the
  JSONL protocol, and changing its records is a breaking change.
