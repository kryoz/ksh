// loadHistory draws the tail of the conversation. The first page is also a probe
// of the history's size: a session longer than the window answers with its head,
// so the tail is asked for in a second read and the head stays off screen.
function loadHistory() {
  return command("get_messages", { offset: 0, limit: HISTORY_WINDOW }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const page = r.data;
    const total = page.total || 0;
    if (total > (page.messages || []).length) {
      const offset = Math.max(0, total - HISTORY_WINDOW);
      return command("get_messages", { offset: offset, limit: HISTORY_WINDOW }).then((tail) => {
        if (!tail.success) { replay(page.messages || [], page.offset); return; }
        replay(tail.data.messages || [], tail.data.offset);
      });
    }
    replay(page.messages || [], page.offset);
  });
}

// moreRow is the line over the transcript that names the history above the
// window and offers to load it: a window that is not the whole conversation is a
// choice of the reader, and not a limit the page hides.
let moreRow = null;

// showMore puts the load-more line over the transcript, or takes it away when the
// whole history is on screen.
function showMore(above) {
  if (moreRow) { moreRow.remove(); moreRow = null; }
  if (above <= 0) return;
  const row = document.createElement("div");
  row.className = "block meta";
  const more = document.createElement("button");
  more.type = "button";
  more.className = "more";
  more.textContent = "load " + Math.min(HISTORY_WINDOW, above) + " of " + above + " earlier messages";
  more.onclick = loadMoreHistory;
  row.appendChild(more);
  transcript().insertBefore(row, transcript().firstChild);
  moreRow = row;
}

// loadMoreHistory asks for the page above the window and puts it over the
// transcript: the reader keeps their place, so a long conversation is read by
// walking up it and not by opening the session again.
function loadMoreHistory() {
  if (loadingMore || historyTop <= 0) return;
  loadingMore = true;
  const mark = moreRow && moreRow.firstChild;
  if (mark) { mark.disabled = true; mark.textContent = "loading..."; }
  const offset = Math.max(0, historyTop - HISTORY_WINDOW);
  const gen = historyGen;
  // A failed ask leaves the line over the window that is still on screen, so the
  // button can be pressed again and the walk is not lost with one bad request.
  const fail = (why) => {
    loadingMore = false;
    showMore(historyTop);
    meta("loading the history failed: " + why, "error");
  };
  return command("get_messages", { offset: offset, limit: HISTORY_WINDOW }).then((r) => {
    loadingMore = false;
    // A session opened while the page was on the way replaced the transcript:
    // the page belongs to the conversation that is gone.
    if (gen !== historyGen) return;
    if (!r.success) { fail(r.error.code + ": " + r.error.message); return; }
    const page = r.data;
    const messages = page.messages || [];
    if (!messages.length) { historyTop = 0; showMore(0); return; }
    const box = transcript();
    const height = box.scrollHeight;
    const top = box.scrollTop;
    // The page stacks its chips in a strip of its own: the row the transcript
    // holds belongs to the run, and the row the page ends with must not become
    // the row of the next chip either.
    breakStrip();
    // ponytail: a page that ends on a tool_call renders its chip without the
    // result, when the result is the first message of the window below;
    // tolerable until the seam is replayed on load.
    const built = document.createElement("div");
    drawMessages(messages, built);
    box.insertBefore(built, moreRow ? moreRow.nextSibling : box.firstChild);
    breakStrip();
    // The reader stays on the message they were reading: the page went in above
    // them, so the scroll follows the height the transcript gained.
    box.scrollTop = top + (box.scrollHeight - height);
    historyTop = page.offset || 0;
    showMore(historyTop);
  }).catch((err) => {
    // The flag resets before the generation check: a session opened while the
    // ask was failing must not inherit a stuck loadingMore of a dead page.
    loadingMore = false;
    if (gen !== historyGen) return;
    fail((err && err.message) || err);
  });
}

// startSession is what a session switch leaves on screen: the conversation that
// was replaced is gone from the model's context, so it goes off screen as well,
// and the history of the file that was opened takes its place.
function startSession(note) {
  transcript().textContent = "";
  full.clear();
  cards.clear();
  dropForming();
  closeStream();
  breakStrip();
  setTodo(null);

  return loadHistory().then(() => {
    meta(note);
    refreshState();
    refreshCtx();
  });
}

// noteRow is a line of the modal that is not a row to pick.
function noteRow(text) {
  const node = mk("p");
  node.textContent = text;

  return node;
}

// showSessions is the picker: the list command describes every session file of
// this project, and one click on a row switches the conversation to it. A running
// turn is refused by the server, so the rows say so instead of dying on a click.
// The head of the view carries the mark that empties the family.
function showSessions() {
  return command("list_sessions").then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    sessions = r.data.sessions || [];
    const body = $("modalBody");
    body.textContent = "";
    if (!sessions.length) {
      body.appendChild(noteRow("no sessions for this project yet"));
    }
    sessions.forEach((s) => body.appendChild(sessionRow(s)));
    $("modalTitle").textContent = "sessions (" + sessions.length + ")"
      + (running ? " - a turn is running" : "");
    $("sessionsDeleteAll").hidden = sessions.length < 2;
    $("modal").showModal();
  });
}

// sessionRow is one pickable session: its title is the first line of the
// conversation, its facts line is the date, the size and the model. The row is a
// container and not a button: the mark that removes a session sits beside the one
// that opens it, and a button cannot hold a button.
function sessionRow(s) {
  const row = mk("div", "session" + (s.active ? " active" : ""));
  row.title = s.path;

  const open = mk("button", "open");
  open.type = "button";
  open.disabled = running;

  const title = mk("span", "title");
  title.textContent = s.first_text || s.name;
  open.appendChild(title);

  const facts = mk("span", "facts");
  facts.textContent = [
    new Date(s.modified_at).toLocaleString(),
    s.messages + " msg",
    s.model || "",
    s.active ? "active" : "",
  ].filter(Boolean).join("  |  ");
  open.appendChild(facts);

  open.onclick = () => {
    $("modal").close();
    resumeSession(s.path);
  };
  row.appendChild(open);

  const kill = mk("button", "kill");
  kill.type = "button";
  kill.title = "delete this session";
  kill.setAttribute("aria-label", "delete this session");
  kill.appendChild(icon("trash"));
  kill.onclick = () => deleteSessionFile(s);
  row.appendChild(kill);

  return row;
}

// deleteSessionFile takes one row of the picker. The removal is asked for in
// plain words first: a session file is a history nobody can rebuild.
function deleteSessionFile(s) {
  const name = s.first_text || s.name;
  if (!window.confirm("Delete this session?\n" + name)) return;
  command("delete_session", { path: s.path }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    showSessions();
  });
}

// deleteAllSessions empties the family. The open session stays: the server
// refuses to cut the conversation a client is standing in.
function deleteAllSessions() {
  if (!window.confirm("Delete every session of this project except the open one?")) return;
  command("delete_all_sessions").then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    meta("sessions deleted: " + (r.data.removed || 0));
    showSessions();
  });
}

function resumeSession(path) {
  return command("resume_session", { path: path }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    startSession("resumed " + r.data.session_path);
  });
}

function newSession() {
  return command("new_session").then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    startSession("new session: " + r.data.session_path);
  });
}

// forkFrom rewinds the session to one message and deletes the history after
// it, in the same session file: the next prompt continues from that message.
function forkFrom(entryId) {
  if (!window.confirm("Fork from this message?\nEverything after it will be deleted.")) return;
  command("fork_session", { entry_id: entryId }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    startSession("forked from message: " + (r.data.removed || 0) + " entries deleted");
  });
}
