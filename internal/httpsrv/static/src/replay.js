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
      const entry = block(m.role, m.role, { ts: m.ts, text: () => m.content }, into);
      // An answer is markdown, a prompt is text: the same split the TUI keeps.
      if (m.role === "assistant") mdRender(entry.body, m.content);
      else render(entry.body, m.content);
      imageTags(entry.body, images);
    }
    calls.forEach((call) => {
      cards.set(call.id, toolChip(call.id, call.name, call.args, strip(into)));
    });
  });
}
