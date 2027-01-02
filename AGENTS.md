# ksh

Agent harness in Go (`github.com/kryoz/ksh`): core, one JSONL protocol, web client, CLI and ACP.
Architecture: `docs/DESIGN.md`; user docs: `README.md`, `docs/USAGE.md`; config keys: `docs/CONFIG.md`.
This file holds working rules for agents editing the repo: rules only, no reference material.

## Scope

- `docs/DESIGN.md` is the architecture source of truth; update it in the same change when a
  documented invariant, protocol record, prompt layer order or session format changes, and say
  so. `docs/CONFIG.md` indexes config keys: new keys, defaults and env switches go there, not here.
- The web client (`internal/web`, HTTP transport) is the only UI; no `ksh tui`. Bare `ksh` runs
  `ksh serve`. Protocol or slash-command changes must reach the web client; inner layers
  (`core`, `transport`, `protocol`, `tools`, `prompt`) stay active.
- No extension API (M3): no `internal/ext`, no event bus. Tool behavior changes are
  config-gated built-ins (rtk, blackhole, skills); project integrations are MCP servers.
- Session storage is the project SQLite database plus derived indexes; no migration framework.
  Legacy session files are folded only by `ksh sessions migrate`, never lazily by a run. JSONL
  and ACP v1 are public contracts: changing their records is a breaking change.
- `../oh-my-pi` is a read-only reference: read it for design answers, never edit it or port
  code across languages.
- Package map: `docs/DESIGN.md` section 4; `ls internal/` is ground truth; read the map before
  cross-package changes.

## Build and check

Run `make lint test` and `gofmt -l .` (must print nothing) before answering; never weaken a
test or a lint rule to pass. Go 1.27 requires `GOTOOLCHAIN=auto` (`local` breaks the build).

## Invariants that must not break

1. The cacheable prefix (layers 1-7) is byte-for-byte reproducible across turns: no time,
   randomness, unsorted map iteration or changing absolute paths. Volatile data goes to the tail
   only; `environment` is pinned. Tool JSON schemas serialize canonically.
2. Request build order is fixed: tools schema, environment, SYSTEM_HEAD, SYSTEM, APPEND_SYSTEM,
   context files, tooling protocol, history, tail. The tooling protocol closes the prefix;
   feature notes ride before it; the tail is the only volatile layer.
3. Session history is append-only: compaction appends a summary and marks the replaced range; an
   interrupted turn still records a result for every requested tool call. One SQLite DB per
   project with handle `<db>#<id>` (`session_path`); child runs and advisor write their own
   `kind` in it, as do derived recall tables. Swap a session only while no turn runs. Custom
   `entry` rows are harness state, not messages (todo snapshot per commit; newest on active
   branch restores).
4. Anchor edits are exact-address only: served text is the right to edit, `E_STALE_ANCHOR` for a
   stale anchor, `E_RANGE_STALE` for an unshown range; `insert` and the 1-based line fallback use
   the same served check. Served state is keyed by symlink-resolved path; search tools pass
   `ResolvePath` paths to `FileView` and display results relative to that root.
   A failed `edit`/`insert`/`write` keeps a text over 512 bytes up to 1 MiB in the
   built project's draft store (last 8, 10 minutes; child runs get their own for
   one run) and names the handle in the refusal; `text_from`/`content_from` fills
   the bulk argument from it and nothing else, so path, anchors and the served
   check stay the caller's. `/new`, `/resume` and a project switch rebuild the
   project and clear its drafts. Empty text is refused in all three tools so a
   typo cannot delete a range or truncate a file: `edit` deletes a range only with
   `delete_range: true`, and `write` refuses blank content.
5. stdout is reserved for the JSONL protocol; diagnostics and logs go to stderr; framing is LF.
6. LSP is on by default unless `lsp.enabled: false`, and only when its command is on PATH; a
   check that did not run is reported as words, never as a clean result.
7. Path policy: reading tools (read, grep, find) resolve any path on disk; write tools and
   `lsp_diagnostics` refuse paths outside the project root. No trust gate or sandbox: `bash` is
   unbounded.
