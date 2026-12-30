# Changelog

## v0.3.1 - 2026-12-26

### Added

- Agent Client Protocol (ACP) v1 as a third transport: `ksh acp` serves an
  editor (Zed, JetBrains) over stdin/stdout with session creation from `cwd`,
  streamed text, reasoning and tool calls, cancellation and images to vision
  models. One connection serves one project, one session and one open prompt.
- Permission gate for the mutating tools (`bash`, `write`, `edit`,
  `replace_match`, `insert`, `undo_last_change`): the editor answers allow or
  reject, once for the call or always for the connection.
- Session lifecycle over ACP: list, load with history replay, resume, delete
  and close; session ids are opaque and stable across connections.
- Model selection through the ACP session config options (`session/options`,
  `session/set_config_option`).
- Client MCP servers (stdio) named on the ACP setup call merge into the
  configuration of the project.
- The slash command table rides to the ACP client as
  `available_commands_update`.
- Web approval gate: `ksh serve --approve` asks the web client before the
  mutating tools run. The request rides the `permission_request` event, the
  answer rides `answer_permission`, and `permission_settled` closes the modal
  of every other window watching the project. An unanswered request ends as a
  refusal after two minutes and closes as settled, so a turn never parks on a
  window that is gone and no window keeps counting a call it cannot answer.
- `app.Options.ToolDecorator` is a factory asked once per project with that
  project's root; the ACP gate and the web gate use it and keep the tool
  schemas of the cached prefix unchanged.

### Changed

- The `replace` tool is renamed to `edit`; docs, prompts, both clients and the
  ACP kind table follow the new name.
- The gated tools and the one-line title of a call are one table in
  `internal/tools` (`tools.IsGated`, `tools.CallTitle`), so the gate of one
  client cannot drift from the gate of another.
- `prompt` accepts a message that is an image attachment alone.

### Fixed

- ACP permission answers are read in the protocol shape, the decision nested
  under `outcome`, which editors send; the flat form is still accepted.
- The SSE stream of the web transport names no event: every record is a `data:`
  line whose payload carries the type, and the page dispatches on that field. A
  named record reached only a listener registered under that name, so the rates
  of the endpoint and the share of the context window never arrived.

## v0.2 - 2026-12-24

### Added

- Change style scenarios: the system slot opens with a built-in restrained or
  creative layer, chosen by `promptStyle` in config.
- Settings read and write over the protocol (`get_settings`, `set_setting`),
  with the web client editing them in place.
- Provider speed accounting: measured tokens per second per request.

### Changed

- The head slot opens the system prompt; the environment facts follow it
  second instead of opening it. The same order applies to child runs that own
  their context.
- Context files (`AGENTS.md`) ride in a `<context_file name="...">` frame, so
  the model sees project data as project data, not as harness-authored text.
- The request inspector draws as a modal dashboard over the signals, layers
  and cache, instead of dumping the raw report into the transcript.
- The web left rail is resizable by drag, and its widths persist.
- The primary language now comes from config only; the runtime detector
  (`langdetect`) is removed.

### Fixed

- Prefix and provider accounting after the head reorder.
- The web rail is re-read on a project switch: the system prompt pick and the
  style mark are project config, so a switch paints the new project, not the
  one the tab opened on.
- The rail reads the system prompt pick and the style mark in one request, and
  an answer that started before a repaint is dropped, so a pick made meanwhile
  is not overwritten by a stale read.
