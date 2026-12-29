// replay draws a snapshot: the history is read, so it is written once, not
// streamed. Tool calls keep a chip, the same shape as a live run, and the
// result of a call fills the chip its call opened.
function replay(messages, offset) {
  transcript().textContent = "";
  closeStream();
  breakStrip();
  full.clear();
  cards.clear();
  dropForming();
  historyTop = offset || 0;
  historyGen++;
  drawMessages(messages);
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

// drawMessages lays a page of the history out in the transcript, or in a box the
// caller names when the page is built above what is already on screen. The chips
// of the page stack in the strip of that same box, so a page reads as the rows
// the transcript is made of.
function drawMessages(messages, into) {
  messages.forEach((m) => {
    if (m.role === "system") return;
    if (m.role === "tool") {
      const made = cards.get(m.tool_call_id) || toolChip(m.tool_call_id, m.name || "tool", "", strip(into));
      made.done(m.content || "", false);
      cards.delete(m.tool_call_id);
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
        const entry = block("advisor", "ADVISOR " + adv.severity, { ts: m.ts, entryId: m.entry_id, text: () => m.content }, into);
        render(entry.body, adv.note);
        if (!into && entry.stick) scrollDown();
      } else {
        const entry = block(m.role, m.role, { ts: m.ts, entryId: m.entry_id, text: () => m.content }, into);
        // An answer is markdown, a prompt is text: the same split the TUI keeps.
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
  });
}
