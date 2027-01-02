# ksh

Agent harness in Go (`github.com/kryoz/ksh`): core, one JSONL protocol, web client, CLI and ACP.
Architecture: `docs/DESIGN.md`; user docs: `README.md`, `docs/USAGE.md`; config keys: `docs/CONFIG.md`.
This file holds working rules for agents editing the repo: rules only, no reference material,
and nothing the built-in prompt layers (head, append, style, language profile) already say.

## Scope

- `docs/DESIGN.md` is the architecture source of truth; update it in the same change when a
  documented invariant, protocol record, prompt layer order or session format changes, and say
  so. `docs/CONFIG.md` indexes config keys: new keys, defaults and env switches go there.
- The web client (`internal/web`, HTTP transport) is the only UI; no `ksh tui`. Bare `ksh` runs
  `ksh serve`. Protocol or slash-command changes must reach the web client; inner layers
  (`core`, `transport`, `protocol`, `tools`, `prompt`) stay active.
- No extension API: no `internal/ext`, no event bus. Tool behavior changes are config-gated
  built-ins (rtk, blackhole, skills); project integrations are MCP servers.
- Session storage is the project SQLite database plus derived indexes; no migration framework.
  Legacy session files are folded only by `ksh sessions migrate`. JSONL and ACP v1 are public
  contracts: changing their records is a breaking change.
- `../oh-my-pi` is a read-only reference: read it for design answers, never edit it or port
  code across languages.
- Package map: `docs/DESIGN.md` section 4; `ls internal/` is ground truth.

## Build and check

Run `make lint test` and `gofmt -l .` (must print nothing) before answering. Go 1.27 requires
`GOTOOLCHAIN=auto` (`local` breaks the build).

## Invariants that must not break

Detail and rationale for every invariant: `docs/DESIGN.md`.

1. The cacheable prefix is byte-for-byte reproducible across turns: no time, randomness, unsorted
   map iteration or changing absolute paths; volatile data goes to the tail only, `environment`
   is pinned, tool JSON schemas serialize canonically.
2. Request build order is fixed: tools schema, environment, SYSTEM_HEAD, SYSTEM, APPEND_SYSTEM,
   context files, tooling protocol, history, tail; the tooling protocol closes the prefix and
   the tail is the only volatile layer.
3. Session history is append-only: compaction appends a summary and marks the replaced range; an
   interrupted turn still records a result for every requested tool call. One SQLite DB per
   project, handle `<db>#<id>` (`session_path`), with a `kind` per child run, advisor and recall
   table. Swap a session only while no turn runs; custom `entry` rows are harness state, not
   messages.
4. Anchor edits are exact-address only: served text is the right to edit, `E_STALE_ANCHOR` and
   `E_RANGE_STALE` for a stale anchor or an unshown range, the same served check for `insert`
   and the 1-based fallback; served state is keyed by symlink-resolved path (`ResolvePath`).
   `edit`/`insert`/`write` refuse empty text, `edit` needs `delete_range: true` to delete, and a
   failed call keeps a large text in the draft store, filled back only by `text_from` and
   `content_from`.
5. stdout is reserved for the JSONL protocol; diagnostics and logs go to stderr; framing is LF.
6. LSP is on by default unless `lsp.enabled: false` and its command is on PATH; a check that did
   not run is reported as words, never as a clean result.
7. Path policy: reading tools resolve any path on disk; write tools and `lsp_diagnostics` refuse
   paths outside the project root. No trust gate or sandbox: `bash` is unbounded.
8. Prompt files are read from disk once per session, so an edit never moves the prefix of a
   running conversation; `/new`, `/resume` and a project switch rebuild the project of the same
   root (slots, `config.json`, `models.json`, MCP servers).
9. Child runs: the shared-prefix role carries its head in the first user message, never the
   system prompt, and keeps the parent's tool schema; `OwnContext` roles (research) read
   `prompt.Options.RoleSystem`, get only their tools and pay for their own prefix. Depth is one;
   a role's `model` and `reasoningEffort` override the parent, and the bounds are wall-clock
   `timeoutMs`, cancellation and report cap, never a request count (`wrapped_up`).
10. One process serves many projects: `app.Registry` keys `App` by project root,
    `transport.Router` by canonical root (`Resolve`); tell both (`Relocate`, `Rename`) when a
    client moves its project.
11. A completed research run captures one proposal into the memory inbox via
    `memory.Service.OnResearch` for both the `research` tool and `/research`: Researcher stays
    read-only, and a capture failure never fails the report. Automatic channels (`compaction`,
    `research`, `import`) always wait in the inbox, even under `memory.write.mode: direct`.