8. Prompt files are read from disk once per session: an edit must not move the prefix of a
   running conversation. `/new`, `/resume` and a project switch rebuild the project of the same
   root (slots, `config.json`, `models.json`, MCP servers).
9. Child runs: shared-prefix roles carry the role head in the first user message, never the
   system prompt, and keep the parent's tool schema. `OwnContext` roles (research) read
   `prompt.Options.RoleSystem`, get only their allowed tools and pay for their own prefix. Depth
   is one: no `research` in a child, no `todo` in todoist. A role's `model` and `reasoningEffort`
   override the parent for every model-derived decision (provider, compiler window, prefix
   probe, vision, activity metric). Bounds are wall-clock `timeoutMs`, parent cancellation,
   report cap and model window, never a request count; a wrap-up steer before the deadline marks
   the answer `wrapped_up`.
10. One process serves many projects: `app.Registry` keys `App` by project root (lazy),
    `transport.Router` by canonical root (`Resolve`). A project env applies under `envMu` for
    its build alone and travels as data (shell, LSP, search binaries as overlay). Tell the router
    and registry (`Relocate`, `Rename`) when a client moves its project.
11. A completed research run captures one proposal into the memory inbox via
    `memory.Service.OnResearch` (Gate, `research` channel) for both the `research` tool and
    `/research`; Researcher stays read-only, no model means no capture, capture failure never
    fails the report. Automatic channels (`compaction`, `research`, `import`) always wait in the
    inbox, even under `memory.write.mode: direct`.
12. Task manager (`ksh serve` + web, `~/.ksh/tasks.db`): one session per task, one process-wide
    slot pool (`tasks.maxWorkers`), one exclusive lock per canonical root derived from
    `IN PROGRESS`, `CODE REVIEW` and `PENDING`, surviving `PENDING`, `force off` and restart
    until `DONE`/`CANCELED`; while held, `prompt`/`steer` are refused with `busy`. `PENDING`
    reserves a slot only until `pauseReservationUntil`. Status changes go through one validator
    and one SQLite transaction with an append-only `task_events` audit row; slot, lock, start
    and status changes serialize under `startMu`. Observe turns via a `transport.Hub`
    subscription, never `Agent.Events()`. Non-final tasks left by restart or `force off` are
    never auto-resumed. With the task advisor on, `onSettled` waits for `advisor.Runtime.WaitIdle` before `IN PROGRESS`/`CODE REVIEW` to `DONE`: a queued delta is force-reviewed regardless of `reviewInterval`, and a note at or above `continueSeverity` starts a new turn that is gated again. While the advisor is busy, `onSettled` announces `advisor_waiting` (`waiting: true` before `WaitIdle`, `false` after) so the session stream shows the wait instead of reading as finished. Disabling (`tasks off`, `force off`, `tasks.enabled: false`) is graceful:
    the current turn may finish, but no review turn, `CODE REVIEW`/`DONE` transition or
    auto-commit; slots clear, statuses, sessions and lock stay, and stop marks clear on manual
    `resume`/`answer`/`start` or re-enabling. An active task's `abort` in its project window is
    `ForceStopProject`. Queue order, task options and commit/advisor details: `docs/DESIGN.md`
    section 3.
13. Ticket attachments: `task_create`/`task_edit` carry `attachments` (`name`, `mime`, `data_b64`; on edit `id` keeps an existing file, omitted field keeps all, `[]` clears). File bytes live in `task_attachments` of `~/.ksh/tasks.db` and only metadata rides `protocol.Task` snapshots and `task_update` events. `prepareAttachments` is the single boundary check: safe basename, base64, at most 10 files, 8 MiB each, 16 MiB total, and sniffed MIME overriding the declared type. On start, `startTask` materializes files under `~/.ksh/task-files/<taskID>/` (outside the project so commits never pick them up) and adds their absolute paths to the task prompt; `Delete` removes both rows and that directory. Downloads use `GET /task-attachment?id=<id>&token=<token>` behind the standard Host/Origin/token guards, always with `Content-Disposition: attachment` and `nosniff`.

## Protocol and transports

