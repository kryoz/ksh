// A subagent stream is the live activity of a child run: one JSON object per
// line, the shape the harness writes. The head line names the run, and a client
// that reads it draws the work with the blocks of a normal run.
const SUB_HEAD = "head";

// subEvent reads one activity line. A line the stream did not write - the output
// of any other tool - is not an event.
function subEvent(line) {
  const text = String(line || "").trim();
  if (!text.startsWith("{")) return null;
  let data = null;
  try {
    data = JSON.parse(text);
  } catch (err) {
    return null;
  }

  return data && data.kind ? data : null;
}

// subHead is the head line of a stream, the line a client keys the whole output
// on. A stream that does not open with it is not the work of a child.
function subHead(text) {
  const first = String(text || "").split("\n", 1)[0];
  const event = subEvent(first);

  return event && event.kind === SUB_HEAD ? event : null;
}

// subInit equips a box with the state of a run: the chips of its calls, the ones
// still running, the open chip row, its working note and the tail of an open line.
function subInit(box) {
  box.chips = new Map();
  box.running = new Map();
  box.row = null;
  box.tail = "";
  box.note = null;

  return box;
}

// subBox opens the framed box a child run works in: a block of the conversation
// named by the role, the brief of the run on top, the work growing inside.
function subBox(head) {
  const entry = block("sub", "subagent " + (head.role || "child"));
  const box = subOpen(head);
  entry.body.appendChild(box);

  return box;
}

// subOpen starts the box of a run from its head: the brief rides first, so the
// reader sees the task and the limits before the first call of the run.
function subOpen(head) {
  const box = subInit(mk("div", "sub"));
  const brief = subBrief(head);
  if (brief) box.appendChild(brief);

  return box;
}

// subBrief draws what the head line tells about a run: the task the parent
// asked for, the scope and the report form it was given, the bounds it works
// under and its wall-clock limit. A head with no brief draws nothing: a stream
// from before the brief rode the head says nothing about the task.
function subBrief(head) {
  const facts = [];
  if (head.scope) facts.push("scope: " + head.scope);
  if (head.report_form) facts.push("report: " + head.report_form);
  if (head.bounds) facts.push(head.bounds);
  if (head.timeout_ms > 0) facts.push(limitText(head.timeout_ms));
  const brief = mk("div", "brief");
  if (head.goal) {
    const task = mk("div", "task");
    task.textContent = head.goal;
    brief.appendChild(task);
  }
  if (facts.length) {
    const meta = mk("div", "meta");
    meta.textContent = facts.join(" · ");
    brief.appendChild(meta);
  }

  return brief.childNodes.length ? brief : null;
}

// limitText names a wall-clock bound in the unit it reads best in.
function limitText(ms) {
  if (ms >= 60000 && ms % 60000 === 0) return "limit " + ms / 60000 + " min";
  return "limit " + Math.round(ms / 1000) + " s";
}

// subFeed draws the events one chunk carries. The stream closes every line, and
// a chunk can cut one in half, so the tail of an open line waits for the rest.
// `live` says the chunk is the run at work and not a rebuild of a stream that is
// over: only a live line moves the header, and a modal of a finished run leaves it
// on the numbers of this window's own request.
function subFeed(box, chunk, live) {
  if (!box.chips) subInit(box);
  // The page and the run box each follow their own tail only while the reader
  // stands on it: a stream that lands under a raised reader moves neither.
  const pin = atEdge(box);
  const stick = atBottom();
  box.tail += String(chunk || "");
  const lines = box.tail.split("\n");
  box.tail = lines.pop();
  lines.forEach((line) => subPaint(box, subEvent(line), live));
  if (pin) box.scrollTop = box.scrollHeight;
  if (stick) scrollDown();
}

