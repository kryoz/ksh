// full is the payload behind a chip: the chip shows one line, the modal shows
// the whole of it. Nothing of a long result goes into the DOM, so it costs no
// layout until it is opened.
const full = new Map();
// chipKeys pairs a tool call id with its payload key, so a replayed activity
// artifact can attach its stream to the chip whose modal shows it.
const chipKeys = new Map();
let payloadSeq = 0;

function payload(title, args, name) {
  const key = "p" + (++payloadSeq);
  full.set(key, {
    title: title, args: args || "", tool: name || "", live: "", result: "", isErr: false,
  });
  return key;
}

function icon(kind) {
  const ns = "http://www.w3.org/2000/svg";
  const svg = document.createElementNS(ns, "svg");
  svg.setAttribute("viewBox", "0 0 24 24");
  svg.setAttribute("fill", "none");
  svg.setAttribute("stroke", "currentColor");
  svg.setAttribute("stroke-width", "2");
  svg.setAttribute("stroke-linecap", "round");
  svg.setAttribute("stroke-linejoin", "round");
  const path = document.createElementNS(ns, "path");
  path.setAttribute("d", ICONS[kind] || ICONS.tool);
  svg.appendChild(path);
  return svg;
}

// brief is the one line that describes a tool call: the field the user reads for
// this tool - the command for bash, the path for file tools, the pattern for
// search. It rides the chip title and the modal head, not the chip face.
// Arguments that are not a readable object fall back to their raw text.
function brief(name, argsText) {
  const raw = String(argsText || "");
  const args = argsOf(raw);
  if (!args) return oneLine(raw);
  const field = (key) => (typeof args[key] === "string" ? args[key] : "");
  const joined = () => {
    let text = field("pattern");
    if (field("path")) text += " in " + field("path");
    if (field("glob")) text += " (" + field("glob") + ")";
    return text || raw;
  };
  switch (name) {
    case "bash":
      return oneLine(field("command") || raw);
    case "grep":
    case "find":
      return oneLine(joined());
    case "read":
    case "write":
    case "edit":
    case "replace_match":
    case "insert":
    case "undo_last_change":
    case "lsp_diagnostics":
      return oneLine(field("path") || raw);
    case "web_search":
      return oneLine(field("query") || raw);
    case "web_fetch":
      return oneLine(field("url") || raw);
    case "research":
      return oneLine(field("goal") || raw);
    case "memory_search":
      return oneLine(field("query") || raw);
    case "memory_get":
      return oneLine(field("id") || raw);
    case "memory_propose":
      return oneLine(field("title") || field("claim") || raw);
    case "recall":
      return oneLine(field("query") || raw);
    default:
      return oneLine(raw);
  }
}

function oneLine(text) {
  return String(text || "").replace(/\s+/g, " ").trim();
}

// argsOf is the parsed arguments of a call, or null when they are not an object.
// A call the model is still writing is not valid JSON, so the parse falls back to
// the fields that have arrived closed: the chip shows the path of a write while
// the write is still growing.
function argsOf(text) {
  const raw = String(text || "");
  try {
    const args = JSON.parse(raw);
    return args && typeof args === "object" ? args : null;
  } catch (e) {
    return partialArgs(raw);
  }
}

// partialArgs reads the closed string fields out of an open JSON document. A
// value that has not reached its closing quote is not a field yet, so it is
// left out rather than shown half-written.
function partialArgs(text) {
  const out = {};
  const open = /"([A-Za-z0-9_]+)"[ \t]*:[ \t]*"((?:[^"\\]|\\.)*)"/g;
  let hit = open.exec(text);
  while (hit) {
    if (out[hit[1]] === undefined) out[hit[1]] = unquote(hit[2]);
    hit = open.exec(text);
  }
  return Object.keys(out).length ? out : null;
}

// unquote resolves the escapes of a JSON string body; a body cut mid-escape
// stays as it arrived.
function unquote(body) {
  try {
    return JSON.parse('"' + body + '"');
  } catch (e) {
    return body;
  }
}

// baseName is the last segment of a path: the chip face carries the file name,
// the full path stays in the title.
function baseName(path) {
  const clean = String(path || "").replace(/\/+$/, "");
  return clean.split("/").pop() || "";
}