- A command lives in `transport.Dispatcher.Dispatch` and the `get_commands` answer;
  `protocol.SlashCommands` is the only slash table (client aliases allowed, typed commands need
  a row, picker-only ones do not). Panel reports carry `items` alongside human `text`; never
  parse `text` in a client or add a duplicate command. `CmdRunCommand` is unwired.
- Replayable visual blocks are `EntryCustom` rows with `protocol.Artifact`, exposed only in
  `get_messages.artifacts` filtered to the requested window; `drawArtifact` reuses
  `.block.advisor`/`.block.sub`, and `.sub` has no scrollbar of its own. Never record an
  artifact for an advisor note delivered as steer or follow-up (already a user message).
- `transport.Hub` is the single consumer of one agent's event channel (one hub per project):
  bounded subscriber queues drop oldest events and count losses. Long commands run on their own
  goroutine on both transports so `abort` still works; short ones keep order.
- Task commands are process-wide through the one `internal/taskmgr` validator; `task_update`
  carries a full snapshot plus `project` and `task_delete` carries the removed id plus `project`
  only on the dedicated `?view=tasks` SSE hub with the same token, Host, Origin and frame rules.
  `task_edit` changes fields only while `NEW`; task `lang`, `style`, `commitOnDone`, `advisor`,
  `model` and `reasoningEffort` are resolved on create/edit and applied to the target project per run
  without restore. A task `model`/`reasoningEffort` override is validated against the target project's
  catalog at the boundary (empty means project default); `applyTaskSettings` rebuilds the provider
  backend via `provider.For` on a model switch, so a different provider class still runs.
  `task_list` orders by `queue_rank DESC, created_at DESC, id DESC`, accepts `limit`, `offset`
  and `cursor` (cursor takes precedence over offset) and returns `total` across the status and
  project filters; the board shows 20 cards per page and reloads the current page when a stream
  snapshot lands outside it or a `task_delete` arrives. `task_delete` removes the task and its
  `task_events` in one transaction under `startMu`, aborts a live run, clears manager state and
  project lock, refuses while a post-review commit is in flight for that project, and publishes
  `task_delete`; the web board confirms deletion in a modal. The right-hand board column carrying
  task history and notices is titled "История изменений". The history panel lists the task's
  sessions (main and code-review) above the status events; a click hands off that exact session
  through the same `task`/`session` URL handoff as the card's "Войти", not the live one. The built-in `task` tool has a static
  description and schema (no `set_done`), is callable only by the task's main agent, and
  `task/set_code_review` is only an early handoff: the manager's watcher is what enters `CODE REVIEW`.
- `protocol.Command.Project`/`Event.Project` address a multiplexing server via
  `transport.Router` on canonical root; stdio stays single-project with the field empty. New
  project commands read the project from the routed dispatcher, not process state.
- SSE records are unnamed `data:` lines carrying `type`, so new event types need no client
  change. `session_change` fires before `turn_start` and deltas when a run rotates the session:
  the client replaces its transcript with that session's history and holds new stream events
  until replay finishes.
- HTTP guards: token on every request, Origin check, Host allowlist against DNS rebinding,
  `bash` refused unless `--allow-bash`. ACP v1 (`ksh acp`) is a translation layer over
  `Dispatcher`/`Hub`, never a new path into the core: one project, one active session and one
  open prompt per connection; declare capabilities in `initialize` before implementing them;
  the permission gate rides `app.Options.ToolDecorator`, with one gated-tool table
  (`tools.IsGated`) shared with the web gate; build options (`ToolDecorator`, `ExtraMCP`,
  `ModelID`, `LenientVars`) live on `app.App` and every reopen rebuilds with them; no slash
  commands over ACP.

## Web client rules

- The modal dialog is top anchored with a fixed width per form (`dialog#modal`, `.wide`, `.form`),
  never centered with `margin: auto` and never shrink-to-fit: a list that loses a row must not
  recenter or rescale the box and move the rows still under the cursor.
