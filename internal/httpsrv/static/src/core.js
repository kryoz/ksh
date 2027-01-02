"use strict";
// token is handed to the page in the URL the server prints: EventSource cannot
// set a header, so the same token rides the query string.
const token = new URLSearchParams(location.search).get("token") || "";

// project is the directory this window works on. The server runs many projects,
// so a window names the one it addresses: the URL the page was opened with carries
// it, and a reload opens on the same project.
const projectParam = new URLSearchParams(location.search).get("project") || "";
// newWindowParam marks a window that was opened as a new agent. Such a window
// opens on the project picker: a window that lands on the project of the window
// that opened it is a second pair of eyes on the session being worked on there,
// and the address of a window is the only thing that tells the two apart.
const newWindowParam = new URLSearchParams(location.search).get("new") === "1";
// boardMode switches the same page to the process-wide tasks board: the client
// project chrome stays in the DOM but is hidden, and only board code runs.
const boardMode = new URLSearchParams(location.search).get("view") === "tasks";
// task and session name a task session opened in a new window: the handoff
// rides the URL, so it survives window.open, which does not inherit the
// opener's sessionStorage. session is the exact session to resume.
const taskParam = new URLSearchParams(location.search).get("task") || "";
const taskSessionParam = new URLSearchParams(location.search).get("session") || "";
const $ = (id) => document.getElementById(id);
const transcript = () => $("transcript");
// Icons are inline SVG: the page ships no font and no glyph, so every mark a
// chip carries is drawn. Paths are stroke-only on a 24x24 grid.
const ICONS = {
  tool: "M3 21l7-7m0 0l8-8a2.8 2.8 0 1 0-4-4l-8 8m4 4l-4 4-3-3 4-4",
  // A ticket with a stub and a plus: promoting the working session into a task.
  ticket: "M3 6h18v12H3zM8 6v12M14 10v4M12 12h4",
  hammer: "M9 4l8 8-2 2-8-8zM12 9l-8 8",
  terminal: "M4 17l6-5-6-5M12 19h8",
  file: "M14 3v5h5M6 3h8l5 5v13H6z",
  search: "M11 19a8 8 0 1 0 0-16 8 8 0 0 0 0 16zM21 21l-4.3-4.3",
  pencil: "M4 20h4L20 8l-4-4L4 16v4z",
  globe: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM3 12h18M12 3c2.5 3 2.5 15 0 18M12 3c-2.5 3-2.5 15 0 18",
  list: "M8 6h13M8 12h13M8 18h13M3.5 6h.01M3.5 12h.01M3.5 18h.01",
  brain: "M9 3a3 3 0 0 0-3 3 3 3 0 0 0-1 5 3 3 0 0 0 2 5 3 3 0 0 0 3 2zM15 3a3 3 0 0 1 3 3 3 3 0 0 1 1 5 3 3 0 0 1-2 5 3 3 0 0 1-3 2z",
  plug: "M9 7V3M15 7V3M7 7h10v3a5 5 0 0 1-5 5 5 5 0 0 1-5-5zM12 15v6",
  spark: "M10 4l1.6 4.4L16 10l-4.4 1.6L10 16l-1.6-4.4L4 10l4.4-1.6zM17 13l.9 2.1L20 16l-2.1.9L17 19l-.9-2.1L14 16l2.1-.9z",
  shield: "M12 3l7 3v5c0 4.5-3 8-7 10-4-2-7-5.5-7-10V6zM9 12l2 2 4-4",
  // The stone face of the restrained change style: the shield it replaces is
  // the mark of the approval gate, and one glyph cannot name both.
  stone: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM9 10h.01M15 10h.01M9 15h6",
  check: "M4 12l5 5L20 6",
  drop: "M6 6l12 12M18 6L6 18",
  run: "M8 5l11 7-11 7z",
  send: "M22 2L11 13M22 2l-7 20-4-9-9-4 20-7z",
  stop: "M7 7h10v10H7z",
  circle: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18z",
  close: "M6 6l12 12M18 6L6 18",
  clip: "M20.5 11.5l-8 8a4.6 4.6 0 0 1-6.5-6.5l8-8a3.2 3.2 0 0 1 4.5 4.5l-8 8a1.8 1.8 0 0 1-2.5-2.5l7-7",
  copy: "M11 9h9a2 2 0 0 1 2 2v9a2 2 0 0 1-2 2h-9a2 2 0 0 1-2-2v-9a2 2 0 0 1 2-2zM5 15H4a2 2 0 0 1-2-2V4a2 2 0 0 1 2-2h9a2 2 0 0 1 2 2v1",
  fork: "M7 4a2 2 0 1 0 0 4 2 2 0 0 0 0-4zM17 16a2 2 0 1 0 0 4 2 2 0 0 0 0-4zM7 6v4a4 4 0 0 0 4 4h4",
  trash: "M4 7h16M9 7V4h6v3M6.5 7l1 13h9l1-13M10 11v6M14 11v6",
  sun: "M12 17a5 5 0 1 0 0-10 5 5 0 0 0 0 10zM12 2v2M12 20v2M2 12h2M20 12h2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M19.1 4.9l-1.4 1.4M6.3 17.7l-1.4 1.4",
  moon: "M20.5 14.5A8.5 8.5 0 1 1 9.5 3.5a7 7 0 0 0 11 11z",
  eye: "M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7zM12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6z",
  auto: "M12 21a9 9 0 1 0 0-18 9 9 0 0 0 0 18zM12 3v18M12 3a9 9 0 0 1 0 18",
  folder: "M3 6h6l2 2h10v11H3z",
  // The git branch mark, drawn on the 24x24 grid the rest of the set uses: two nodes
  // on a trunk and a third node curving into it, the shape a nerd-font terminal names
  // as the branch glyph. The page ships no font, so the mark is a path and not a glyph
  // a reader would need a font file to see.
  branch: "M7 9v6M7 9a3 3 0 1 1 0-6 3 3 0 0 1 0 6zM7 21a3 3 0 1 1 0-6 3 3 0 0 1 0 6zM17 9a3 3 0 1 1 0-6 3 3 0 0 1 0 6zM17 9c0 3-3 4-10 4",
  // The diff mark: two arrows exchanging, one way in, one way out.
  diff: "M4 7h13M13 3l4 4-4 4M20 17H7M11 13l-4 4 4 4",
  tab: "M9 9h11v11H9zM4 15V4h11",
  plus: "M12 5v14M5 12h14",
  // Six round dots on the 24x24 icon grid: the canonical mark of a draggable task.
  grip: "M9 6h.01M9 12h.01M9 18h.01M15 6h.01M15 12h.01M15 18h.01",
  book: "M12 6C9.8 4.6 6.6 4 4 4v13c2.6 0 5.8.6 8 2 2.2-1.4 5.4-2 8-2V4c-2.6 0-5.8.6-8 2zM12 6v13",
  // The skill mark: a graduation cap, knowledge rather than a file, so a
  // picked skill does not read as a plain read.
  cap: "M22 10v6M2 10l10-5 10 5-10 5zM6 12.5V16c0 1.7 2.7 3 6 3s6-1.3 6-3v-3.5",
  history: "M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8M3 3v5h5M12 7v5l4 2",
  reset: "M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8M3 3v5h5",
  bug: "M8 8a4 4 0 0 1 4-4h1a4 4 0 0 1 4 4v3a4.5 4.5 0 0 1-9 0zM12 8v9M3.5 10h2.5M18 10h2.5M4 17l2.5-1.5M17.5 15.5L20 17M5.5 4.5L8 6.5M18.5 4.5L16 6.5",
  up: "M12 19V5M5 12l7-7 7 7",
  panel: "M11 9l-3 3 3 3M17 9l-3 3 3 3",
  menu: "M4 6h16M4 12h16M4 18h16",
  gear: "M12 15a3 3 0 1 0 0-6 3 3 0 0 0 0 6zM19.4 15a1.65 1.65 0 0 0 .33 1.82l.06.06a2 2 0 0 1 0 2.83 2 2 0 0 1-2.83 0l-.06-.06a1.65 1.65 0 0 0-1.82-.33 1.65 1.65 0 0 0-1 1.51V21a2 2 0 0 1-2 2 2 2 0 0 1-2-2v-.09A1.65 1.65 0 0 0 9 19.4a1.65 1.65 0 0 0-1.82.33l-.06.06a2 2 0 0 1-2.83 0 2 2 0 0 1 0-2.83l.06-.06a1.65 1.65 0 0 0 .33-1.82 1.65 1.65 0 0 0-1.51-1H3a2 2 0 0 1-2-2 2 2 0 0 1 2-2h.09A1.65 1.65 0 0 0 4.6 9a1.65 1.65 0 0 0-.33-1.82l-.06-.06a2 2 0 0 1 0-2.83 2 2 0 0 1 2.83 0l.06.06a1.65 1.65 0 0 0 1.82.33H9a1.65 1.65 0 0 0 1-1.51V3a2 2 0 0 1 2-2 2 2 0 0 1 2 2v.09a1.65 1.65 0 0 0 1 1.51 1.65 1.65 0 0 0 1.82-.33l.06-.06a2 2 0 0 1 2.83 0 2 2 0 0 1 0 2.83l-.06.06a1.65 1.65 0 0 0-.33 1.82V9a1.65 1.65 0 0 0 1.51 1H21a2 2 0 0 1 2 2 2 2 0 0 1-2 2h-.09a1.65 1.65 0 0 0-1.51 1z",
}

// TOOL_ICON is the mark of a tool call. A call the page does not know takes the
// hammer, so every chip carries a tool mark.
const TOOL_ICON = {
  bash: "terminal",
  read: "file",
  write: "pencil",
  edit: "pencil",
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
  edit: true,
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
  edit: "edit",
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
// red of a plan being written. A read of a skill file is the skill family: the
// procedure a run followed stands out of the files it read around it.
function chipColor(name, argsText) {
  if (skillOf(name, argsText)) return "skill";
  if (name === "todo" && todoOp(argsText) === "done") return "done";
  return TOOL_COLOR[name] || "";
}

// todoOp is the op of a todo call, read as far as the arguments have arrived.
function todoOp(argsText) {
  const args = argsOf(argsText);
  const op = args && args.op;

  return typeof op === "string" ? op : "";
}