function sizeText(size) {
  const n = Number(size) || 0;
  if (n >= 1024 * 1024) return (n / 1048576).toFixed(1) + " MB";
  if (n >= 1024) return (n / 1024).toFixed(1) + " KB";
  return n + " B";
}

function prettyJSON(text) {
  try {
    return JSON.stringify(JSON.parse(text), null, 2);
  } catch (e) {
    return text;
  }
}

// strip is the row chips stack into: the thinking chip and every tool call of a
// run share one line and wrap, so a turn costs one row of the transcript instead
// of one block each. The row lives until the model answers. A page of the history
// built above the transcript stacks its chips in a strip of that box, named by
// into, so the row it joins is the one the page already holds.
function strip(into) {
  if (stripEl) return stripEl;
  const node = document.createElement("div");
  node.className = "strip";
  (into || transcript()).appendChild(node);
  stripEl = node;
  thinkChip = null;
  return node;
}

// breakStrip ends the chip row, so the next chip opens a new one.
function breakStrip() {
  stripEl = null;
  thinkChip = null;
}

// chip is one compact pill: an icon, a size, and the click that opens the payload
// behind it. The face carries a mark and a size only; a label goes on it for the
// tools whose name the user reads off the row, and the full description rides the
// title attribute. The type is the color class of the tool family. The row it
// lands on is the open strip of the transcript, or the box a caller names: the
// work of a child run stacks its chips in its own box.
function chip(kind, title, key, label, type, into) {
  // The page follows the tail only while the reader stands on it: a call that
  // opens while they read above does not move the page.
  const stick = atBottom();
  const node = document.createElement("button");
  node.type = "button";
  let base = "chip" + (type ? " " + type : "");
  let markCls = "";
  let started = 0;
  let labeled = false;
  node.className = base;
  node.title = title;
  const iconEl = icon(kind);
  let iconKind = kind;
  node.appendChild(iconEl);
  const state = document.createElement("span");
  state.className = "state";
  node.appendChild(state);
  node.onclick = () => openDetail(key);
  (into || strip()).appendChild(node);
  // Anything that lands on the row after the reasoning chip closes that chip:
  // the next reasoning delta opens a new one, so the segments of a run keep the
  // order the model produced them in.
  thinkChip = null;
  if (stick) scrollDown();

  let labelEl = null;
  if (label) addLabel(label);

  function addLabel(text) {
    labelEl = document.createElement("span");
    labelEl.className = "label";
    labelEl.textContent = text;
    node.insertBefore(labelEl, state);
    // The class of a growing chip rides paint, not the node: mark and type
    // rebuild the class list and must not drop it.
    labeled = true;
    paint();
  }

  function paint() {
    node.className = base + (labeled ? " labeled" : "") + (markCls ? " " + markCls : "");
  }

  return {
    node: node,
    state: state,
    key: key,
    // sub is the transcript block of a child run: the box its live stream grows
    // into, opened by the head line of the stream and kept on the chip.
    sub: null,
    // mark is the state class of the chip. The color of the tool family rides
    // under it, so a call that starts, ends or stops keeps its own hue.
    mark(cls) {
      markCls = cls;
      // The running mark opens the clock of the call: a run that outlives the
      // slow bound starts to breathe, and the reader sees the tool is working.
      if (cls === "running" && !started) started = Date.now();
      paint();
    },
    // slow is the breathing of a call that runs long. The clock of the run is
    // the chip's own, so a chip that never started running never breathes.
    slow(on) {
      node.classList.toggle("slow", !!on && started > 0);
    },
    runningSince() {
      return started;
    },
    // type is the color group of the call. The arguments can name it after the
    // chip opened, so a plan call that closes tasks turns green with them.
    type(cls) {
      base = "chip" + (cls ? " " + cls : "");
      paint();
    },
    // setIcon swaps the mark when the arguments name a different kind than the
    // chip opened with: a read whose path has not arrived yet opens as a file
    // and becomes a skill once the path names SKILL.md.
    setIcon(next) {
      if (!next || next === iconKind || !ICONS[next]) return;
      iconKind = next;
      iconEl.firstChild.setAttribute("d", ICONS[next]);
    },
    grow(chunk) {
      const data = full.get(key);
      if (!data) return;
      data.result += chunk;
      state.textContent = sizeText(data.result.length);
    },
    live(chunk) {
      const data = full.get(key);
      if (!data) return;
      data.live += chunk;
      state.textContent = sizeText(data.live.length);
    },
    done(content, isErr) {
      const data = full.get(key);
      if (data) { data.result = content; data.isErr = !!isErr; }
      state.textContent = sizeText(String(content || "").length);
      this.mark(isErr ? "error" : "");
    },
    // setLabel puts the file name on the face and opens the slot for a chip that
    // started without one: the name of a write arrives with its arguments.
    setLabel(text) {
      if (!text) return;
      if (labelEl) { labelEl.textContent = text; return; }
      addLabel(text);
    },
    // form is the chip of a call the model is writing: the face follows the
    // arguments as far as they have arrived, and the size counts the arguments.
    form(name, argsText, bytes) {
      const data = full.get(key);
      if (data) data.args = argsText;
      const face = faceOf(name, argsText);
      node.title = face.title;
      this.setLabel(face.label);
      this.type(chipColor(name, argsText));
      this.setIcon(chipMark(name, argsText));
      state.textContent = sizeText(Number(bytes) || 0);
      this.mark("forming");
    },
    // settle is the call starting: the arguments are the settled ones, the
    // breathing stops, and the size of the running call takes the face.
    settle(name, argsText) {
      const data = full.get(key);
      if (data) data.args = argsText;
      const face = faceOf(name, argsText);
      node.title = face.title;
      this.setLabel(face.label);
      this.type(chipColor(name, argsText));
      this.setIcon(chipMark(name, argsText));
      // The size of the arguments stays on the face: a call that starts must not
      // lose the volume the reader watched grow, and the result takes it over.
      state.textContent = sizeText(String(argsText || "").length);
      this.mark("running");
    },
    // cancel is a call the model wrote and never ran.
    cancel() {
      this.mark("cancelled");
      state.textContent = "not run";
    },
  };
}