- Settings gear renders the one declarative schema from `internal/app/configpanel.go` through
  `get_config`/`set_config`, with no second key table in the page. `scope` is `project`
  (`.ksh/config.json`, default) or `global` (`~/.ksh/config.json`); a `null` change value
  removes the key so inheritance resumes. `live` sections update running project state before
  `set_config` returns, only for `project`; global writes validate their own defaults, never
  change the open project's live state or gate and are restart-only, except `tasks.*` (applies
  immediately, `readOnly` in project scope). Keys carrying secrets, paths, endpoints or server
  commands stay out of the schema; an env-overridden key is `readOnly` and refused in both scopes.
- `?view=tasks` board: set `html.board-view` before paint and call `initBoard()` at the end of
  `tasks.js`, after all top-level consts. Route notices to `#boardNotices` and the event log to
  the right-hand `#boardLog` with its own scroll, never inside a card or above the list.
  Opening the board carries the origin project as `?project=` (`boardURL(from)`); the
  icon-only `boardBack` close returns to that project via `closeBoard()`, falling back to the
  server default when the board was opened directly.
  Snapshot first, then `GET /events?view=tasks`; replace rows from full `task_update` snapshots
  without extra `task_get`, resync after a long stream gap or dropped-events warning. Every
  manual transition goes through `task_transition`; button availability only filters actions by
  status. Only `NEW` cards carry `.task-card.draggable` with the `grip` icon; controls with the
  pointer cursor refuse the drag.
  The board shows `NEW` in `queue_rank DESC`, then `created_at DESC, id DESC`
  order; `Store.List` (board order) is its only source and `taskCompare` matches
  it with byte-wise id comparison. The scheduler keeps `queue_rank DESC` so the
  top card of a manual order starts first, but takes equal-rank tasks oldest
  first (`StartOrder`): with default rank 0 it starts from the bottom of the
  board (FIFO).
  The right dock leads with the «Task pipeline» link and the active task card; «Pipeline» on the board leads the `on`/`off`/`force off` switches.
  The third line of each card renders the status workflow (`common`: NEW -> IN PROGRESS -> DONE,
  `coding` adds CODE REVIEW) with the current stage marked: `PENDING` is inserted after
  `previousStatus`, and `CANCELED` replaces the terminal `DONE`.
- Task card of the right dock shows the active task of the window's project through
  `task_list` on `refreshState` and `enterTaskTarget` (project stream carries no
  `task_update`): the project filter covers the live session too, `taskWidgetPick`
  prefers an exact `sessionPath`/`reviewSessionPath` match, and `refreshState` learns
  `projectRoot` from `get_state.project_root` when the URL has none (`get_state.project`
  is only the directory name for display). The dock column order is the tracker link,
  the task card, then the plan group separated by the same rule as a rail group
  (`#dock .dock-head + .dock-plan`); a stale or failed poll clears the card; the
  status badge wraps and clips inside the dock.
- «Войти» shows only on `IN PROGRESS` and `CODE REVIEW` and opens the session
  in a new window via `window.open(..., "_blank")` (same-tab fallback when the
  popup is blocked), carrying `{task, session}` in the URL: target is
  `reviewSessionPath` on `CODE REVIEW` and reviewed `PENDING`, `resume_session` runs only when
  `get_state.session_path` differs, and `busy` or an active project lock is shown explicitly.
