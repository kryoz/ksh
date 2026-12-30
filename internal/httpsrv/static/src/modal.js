// openDetail is the click target of a chip: the chip carries a mark the user
// scans, the modal carries the args, the live output and the result in full.
let modalKey = null;

// EDIT_TOOLS are the calls whose result is a status prose plus a served diff: the
// modal draws the result as the diff the harness served, the way the TUI does.
const EDIT_TOOLS = {
  write: true,
  edit: true,
  replace_match: true,
  insert: true,
  undo_last_change: true,
};

// MAX_ROWS is the ceiling of a result drawn row by row: the gutter costs a node
// per row, and a result of a megabyte must not pay for it.
const MAX_ROWS = 2000;

// ROW_SEP is the bar the harness puts between the anchor of a served row and its
// text. The page keeps it as a literal, so the sheet ships ASCII only.
const ROW_SEP = "│";

function openDetail(key) {
  modalKey = key;
  // The tools of the session picker belong to that view alone.
  $("sessionsDeleteAll").hidden = true;
  $("modal").classList.remove("wide");
  buildModal();
  $("modal").showModal();
}

// openPanel opens the one dialog with a title and a builder: a panel of the page -
// the memory review, the skills of the project - draws itself into it.
function openPanel(title, build, opts) {
  $("sessionsDeleteAll").hidden = true;
  $("modalTitle").textContent = title;
  $("modal").classList.toggle("wide", !!(opts && opts.wide));

  const body = $("modalBody");
  body.textContent = "";
  build(body);
  $("modal").showModal();
}

// buildModal fills the modal from the data a chip carries: the args, the live
// output, the result. The output of a child run is a stream of events, not a
// text, so it draws the blocks of the run; every other tool keeps the plain
// form. The args of an edit call are folded away once its result is in: the
// served rows of the result carry the change with the lines the harness served.
function buildModal() {
  const data = full.get(modalKey);
  if (!data) return;
  const body = $("modalBody");
  body.textContent = "";
  // panel is one block of the modal: a head that names it and says how much it
  // holds, the text under it. A folded panel opens as a summary, so the block
  // hides itself until the reader asks for it.
  const panel = (title, node, opts) => {
    if (!node) return;
    const o = opts || {};
    const box = document.createElement(o.fold ? "details" : "div");
    box.className = "panel";
    const head = document.createElement(o.fold ? "summary" : "h4");
    const name = document.createElement("span");
    name.className = "name";
    name.textContent = title;
    head.appendChild(name);
    if (o.meta) {
      const meta = document.createElement("i");
      meta.className = "meta";
      meta.textContent = o.meta;
      head.appendChild(meta);
    }
    box.appendChild(head);
    box.appendChild(node);
    box.open = !o.fold;
    body.appendChild(box);
  };
  const isEdit = !!EDIT_TOOLS[data.tool];
  const isErr = !!data.isErr;
  const argText = argsText(data.tool, data.args);
  panel("args", textNode(argText), {
    fold: isEdit && !!data.result,
    meta: metaOf(argText),
  });
  const isRun = subHead(data.live);
  panel("output", isRun ? subagentPanel(data.live) : rowsBox(data.live, isErr),
    isRun ? null : { meta: metaOf(data.live) });
  panel("result", isEdit ? editBox(data.result, isErr) : rowsBox(data.result, isErr),
    { meta: metaOf(data.result) });
  if (!body.childNodes.length) panel("result", textNode("(empty)"));
  $("modalTitle").textContent = data.title;
}

// refreshModal keeps an open modal of a running call current: a subagent at
// work is worth watching while it works, not only after it settles.
function refreshModal() {
  if (modalKey && $("modal").open) buildModal();
}

// metaOf is the size line of a block: how much text it carries, in the head.
function metaOf(text) {
  const s = String(text || "");
  if (!s) return "";
  return sizeText(s.length) + " · " + s.split("\n").length + " lines";
}

// argsText is the text of the args block: the command of a bash call, since the
// command is what the reader came for, and the JSON of every other call.
function argsText(tool, raw) {
  if (tool === "bash") {
    const args = argsOf(raw);
    if (args && typeof args.command === "string" && args.command) return args.command;
  }
  return prettyJSON(raw);
}