12. Task manager (`ksh serve` + web, `~/.ksh/tasks.db`): status changes go through one validator
    and one SQLite transaction with an append-only `task_events` row, and slot, lock, start and
    status changes serialize under `startMu`; turns are observed via a `transport.Hub`
    subscription, never `Agent.Events()`. Non-final tasks left by restart or `force off` are never
    auto-resumed; the manager announces `advisor_waiting` while it waits for the advisor. Slots,
    lock, queue order, advisor gate and task options: `docs/DESIGN.md` section 3.
13. Ticket attachments: `prepareAttachments` is the single boundary check, bytes live in
    `task_attachments` of `~/.ksh/tasks.db`, only metadata rides `protocol.Task` and
    `task_update`, and downloads (`GET /task-attachment`) always go out as attachments with
    `nosniff`. Detail: `docs/DESIGN.md` section 3.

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
  carries a full snapshot plus `project` and `task_delete` the removed id plus `project`, only on
  the dedicated `?view=tasks` SSE hub with the same token, Host, Origin and frame rules.
  `task_edit` changes fields only while `NEW`; a task `model`/`reasoningEffort` override is
  validated against the target project's catalog (empty means project default) and
  `applyTaskSettings` rebuilds the provider backend via `provider.For` on a model switch.
  `task_list` orders by `queue_rank DESC, created_at DESC, id DESC`, takes `limit`, `offset` and
  `cursor`, and returns `total`; the board shows 20 cards per page. `task_delete` removes the
  task and its `task_events` in one transaction under `startMu`, aborts a live run, refuses
  while a post-review commit is in flight, and publishes `task_delete`; the board confirms
  deletion in a modal. The board column with task history and notices is titled "История
  изменений" and lists the task's sessions above the status events, handing off an exact
  session through the card's `task`/`session` URL handoff. The built-in `task` tool has a static
  description and schema (no `set_done`), is callable only by the task's main agent, and
  `task/set_code_review` is only an early handoff: the manager's watcher enters `CODE REVIEW`.
  `task_create` with `transform` adopts the project's current session instead of opening a new
  one: the task starts in `IN PROGRESS` through the same validator under `startMu` (reason
  "transform to ticket"), takes no attachments, derives an empty description from the last
  user message, and is refused while the manager is off, the project holds an active task or
  no worker slot is free; the manager watches the adopted session, so a running turn advances
  the task on its settle and an idle agent settles at once (coding -> `CODE REVIEW`, common
  -> `DONE`), with the last answer of that session as the review summary.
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
  move the rows under the cursor.
- Settings gear renders the one declarative schema from `internal/app/configpanel.go` through
  `get_config`/`set_config`, with no second key table in the page. `scope` is `project`
  (`.ksh/config.json`, default) or `global` (`~/.ksh/config.json`); a `null` change value removes
  the key. `live` sections update running project state before `set_config` returns, only for
  `project`; global writes are restart-only, except `tasks.*` (applies immediately, `readOnly` in
  project scope). Keys carrying secrets, paths, endpoints or server commands stay out of the
  schema; an env-overridden key is `readOnly` and refused in both scopes.
- `?view=tasks` board: set `html.board-view` before paint and call `initBoard()` at the end of
  `tasks.js`, after all top-level consts. Notices go to `#boardNotices`, the event log to the
  right-hand `#boardLog` with its own scroll, never inside a card or above the list. Opening the
  board carries the origin project as `?project=` (`boardURL(from)`), and `boardBack` returns to
  it via `closeBoard()`, falling back to the server default. Snapshot first, then
  `GET /events?view=tasks`; replace rows from full `task_update` snapshots without extra
  `task_get`, resync after a long stream gap or a dropped-events warning. Every manual
  transition goes through `task_transition`; button availability only filters actions by
  status. Only `NEW` cards carry `.task-card.draggable` with the `grip` icon; controls with the
  pointer cursor refuse the drag. The board shows `NEW` in `queue_rank DESC`, then
  `created_at DESC, id DESC`, with `Store.List` as its only source and `taskCompare` matching it
  byte-wise; the scheduler keeps `queue_rank DESC` and takes equal-rank tasks oldest first
  (`StartOrder`), so default rank 0 starts from the bottom (FIFO). The right dock leads with the
  «Task pipeline» link and the active task card; «Pipeline» on the board leads the
  `on`/`off`/`force off` switches. A card's third line renders the status workflow (`common`:
  NEW -> IN PROGRESS -> DONE, `coding` adds CODE REVIEW) with the current stage marked:
  `PENDING` after `previousStatus`, `CANCELED` replacing the terminal `DONE`.