// toolChip is the mark of a call: the tool icon, the file name for a file tool,
// and the running state on the border. The command of a bash call is not written
// on the face: it opens on click. A replayed call carries its arguments as a
// decoded object and a live one as text, so the object is turned into text here:
// the face reads the arguments as a string, and String() of an object is a shape.
function toolChip(id, name, args, into) {
  const argsText = typeof args === "string" ? args : (args ? JSON.stringify(args) : "");
  const face = faceOf(name, argsText);
  // A tool the page does not list is an MCP call: its own mark and family,
  // so it does not read as a plain unknown tool. A read of a skill file takes the
  // mark of the format: the chip says a procedure was picked, not a file.
  const mark = chipMark(name, argsText);
  const made = chip(mark || "plug", face.title, payload(face.title, argsText, name),
    face.label, mark ? chipColor(name, argsText) : "mcp", into);
  if (id) chipKeys.set(id, made.key);
  made.mark("running");

  return made;
}

// chipMark is the icon of a call: a read of a skill file takes the skill mark,
// every other call its tool mark. A forming chip opens before its path has
// arrived, so form and settle re-ask it as the arguments grow.
function chipMark(name, argsText) {
  return skillOf(name, argsText) ? "cap" : TOOL_ICON[name];
}

// skillOf is the skill a call reads, named the way the catalog names it: a read
// whose path ends with the one file of the format. The file name is the whole
// test, so a skill is recognized under every root it may sit in.
function skillOf(name, argsText) {
  if (name !== "read") return "";
  const args = argsOf(argsText);
  const path = args && typeof args.path === "string" ? args.path : "";
  if (baseName(path) !== "SKILL.md") return "";
  const parts = path.replace(/\/+$/, "").split("/");

  return parts.length > 1 ? parts[parts.length - 2] : "";
}

// faceOf is the face of a call chip: the title line and the label, read off the
// tool name and the arguments as far as they have arrived. A skill read is named
// by the skill and not by the file every skill shares.
function faceOf(name, argsText) {
  const tool = name || "tool";
  const args = argsOf(argsText);
  const skill = skillOf(tool, argsText);
  return {
    title: (skill ? "skill " + skill : tool) + " " + brief(tool, argsText),
    label: skill || (FILE_TOOL[tool] ? baseName((args && args.path) || "") : (TOOL_ICON[tool] ? "" : tool)),
  };
}