function textNode(text) {
  if (!text) return null;
  const pre = document.createElement("pre");
  pre.className = "plain";
  pre.textContent = text;
  return pre;
}

// rowsBox draws tool text the way the TUI paints it: a row the harness served
// gets its number and its anchor in the gutter, and a row of a diff takes the
// hue of its marker. Text the harness never served prints whole, with no gutter.
function rowsBox(text, isErr) {
  const s = String(text || "");
  if (!s) return null;
  const lines = s.split("\n");
  if (lines.length > MAX_ROWS) return textNode(s);
  const box = document.createElement("div");
  box.className = "rows";
  const width = numberWidth(lines);
  for (const line of lines) box.appendChild(rowBox(line, width, isErr));
  return box;
}

// rowBox is one row of the box: the columns of a served row, or the whole line
// of text the harness did not serve.
function rowBox(line, width, isErr) {
  const row = servedRow(line);
  const el = document.createElement("div");
  const text = document.createElement("span");
  text.className = "txt";
  if (!row) {
    el.className = "row plain" + (isErr ? " err" : "");
    text.textContent = line;
    el.appendChild(text);
    return el;
  }
  // A row of a diff keeps the hue of its marker; a row of a call that failed
  // takes the hue of the failure, the way the TUI colors a failed edit.
  const kind = row.marker === "+" ? " add" : row.marker === "-" ? " del"
    : isErr ? " err" : "";
  el.className = "row" + kind;
  const no = document.createElement("span");
  no.className = "no";
  no.textContent = (row.marker || " ") + row.number.padStart(width, " ") + row.sep;
  const anchor = document.createElement("span");
  anchor.className = "anchor";
  anchor.textContent = row.anchor + ROW_SEP;
  text.textContent = row.content;
  el.appendChild(no);
  el.appendChild(anchor);
  el.appendChild(text);
  return el;
}

// servedRow cuts a row the harness served into its columns: the marker of a
// diff, the line number, the anchor, the text. Command output and prose do not
// parse, so they stay text and gain no gutter.
function servedRow(line) {
  let body = String(line || "");
  let marker = "";
  const head = body.charAt(0);
  if (head === "+" || head === "-" || head === " ") {
    marker = head;
    body = body.slice(1);
  }
  const digits = /^[0-9]+/.exec(body);
  if (!digits) return null;
  body = body.slice(digits[0].length);
  const sep = body.charAt(0);
  if (sep !== ":" && sep !== "-") return null;
  body = body.slice(1);
  const anchor = body.slice(0, 5);
  if (!/^[a-z]{5}$/.test(anchor)) return null;
  body = body.slice(5);
  if (!body.startsWith(ROW_SEP)) return null;
  return { marker: marker, number: digits[0], sep: sep, anchor: anchor, content: body.slice(1) };
}

// numberWidth is the cell of the number column over a block of rows: the widest
// number sets it, so every row starts its text at the same column.
function numberWidth(lines) {
  let width = 0;
  for (const line of lines) {
    const row = servedRow(line);
    if (row && row.number.length > width) width = row.number.length;
  }
  return width;
}

// editBox draws the result of an edit call: the status prose on its head line,
// the rows the harness served under it. The parting is the one the TUI makes:
// the first blank line separates the prose from the diff.
function editBox(text, isErr) {
  const s = String(text || "");
  if (!s) return null;
  const lines = s.split("\n");
  const cut = lines.findIndex((line) => line.trim() === "");
  const prose = lines.slice(0, cut < 0 ? lines.length : cut).join(" ").trim();
  const box = document.createElement("div");
  box.className = "edit";
  if (prose) {
    const head = document.createElement("div");
    head.className = "prose" + (isErr ? " err" : "");
    head.textContent = prose;
    box.appendChild(head);
  }
  const rows = rowsBox((cut < 0 ? [] : lines.slice(cut + 1)).join("\n"), isErr);
  if (rows) box.appendChild(rows);
  return box;
}
