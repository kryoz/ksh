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
internal/session     append-only JSONL tree, branches, compaction
internal/prompt      slots, layers, {{ var }} template, cache plan
internal/langdetect  primary project language, counted by source bytes
internal/analysis    rules K001-K012, report, verdict
internal/provider    OpenAI-compatible SSE (qwen/openai/llama.cpp/vllm/ollama), fake
internal/tools       read, grep, find, replace, replace_match, insert, undo_last_change, write, bash, lsp_diagnostics, web_search, web_fetch, research, todo
internal/anchor      line anchors: xxh32, allocation, served registry, edits
internal/lsp         LSP over stdio, server pool, diagnostics window
internal/web         SearXNG search + page fetch with private-address guard
internal/child       child runs on the parent prefix: roles research and todoist, one task each
internal/rtk         command rewriting via `rtk rewrite`, output compaction pipeline, savings metrics
internal/transport   stdio server
internal/config      ~/.ksh and .ksh, models.json, lsp, web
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
   protocol closes the prefix.
3. Session history is append-only. Compaction appends a summary record and marks
   the replaced range; it never rewrites records. A turn cut short (abort, broken
   stream, `finish_reason: length`) still records a result for every tool call the
   model asked for; `Session.Messages()` repairs the model-visible copy of files
   written before that rule (stand-in results, orphan results dropped). The file is
   opened for append, and a torn last line is cut at open. `Session` is
   mutex-guarded: the transport loop and the run goroutine both use it.
4. Anchor edits are exact-address only: no fuzzy matching anywhere. A stale anchor
   is `E_STALE_ANCHOR`, an unshown range is `E_RANGE_STALE`. Served text is the
   right to edit, and `insert` enforces it like `replace` does.
5. stdout is reserved for the JSONL protocol. Diagnostics and logs go to stderr.
   Framing is LF only.
6. Tool JSON schemas serialize canonically (sorted keys, stable order), otherwise
   the cache prefix breaks every turn.
7. LSP servers start only when `lsp.enabled` is on and the command is on PATH.
   A check that did not happen is reported as words, never as a clean result.
8. Path policy: reading tools (read, grep, find) resolve any path on disk; the
   write tools (replace, replace_match, insert, undo_last_change, write) and
   lsp_diagnostics refuse paths outside the project root. There is no project
   trust gate and no sandbox: bash is unbounded.
9. Prompt files are read from disk once per session and kept in memory: a slot
   file, an `include` and a context file are configuration, so an edit on disk
   must not move the prefix under a running conversation. A new process picks
   the change up; `/new` and `/resume` swap the session file, not the compiler,
   so they do not re-read the prompt.

## Protocol surface

`transport.dispatch` answers: `prompt`, `steer`, `abort`, `get_state`,
`get_messages`, `set_model`, `list_models`, `analyze_request`, `get_commands`,
`bash`, `rtk`, `research`, `detect_lang`, `new_session`, `list_sessions`,
`resume_session`. The same list is
what `get_commands` returns, so a new command has to be added in both places.
`CmdRunCommand` and `CmdCompact` are declared in `internal/protocol` and reach
the `default` branch: they are not wired, do not document them as working.

The slash-command table in `internal/tui/complete.go` is the one source for both
Tab completion and `/help`; adding a command there is enough, adding a second
table is a drift bug.

## Conventions

- `ctx` is the first parameter wherever there is IO; propagate and respect cancellation.
- Wrap errors: `fmt.Errorf("doing X: %w", err)`.
- No `init()`, no package-level mutable state; registries are explicit constructor lists.
- Interfaces at the point of use; constructors return concrete types.
- Tests: standard `testing` with table-driven cases, package `xxx_test`. The repo does
  not use testify, mockery, zap or ogen; do not add a framework for one test.
- Comments and log strings: English, ASCII only. Comment the why, one line, and only
  where the code is not self-explanatory.
- Declaration order in a file: package/imports, consts and vars, types, interfaces,
  constructors, methods, helpers. When editing, insert into the group; do not reorder
  untouched code.

## Config and runtime facts

- Prompt slots are config files (`~/.ksh/*.md`, `.ksh/*.md`); `AGENTS.md` and
  `.llm-wiki/WIKI_SCHEMA.md` are project files read from the project root. Project
  slot files add to the global ones, they do not replace them.
- Two slots carry built-in text from the binary: `SYSTEM_HEAD.md` replaces
  `prompt.DefaultSystemHead`, `APPEND_SYSTEM.md` replaces `prompt.DefaultAppendSystem`
  (embedded `defaultappend.md`). A file at any scope replaces its built-in whole;
  `SYSTEM.md` has no built-in text, only the optional language profile layer.
- The template engine substitutes the built-in set only: `cwd` (absolute project
  path), `date`, `time`, `datetime`, stamped once per session. An unresolved
  `{{ var }}` is a compile error of the prompt and blocks the request before the
  analysis rules run.
- Context files are data, not slots: no template runs on `AGENTS.md` or
  `.llm-wiki/WIKI_SCHEMA.md`, so braces inside them cannot break the request.
- Analysis verdict `block` stops the request. Thresholds are named constants in
  `internal/analysis/rules.go`, not literals in a body.
- `primaryProjectLang` in `config.json` (project wins) names the project language:
  `/detect-lang` writes it into `.ksh/config.json`, the prompt compiler reads it once
  at startup and puts the built-in profile from `internal/prompt/langprompts/` first
  in the `system` slot. A language with no profile adds nothing, and a running session
  never re-reads the value.
- Model catalog lives in `models.json`; `provider: fake` runs the harness offline and
  is what tests use. Real external services never appear in tests.
- `internal/probe` is a scratch main for prompt preview, not a shipped command.
- The rtk optimizer is a built-in feature, not an extension: `internal/rtk` is wired
  through `core.Config.Optimize` and the `bash` tool, and its config is the `rtk`
  section of `config.json`. `read` output stays exact by default; lossy read
  compaction is opt-in, and a paged read (offset/limit) is never compacted. A
  compacted result always says which stages ran, and a rewrite is always announced
  to the model: the model must see the command that actually executed.

## Scope rules

- `docs/DESIGN.md` is the source of truth for architecture. If a change alters a
  documented invariant (protocol records, prompt layer order, cache invariants,
  session format), update that doc in the same change and say so.
- Extensions (`internal/ext`, `extensions/`) are stage M3 and not implemented yet;
  do not invent an extension API shape beyond what the design doc fixes.
- No DB, no migrations, no public API contracts here: the only public contract is the
  JSONL protocol, and changing its records is a breaking change.