- The right dock's task card shows the active task of the window's project through `task_list`
  on `refreshState` and `enterTaskTarget`: the project filter covers the live session,
  `taskWidgetPick` prefers an exact `sessionPath`/`reviewSessionPath` match, and `refreshState`
  learns `projectRoot` from `get_state.project_root` when the URL has none. Dock column order:
  the tracker link, the task card, then the plan group separated by the rail-group rule
  (`#dock .dock-head + .dock-plan`); a stale or failed poll clears the card; the status badge
  wraps and clips inside the dock.
- «Войти» shows only on `IN PROGRESS` and `CODE REVIEW` and opens the session in a new window
  via `window.open(..., "_blank")` (same-tab fallback when blocked), carrying `{task, session}`
  in the URL: target is `reviewSessionPath` on `CODE REVIEW` and reviewed `PENDING`,
  `resume_session` runs only when `get_state.session_path` differs, and `busy` or an active
  project lock is shown explicitly.
- Left rail and composer have one shape each. The rail is a column of `.rail-group` sections
  (Session, Tools, Speciality, Model) with a `.rail-label` heading; a new rail control joins a
  section as a `.row-label` row (mark, name, optional `.row-state`, count at the far edge) and
  stays a square on the narrow bar, so never put a rule on `header button.icon` without a
  `header button.icon[hidden]` escape. `body.rail-off` hides every header block but the toggle;
  the tracker link and task card live in the right dock, not the rail. The system prompt caption
  is `label.prompt-label`, not `.rail-label`. The composer is one `.composer` box capped by
  `--measure`: `#input` on top and `.composer-bar` under it, draft marks left, the run pair
  (#abort/#send) right, every mark the same 28px ghost square. The `footer` lives inside
  `#stream` in `main`, so the todo dock spans the full height and the theme button sits at the
  bottom of the dock; the footer shares the transcript background and the foot splitter draws
  no line until hover or focus. `#taskTransform` ("Transform to ticket") joins the quiet left
  marks of `.composer-bar` as an icon-only 28px ghost mark with the `ticket` glyph, dimmed
  until hover: the same `task_list`/`tasks status` poll shows it only while the manager is on
  and the project has no active task, and its dialog asks for the type only (Ok/Cancel) and
  sends `task_create` with `transform: true`.

## Conventions

- Tests: external `xxx_test` where the exported surface suffices, internal package for
  unexported names; the fake provider is `provider: fake`.

## Config and runtime facts

- Prompt slots: `SYSTEM_HEAD.md`/`APPEND_SYSTEM.md` replace built-in text whole, `SYSTEM.md`
  adds only the specialization profile layer, and `AGENTS.md` is a context file, not a slot.
  Execution tracing and outcome analysis live in built-in `APPEND_SYSTEM.md` alone; head, styles,
  language profiles and tooling must not repeat them.
- Built-in layers never say `in your reasoning`: a model may have no reasoning channel, so
  private analysis is `to yourself` and goes into neither the answer nor a tool call. Head
  priorities, the append settle rule and that wording are pinned by `prompt_test.go`.
- `vision: true` is the only way a model sees images; `read` is exact by default, paged reads are
  never compacted, compaction and rewrite are announced.
- The `todo` tool owns the session task list; `init`/`append` names accept printable ASCII and
  Latin/Cyrillic letters only (CJK, other symbols and control runes refused).
- The web skills button sits in the composer next to attach/send and inserts
  `Use the skill "<name>": ` into the draft, so activation needs no LLM.
- `packaging/config/` lands on a stranger's machine: keep it neutral (no private hostnames,
  endpoints or keys); `models.json` stays flat (one field per line, model objects at 4 spaces)
  because `install.sh` rewrites only `default`. Global skills live in
  `packaging/skills/<name>/SKILL.md`, copied by `install.sh` without overwriting; `--no-config`
  skips the copy.
- Embeddings assume TEI (`/v1/embeddings`); memory runs on words alone without an endpoint, and
  no build, test or start path may require one.
- Project memory reaches the prompt only through the pinned session snapshot and `memory_search`;
  no per-turn automatic injection by default (`delta` is opt-in); stale notes stay out of the
  snapshot. Memory notes are Russian in `claim`, `why` and `impact` outside code spans (Gate
  `cjk` rule).
- `deploy/grafana/agentmem.json` may reference only `agentmem_` families from
  `internal/memory/obs` (`dashboard_test.go` checks every PromQL metric); `internal/probe` is a
  scratch main, not a shipped command.
- Advisor (`internal/advisor`, detail in `docs/ADVISOR.md`) is a long-lived `OnTurnEnd` watcher,
  not a `child.Runner`: reports only via `advise`, delivers through `Steer`/`FollowUp`/
  `InjectTail`; its toggle writes `advisor.enabled` to project `config.json` (web only);
  `continueSeverity` defaults to `blocker`.
