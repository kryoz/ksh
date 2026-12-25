# Changelog

## Unreleased

### Added

- Agent Client Protocol (ACP) v1 as a third transport: `ksh acp` serves an
  editor (Zed, JetBrains) over stdin/stdout with session creation from `cwd`,
  streamed text, reasoning and tool calls, cancellation and a permission gate
  over the mutating tools.
- `app.Options.ToolDecorator` wraps every tool of a project; the ACP gate uses
  it and keeps the tool schemas of the cached prefix unchanged.

### Changed

- `prompt` accepts a message that is an image attachment alone.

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
