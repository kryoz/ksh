// replay draws a snapshot: the history is read, so it is written once, not
// streamed. Tool calls keep a chip, the same shape as a live run, and the
// result of a call fills the chip its call opened.
function replay(messages, offset, artifacts) {
  transcript().textContent = "";
  closeStream();
  breakStrip();
  full.clear();
  chipKeys.clear();
  cards.clear();
  dropForming();
  historyTop = offset || 0;
  historyGen++;
  drawMessages(messages, null, artifacts);
  // The clear above detached the wait line of a turn still held on the advisor
  // review: put it back at the tail of the fresh history.
  restoreAdvisorWaiting();
  // A window that is not the whole history says what it left above the screen
  // and offers the reader the page that holds it.
  showMore(historyTop);
  hydrateTodo(messages);
  // A snapshot replaces the whole transcript: land on the tail, the
  // position the reader had when the snapshot was asked for.
  scrollDown();
}

// parseAdvisory splits the envelope RenderNote wraps an advisor note in.
// A note delivered as a steer or a follow-up is stored as a plain user
// message, so the replay tells it from a user prompt by the prefix alone,
// the same way the advisor's own delta filter does.
function parseAdvisory(text) {
  if (!text || !text.startsWith("<advisory")) return null;
  const open = text.indexOf(">");
  if (open < 0) return null;
  const m = /severity="([^"]+)"/.exec(text.slice(0, open));
  let note = text.slice(open + 1).trim();
  if (note.endsWith("</advisory>")) note = note.slice(0, -"</advisory>".length).trim();
  if (!note) return null;
  return { severity: m ? m[1] : "nit", note };
}

// drawAdvisorNote puts one reviewer note on screen as its own block, without
// the envelope the model was sent.
function drawAdvisorNote(note, severity, info, into) {
  const entry = block("advisor", "ADVISOR " + (severity || "nit"), info, into);
  render(entry.body, note);
  if (!into && entry.stick) scrollDown();
  return entry;
}

// drawArtifact draws a stored visual block of a turn: a note or a child run's
// activity that must survive a reload without entering the model's history.
function drawArtifact(art, into) {
  if (!art || !art.data) return;
  if (art.kind === "advisor") {
    const note = art.data.note;
    if (!note) return;
    drawAdvisorNote(note, art.data.severity, { ts: art.ts, text: () => note }, into);
    return;
  }
  if (art.kind === "activity") {
    const stream = String(art.data.stream || "");
    const head = subHead(stream);
    if (!head) return;
    const entry = block("sub", "subagent " + (head.role || "child"), null, into);
    const box = subInit(mk("div", "sub"));
    entry.body.appendChild(box);
    const key = art.data.call_id && chipKeys.get(art.data.call_id);
    const data = key && full.get(key);
    if (data) data.live = stream;
    subFeed(box, stream.endsWith("\n") ? stream : stream + "\n");
    if (!into && entry.stick) scrollDown();
  }
}

// drawMessages lays a page of the history out in the transcript, or in a box the
// caller names when the page is built above what is already on screen. The chips
// of the page stack in the strip of that same box, so a page reads as the rows
// the transcript is made of. Artifacts are drawn after the message they follow,
// once its chips exist, the same order a live run draws them in.
function drawMessages(messages, into, artifacts) {
  const byAfter = new Map();
  (artifacts || []).forEach((art) => {
    const key = (art && art.after) || "";
    if (!byAfter.has(key)) byAfter.set(key, []);
    byAfter.get(key).push(art);
  });
  const flush = (key) => {
    const list = byAfter.get(key);
    if (!list) return;
    byAfter.delete(key);
    list.forEach((art) => drawArtifact(art, into));
  };
  flush("");
  messages.forEach((m) => {
    if (m.role === "system") return;
    if (m.role === "tool") {
      const made = cards.get(m.tool_call_id) || toolChip(m.tool_call_id, m.name || "tool", "", strip(into));
      made.done(m.content || "", false);
      cards.delete(m.tool_call_id);
      flush(m.entry_id || "");
      return;
    }
    const images = m.images || [];
    const calls = m.tool_calls || [];
    // A live run opens an answer block on the first delta, so a message that only
    // carries calls gets chips and no box: the box is for text, the calls are not.
    if (String(m.content || "").trim() || images.length) {
      const adv = m.role === "user" ? parseAdvisory(m.content || "") : null;
      if (adv) {
        // An advisor note is not the reader's prompt: it gets its own block
        // and shows the note without the envelope the model was sent.
        drawAdvisorNote(adv.note, adv.severity,
          { ts: m.ts, entryId: m.entry_id, text: () => m.content }, into);
      } else {
        const entry = block(m.role, m.role, { ts: m.ts, entryId: m.entry_id, text: () => m.content }, into);
        // An answer is markdown, a prompt is text.
        if (m.role === "assistant") mdRender(entry.body, m.content);
        else render(entry.body, m.content);
        imageTags(entry.body, images);
        // Rendering gives the body its real height, so the bottom block()
        // scrolled to is stale: re-assert it, or a long history ends
        // scrolled at its first rendered message.
        if (!into && entry.stick) scrollDown();
      }
    }
    calls.forEach((call) => {
      cards.set(call.id, toolChip(call.id, call.name, call.args, strip(into)));
    });
    flush(m.entry_id || "");
  });
}
