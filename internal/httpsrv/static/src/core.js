"use strict";
// token is handed to the page in the URL the server prints: EventSource cannot
// set a header, so the same token rides the query string.
const token = new URLSearchParams(location.search).get("token") || "";
const $ = (id) => document.getElementById(id);
const transcript = () => $("transcript");
// Icons are inline SVG: the page ships no font and no glyph, so every mark a
// chip carries is drawn. Paths are stroke-only on a 24x24 grid.
const ICONS = {
  tool: "M3 21l7-7m0 0l8-8a2.8 2.8 0 1 0-4-4l-8 8m4 4l-4 4-3-3 4-4",
  hammer: "M9 4l8 8-2 2-8-8zM12 9l-8 8",
  terminal: "M4 17l6-5-6-5M12 19h8",
  file: "M14 3v5h5M6 3h8l5 5v13H6z",
  search: "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16zM21 21l-4.3-4.3",
  pencil: "M4 20h4L20 8l-4-4L4 16v4z",
  globe: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM3 12h18M12 3c2.5 3 2.5 15 0 18M12 3c-2.5 3-2.5 15 0 18",
  list: "M8 6h13M8 12h13M8 18h13M3.5 6h.01M3.5 12h.01M3.5 18h.01",
  brain: "M9 3a3 3 0 0 0-3 3 3 3 0 0 0-1 5 3 3 0 0 0 2 5 3 3 0 0 0 3 2zM15 3a3 3 0 0 1 3 3 3 3 0 0 1 1 5 3 3 0 0 1-2 5 3 3 0 0 1-3 2z",
  plug: "M9 7V3M15 7V3M7 7h10v3a5 5 0 0 1-5 5 5 5 0 0 1-5-5zM12 15v6",
  check: "M4 12l5 5L20 6",
  drop: "M6 6l12 12M18 6L6 18",
  run: "M8 5l11 7-11 7z",
  send: "M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z",
  stop: "M7 7h10v10H7z",
  circle: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z",
  close: "M6 6l12 12M18 6L6 18",
  clip: "M20.5 11.5l-8 8a4.6 4.6 0 0 1-6.5-6.5l8-8a3.2 3.2 0 0 1 4.5 4.5l-8 8a1.8 1.8 0 0 1-2.5-2.5l7-7",
  copy: "M11 9h9a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2zM5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1",
  trash: "M4 7h16M9 7V4h6v3M6.5 7l1 13h9l1-13M10 11v6M14 11v6",
  sun: "M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M19.1 4.9l-1.4 1.4M6.3 17.7l-1.4 1.4",
  moon: "M20.5 14.5A8.5 8.5 0 1 1 9.5 3.5a7 7 0 0 0 11 11z",
  auto: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 3v18M12 3a9 9 0 0 1 0 18",
  folder: "M3 6h6l2 2h10v11H3z",
  up: "M12 19V5M5 12l7-7 7 7",
  gear: "M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z",
}

// TOOL_ICON is the mark of a tool call. A call the page does not know takes the
// hammer, so every chip carries a tool mark.
const TOOL_ICON = {
  bash: "terminal",
  read: "file",
  write: "pencil",
  replace: "pencil",
  replace_match: "pencil",
  insert: "pencil",
  undo_last_change: "pencil",
  grep: "search",
  find: "search",
  research: "search",
  lsp_diagnostics: "search",
  web_search: "globe",
  web_fetch: "globe",
  todo: "list",
  memory_search: "brain",
  memory_get: "brain",
  memory_propose: "brain",
  recall: "brain"
};

// FILE_TOOL is the set of calls whose chip carries the file name on its face.
const FILE_TOOL = {
  read: true,
  write: true,
  replace: true,
  replace_match: true,
  insert: true,
  undo_last_change: true,
  lsp_diagnostics: true,
};

// TOOL_COLOR is the color group of a call: the tool family names the hue of its
// chip, so a run of calls reads as a sequence of kinds. A tool the page does not
// know keeps the plain border of an unknown call.
const TOOL_COLOR = {
  bash: "term",
  read: "read",
  grep: "search",
  find: "search",
  lsp_diagnostics: "search",
  research: "child",
  write: "edit",
  replace: "edit",
  replace_match: "edit",
  insert: "edit",
  undo_last_change: "edit",
  web_search: "web",
  web_fetch: "web",
  todo: "plan",
  memory_search: "memory",
  memory_get: "memory",
  memory_propose: "memory",
  recall: "memory"
};

// chipColor is the color group of one call. The todo tool names its own hue by
// the op its arguments carry: a call that closes tasks is a green mark, not the
// red of a plan being written.
function chipColor(name, argsText) {
  if (name === "todo" && todoOp(argsText) === "done") return "done";
  return TOOL_COLOR[name] || "";
}

// todoOp is the op of a todo call, read as far as the arguments have arrived.
function todoOp(argsText) {
  const args = argsOf(argsText);
  const op = args && args.op;

  return typeof op === "string" ? op : "";
}