// subPaint draws one event of a child run. The vocabulary is the transcript's
// own: a call is a chip that opens its modal, the answer of the child is a
// document, and the calls of consecutive turns share one row until the text of
// the child breaks it.
function subPaint(box, ev, live) {
  if (!ev) return;
  // The head names the run for the block title; it is not a block of the run.
  if (ev.kind === "head") return;
  // The request metric of a child turn is a header number, not a block of the run:
  // the child's own share of the model window belongs to the readout beside it.
  if (ev.kind === "ctx") { if (live) showChildCtx(ev); return; }
  if (ev.kind === "call") {
    const key = subCallKey(ev);
    const prior = box.running.get(key);
    if (prior) prior.slow(false);
    const made = toolChip(ev.call_id, ev.name, ev.args, subRow(box));
    box.chips.set(key, made);
    box.running.set(key, made);
    subNote(box, null);
    return;
  }
  if (ev.kind === "result") {
    const key = subCallKey(ev);
    const made = box.chips.get(key);
    if (!made) return;
    box.running.delete(key);
    made.slow(false);
    const content = (ev.is_error ? "error: " : "") + (ev.content || "");
    made.done(content, ev.is_error);
    // The stream clips an answer to its own bound and names the true size: the
    // chip shows that size, so a clipped result does not read as a small one.
    if (ev.bytes > content.length) made.state.textContent = sizeText(ev.bytes);

    return;
  }

  // A turn is the rhythm of the run, not a line to read: it says nothing of its
  // own and breaks no row, so the calls of the next turn keep stacking into the
  // open one. Only the text of the child closes the row, the way an answer does
  // in the transcript, and the chips pack tight across turns.
  if (ev.kind === "turn") return;
  if (ev.kind === "note") {
    subNote(box, ev.text || "", live);

    return;
  }
  subRow(box, null);
  subNote(box, null);
  if (ev.kind === "text") {
    const body = mk("div", "body");
    mdRender(body, ev.text || "");
    box.appendChild(body);

    return;
  }
  box.appendChild(subLine(ev.text || "", "note"));
}

// subNote keeps one line of stream state: the progress notes a child sends while
// it works replace that line instead of stacking up, and real content clears it.
function subNote(box, text, live) {
  if (text === null) {
    if (box.note) box.note.remove();
    box.note = null;

    return;
  }
  const cls = live ? "note live" : "note";
  if (box.note && box.note.parentNode === box) {
    box.note.textContent = text;
    box.note.className = cls;

    return;
  }
  box.note = subLine(text, cls);
  box.appendChild(box.note);
}

// subLine is one short word of the run: a note of the stream.
function subLine(text, cls) {
  const node = mk("div", cls);
  node.textContent = text;

  return node;
}

// subRow is the chip row of a box: calls stack into one line and wrap, the way
// they do in the transcript. The text of the child closes the row, so the next
// call opens a row under it and the box keeps the order of the run.
function subRow(box, open) {
  if (open === null) {
    box.row = null;

    return null;
  }
  if (!box.row) {
    box.row = mk("div", "strip");
    box.appendChild(box.row);
  }

  return box.row;
}

// subCallKey pairs a result with the chip of its call: by the call id, and by
// the tool name when a stream carries no id.
function subCallKey(ev) {
  return ev.call_id || ev.name || "";
}

// subagentPanel is the box a stream lives in, drawn from the whole stream: the
// modal of a running child rebuilds it on every update, so it reads from the
// head. It opens scrolled to the newest block.
function subagentPanel(text) {
  const stream = String(text || "");
  const box = subOpen(subHead(stream) || {});
  subFeed(box, stream.endsWith("\n") ? stream : stream + "\n");

  return box;
}

// plainPanel is the box a text stream grows into: a command that is not a child
// run has no voice to name, so it keeps the bare panel.
function plainPanel() {
  const box = mk("div", "sub plain");
  breakStrip();
  transcript().appendChild(box);

  return box;
}

// subagentGrow routes one chunk of a child run into the block of that run, which
// opens on the head line. The chip of the call stays: the chip is the record of
// the call, the block is the work.
function subagentGrow(card, chunk) {
  const data = full.get(card.key);
  if (!data) return;
  if (!card.sub) {
    const head = subHead(data.live);
    if (!head) return;
    card.sub = subBox(head);
  }
  subFeed(card.sub, chunk, true);
}
