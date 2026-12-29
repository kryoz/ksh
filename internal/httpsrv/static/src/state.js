let seq = 0;
let slash = [];
// running is the agent's state, kept for the controls that must not act during
// a turn: switching a session mid-turn is refused by the server.
let running = false;
// sessions is the list the picker last showed, so "/resume <number>" resolves
// against the rows the user saw and not against a list that has moved.
let sessions = [];
// HISTORY_WINDOW is how many messages of a session go on screen: the tail is
// what a reader arrived for, and a session with images is a snapshot of megabytes.
const HISTORY_WINDOW = 200;
// historyTop is the offset of the first message on screen, so the page above it
// is one ask away, and loadingMore keeps a walk up the history to one request.
// historyGen counts the reads: a page still on the way when another session is
// opened is dropped, and not put over the conversation that replaced it.
let historyTop = 0;
let loadingMore = false;
let historyGen = 0;

// Streaming is batched: the model writes many deltas per frame, and one DOM
// mutation per delta re-wraps the whole transcript. Deltas pile up and flush on
// the next frame, so the page costs one layout per frame.
const pending = { text: "", thinking: "", order: "" };
let stream = null;
let frame = 0;
// stripEl is the row the chips of one run stack into and thinkChip the reasoning
// chip that is still open: the row lives until the model's answer breaks the run,
// so the calls of a turn gather on one line instead of one block each, while the
// reasoning chip closes as soon as anything else lands after it.
let stripEl = null;
let thinkChip = null;
function command(type, params, id) {
  const body = { id: id || "w" + (++seq), type };
  // Every command names the project this window works on: one server runs many
  // projects, and the answer a window reads must be that project's.
  if (projectRoot) body.project = projectRoot;
  if (params !== undefined) body.params = params;
  return fetch("/command", {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-Ksh-Token": token },
    body: JSON.stringify(body),
  }).then((r) => r.json());
}

// atEdge is the reader standing on the last line of a box: within a line of
// it, so a small addition does not read as a page the reader left.
function atEdge(box) {
  return box.scrollHeight - box.scrollTop - box.clientHeight < 40;
}

function atBottom() {
  return atEdge(transcript());
}

function scrollDown() {
  const box = transcript();
  box.scrollTop = box.scrollHeight;
}

function append(node, text) {
  const last = node.lastChild;
  if (last && last.nodeType === 3) { last.nodeValue += text; return; }
  node.appendChild(document.createTextNode(text));
}

function meta(text, cls) {
  // The page follows the tail only while the reader stands on it: a line that
  // lands while they read above does not move the page.
  const stick = atBottom();
  const node = document.createElement("div");
  node.className = "block meta" + (cls ? " " + cls : "");
  node.textContent = text;
  breakStrip();
  transcript().appendChild(node);
  if (stick) scrollDown();
  return node;
}

// block opens a transcript block of one role. The head of a block the reader
// names carries the time of the message and the mark that copies its text; a
// block that only frames work, a child run, passes no info and keeps the plain
// role line. A page of the history that is built above the transcript is drawn
// into a box of its own, named by into, and lands there as one piece.
function block(role, label, info, into) {
  // The page follows the tail only while the reader stands on it: a block that
  // opens while they read above does not move the page. The sender of a prompt
  // pulls the page down on their own, in userBlock.
  const stick = atBottom();
  const node = document.createElement("div");
  node.className = "block " + role;
  if (label) node.appendChild(blockHead(label, info));
  const body = document.createElement("div");
  body.className = "body";
  node.appendChild(body);
  breakStrip();
  (into || transcript()).appendChild(node);
  if (stick) scrollDown();
  // The caller fills the body after block returns, so the stick decision
  // must travel with the entry: the caller re-asserts the bottom after
  // rendering, when the body has its real height.
  return { node, body, stick };
}

// blockHead is the line over the text of a block: the role, the time the message
// was made and the mark that copies it. info is { ts, text }, and text is read
// at the click, so a block that is still streaming copies what it holds by then.
function blockHead(label, info) {
  const head = mk("div", "head");

  const role = mk("span", "role");
  role.textContent = label;
  head.appendChild(role);

  const at = info && info.ts ? new Date(info.ts) : null;
  if (at && !isNaN(at.getTime())) {
    const time = mk("span", "time");
    time.textContent = clock(at);
    time.title = at.toLocaleString();
    head.appendChild(time);
  }
  if (info && info.entryId) head.appendChild(forkMark(info.entryId));
  if (info && info.text) head.appendChild(copyMark(info.text));

  return head;
}

// copyMark is the button that puts the text of a block on the clipboard. The
// text is the source the message carries and not the rendered document: a code
// block keeps its fences when it leaves the page.
function copyMark(text) {
  const node = mk("button", "copy");
  node.type = "button";
  node.title = "copy the text of this block";
  node.setAttribute("aria-label", "copy the text of this block");
  node.appendChild(icon("copy"));
  node.onclick = () => copyText(text(), node);
  return node;
}

// forkMark rewinds the session to this message: the history after it is
// deleted, not copied into a new session file.
function forkMark(entryId) {
  const node = mk("button", "fork");
  node.type = "button";
  node.title = "fork from this message: delete everything after it";
  node.setAttribute("aria-label", "fork from this message");
  node.appendChild(icon("fork"));
  node.onclick = () => forkFrom(entryId);
  return node;
}

// copyText writes one block to the clipboard and answers on the mark itself: a
// copy that says nothing reads as a copy that did not happen, and a refusal is
// a line of the transcript, because the clipboard is a permission of the page.
function copyText(text, mark) {
  const write = navigator.clipboard && navigator.clipboard.writeText
    ? navigator.clipboard.writeText(text)
    : Promise.reject(new Error("this page has no clipboard"));
  write.then(() => confirmCopy(mark),
    (err) => meta("copy failed: " + ((err && err.message) || err), "error"));
}

// confirmCopy is the moment a copy landed: the mark turns into the check for a
// moment and takes its glyph back, so a second click leaves none of them stuck.
function confirmCopy(mark) {
  const path = mark.querySelector("path");
  path.setAttribute("d", ICONS.check);
  mark.classList.add("ok");
  clearTimeout(mark.timer);
  mark.timer = setTimeout(() => {
    // The glyph is named, not remembered: a second click inside the window
    // would otherwise remember the check and leave the mark on it for good.
    path.setAttribute("d", ICONS.copy);
    mark.classList.remove("ok");
  }, 1200);
}

// clock is the time of a block in the locale of the reader: the hour and the
// minute of today, and the day as well when the message is older, so a resumed
// conversation does not read as one afternoon.
function clock(at) {
  const opts = { hour: "2-digit", minute: "2-digit" };
  if (at.toDateString() !== new Date().toDateString()) {
    opts.month = "short";
    opts.day = "numeric";
  }
  return at.toLocaleTimeString([], opts);
}

// userBlock echoes the prompt the reader just sent: the block a replayed
// conversation draws for the same message, so the prompt on the screen is the
// voice itself and not a note about it.
function userBlock(text) {
  const entry = block("user", "user", { ts: Date.now(), text: () => text });
  render(entry.body, text);
  // The prompt is the reader's own act: it pulls the page to the tail from any height.
  scrollDown();

  return entry.body;
}