- Left rail and composer have one shape each. The rail is a column of
  `.rail-group` sections (Session, Tools, Speciality, Model) with a `.rail-label`
  heading; a new rail control joins a section as a `.row-label` row (mark, name,
  optional `.row-state`, count at the far edge) and stays a square on the narrow bar
  where labels are hidden, so never put a rule on `header button.icon` without a
  `header button.icon[hidden]` escape. `body.rail-off` hides every header block but
  the toggle; the tracker link and task card live in the right dock, not the rail.
  The system prompt caption is `label.prompt-label`, not
  `.rail-label`, so it names the field on the narrow bar too. The composer is one
  `.composer` box capped by `--measure`: `#input` on top and `.composer-bar` under it,
  draft marks left, the run pair (#abort/#send) right, every mark the same 28px ghost
  square. The `footer` lives inside `#stream` in `main`, so the todo dock spans the
  full height and the theme button sits at the bottom of the dock; the footer shares
  the transcript background and the foot splitter draws no line until hover or focus.

## Conventions

- `ctx` first wherever there is IO; propagate and respect cancellation. Wrap errors:
  `fmt.Errorf("doing X: %w", err)`.
- No `init()`, no package-level mutable state; registries are explicit constructor lists.
  Interfaces at the point of use; constructors return concrete types.
- Standard table-driven `testing`; external `xxx_test` where the exported surface suffices,
  internal package for unexported names. No test frameworks; tests run on `provider: fake`,
  never real external services.
- Comments and log strings: English, ASCII only; one-line "why" comments only where not
  self-explanatory.
- Declaration order: package/imports, consts and vars, types, interfaces, constructors, methods,
  helpers; insert into the group, do not reorder untouched code.

## Config and runtime facts

- Prompt slots are config files (`~/.ksh/*.md`, `.ksh/*.md`), project files add to global ones;
  `AGENTS.md` is a context file, not a slot. `SYSTEM_HEAD.md`/`APPEND_SYSTEM.md` replace built-in
  text whole, `SYSTEM.md` adds only the specialization profile layer. Execution tracing and
  outcome analysis live in built-in `APPEND_SYSTEM.md` alone; head, styles, language profiles
  and tooling must not repeat them; depth scales with risk and scope. The template substitutes
  only `cwd`, `date`, `time`, `datetime`; unresolved `{{ var }}` blocks before analysis;
  verdict `block` stops the request, thresholds are named constants in
  `internal/analysis/rules.go`.
- Language-profile hard rules override other prompt rules, never the user: the ask-first list is
  settled by one answer (`insisted, build it`), the never-drop list holds whatever the user says,
  and no profile carries a separate insistence rule. Built-in layers never say `in your reasoning`:
  a model may have no reasoning channel, so private analysis is `to yourself` and goes into neither
  the answer nor a tool call. `prompt_test.go` pins both.
- `vision: true` is the only way a model sees images. rtk and blackhole are built-in, not
  extensions: `read` stays exact by default, paged reads are never compacted, compaction and
  rewrite are announced. A lossy rtk compaction saves the uncompacted result
  under `$TMPDIR/ksh-rtk/full/<sha256-12>.log` and the marker carries
  `uncompacted output saved: <path>`; elided parts of rewritten commands come
  back via `rtk recall <hash>` from the rtk history database.
- The `todo` tool owns the session task list (tail material, never in the prefix; reminders in
  the tail on a rationed budget). `init`/`append` names accept printable ASCII and
  Latin/Cyrillic letters only (CJK, other symbols and control runes refused); targeting ops
  accept existing names.
- Skills on disk are untrusted: the prompt carries only the `name: description` catalog read
  once per session; a skill cannot widen what the agent may do.
- The web skills button sits in the composer next to attach/send, and picking a
  skill inserts `Use the skill "<name>": ` into the draft: the prompt note treats a
  named skill as a must-read, so activation needs no LLM.
- `packaging/config/` lands on a stranger's machine: keep it neutral (no private hostnames,
  endpoints or keys); `models.json` stays flat (one field per line, model objects at 4 spaces)
  because `install.sh` rewrites only `default`. Global skills live in
  `packaging/skills/<name>/SKILL.md`, copied by `install.sh` without overwriting; `--no-config`
  skips the copy.
- Embeddings assume TEI (`/v1/embeddings`); memory runs on words alone without an endpoint, and
  no build, test or start path may require one.
- Project memory reaches the prompt only through the pinned session snapshot and
  `memory_search`; no per-turn automatic injection by default (`delta` is opt-in). Stale notes
  stay out of the snapshot. Memory notes are Russian in `claim`, `why` and `impact` outside code
  spans (Gate `cjk` rule).
- `deploy/grafana/agentmem.json` may reference only `agentmem_` families from
  `internal/memory/obs` (`dashboard_test.go` checks every PromQL metric); `internal/probe` is a
  scratch main, not a shipped command.
- Advisor (`internal/advisor`, detail in `docs/ADVISOR.md`) is a long-lived `OnTurnEnd` watcher,
  not a `child.Runner`: reports only via `advise`, delivers through `Steer`/`FollowUp`/
  `InjectTail`; its toggle writes `advisor.enabled` to project `config.json` (web only).
  Default `continueSeverity` is `blocker`.
