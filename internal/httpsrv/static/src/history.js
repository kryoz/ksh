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
