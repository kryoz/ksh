// loadHistory draws the conversation on open: a history up to
// INITIAL_WINDOW is loaded whole, so its first user request is on screen;
// a longer history first asks for the head as a probe of its size, then
// loads its tail in HISTORY_WINDOW chunks.
function loadHistory() {
  // Every history reload owns the stream's replay gate, so live events cannot
  // draw into the transcript it is about to replace. A failed read must settle
  // the gate too, or it would drop every later stream event.
  historyReady = loadHistoryPage().catch((err) => {
    meta("loading the history failed: " + ((err && err.message) || err), "error");
  });
  return historyReady;
}

function loadHistoryPage() {
  const gen = ++historyGen;
  const stale = () => gen !== historyGen;
  return command("get_messages", { offset: 0, limit: INITIAL_WINDOW }).then((r) => {
    if (stale()) return;
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const page = r.data;
    const total = page.total || 0;
    if (total > (page.messages || []).length) {
      const offset = Math.max(0, total - HISTORY_WINDOW);
      let tailTries = 0;
      const fetchTail = () => {
        tailTries++;
        return command("get_messages", { offset: offset, limit: HISTORY_WINDOW }).then((tail) => {
          if (stale()) return;
          // A failed tail ask must not lose the load-more line: retry once
          // before falling back to the head, which has nothing above it.
          if (!tail.success && tailTries < 2) return fetchTail();
          if (!tail.success) { replay(page.messages || [], page.offset, page.artifacts); return; }
          replay(tail.data.messages || [], tail.data.offset, tail.data.artifacts);
        }).catch(() => {
          // A rejected ask (network break, 5xx) never reaches the !success
          // branch, so it retries the same way and falls back to the head.
          if (stale()) return;
          if (tailTries < 2) return fetchTail();
          replay(page.messages || [], page.offset, page.artifacts);
        });
      };
      return fetchTail();
    }
    replay(page.messages || [], page.offset, page.artifacts);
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
  const all = document.createElement("button");
  all.type = "button";
  all.className = "more";
  all.textContent = "load all earlier";
  all.onclick = loadAllEarlier;
  row.appendChild(all);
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
    // meta first, so the new line is not among the notes its trim bounds.
    meta("loading the history failed: " + why, "error");
    showMore(historyTop);
  };
  return command("get_messages", { offset: offset, limit: HISTORY_WINDOW }).then((r) => {
    loadingMore = false;
    // A session opened while the page was on the way replaced the transcript:
    // the page belongs to the conversation that is gone.
    if (gen !== historyGen) return;
    if (!r.success) { fail(r.error.code + ": " + r.error.message); return; }
    const page = r.data;
    if (!prependHistoryPage(page, true)) return;
  }).catch((err) => {
    // The flag resets before the generation check: a session opened while the
    // ask was failing must not inherit a stuck loadingMore of a dead page.
    loadingMore = false;
    if (gen !== historyGen) return;
    fail((err && err.message) || err);
  });
}

// prependHistoryPage puts one page above the transcript and moves historyTop
// to its offset. With preserveScroll the reader stays on the message they
// were reading; loadAllEarlier passes false and lands on the first message
// at the end instead. Returns false when the page was empty.
function prependHistoryPage(page, preserveScroll) {
  const messages = page.messages || [];
  if (!messages.length) { historyTop = 0; showMore(0); return false; }
  const box = transcript();
  const height = preserveScroll ? box.scrollHeight : 0;
  const top = preserveScroll ? box.scrollTop : 0;
  // The page stacks its chips in a strip of its own: the row the transcript
  // holds belongs to the run, and the row the page ends with must not become
  // the row of the next chip either.
  breakStrip();
  // ponytail: a page that ends on a tool_call renders its chip without the
  // result, when the result is the first message of the window below;
  // tolerable until the seam is replayed on load.
  const built = document.createElement("div");
  drawMessages(messages, built, page.artifacts);
  box.insertBefore(built, moreRow ? moreRow.nextSibling : box.firstChild);
  breakStrip();
  if (preserveScroll) box.scrollTop = top + (box.scrollHeight - height);
  historyTop = page.offset || 0;
  showMore(historyTop);
  return true;
}

// loadAllEarlier walks up the history in one press, so the first user
// request is reachable without paging window by window. It ends at the top
// of the transcript, on the first message, and stops after
// MAX_LOAD_ALL_PAGES pages, leaving the load-more line for the next press
// on histories longer than that.
function loadAllEarlier() {
  if (loadingMore || historyTop <= 0) return;
  loadingMore = true;
  if (moreRow) moreRow.querySelectorAll("button").forEach((b) => { b.disabled = true; });
  const gen = historyGen;
  let pages = 0;
  const step = () => {
    if (pages >= MAX_LOAD_ALL_PAGES) { loadingMore = false; return; }
    pages++;
    if (gen !== historyGen) { loadingMore = false; return; }
    const offset = Math.max(0, historyTop - HISTORY_WINDOW);
    return command("get_messages", { offset: offset, limit: HISTORY_WINDOW }).then((r) => {
      if (gen !== historyGen) { loadingMore = false; return; }
      if (!r.success) {
        loadingMore = false;
        // meta first, as in loadMoreHistory: its trim must not eat the new line.
        meta("loading the history failed: " + r.error.code + ": " + r.error.message, "error");
        showMore(historyTop);
        return;
      }
      if (!prependHistoryPage(r.data, false)) { loadingMore = false; return; }
      if (historyTop <= 0) {
        loadingMore = false;
        transcript().scrollTop = 0;
        return;
      }
      return step();
    }).catch((err) => {
      loadingMore = false;
      if (gen !== historyGen) return;
      meta("loading the history failed: " + ((err && err.message) || err), "error");
      showMore(historyTop);
    });
  };
  return step();
}

// startSession is what a session switch leaves on screen: the conversation that
// was replaced is gone from the model's context, so it goes off screen as well,
// and the history of the file that was opened takes its place. path is the new
// session handle, known before get_state answers for the old one can arrive.
function startSession(note, path) {
  sessionGen++;
  if (path) sessionPath = path;
  // Deltas of the old conversation must not land on the new one's first frame.
  frame = 0;
  pending.text = "";
  pending.thinking = "";
  pending.order = "";
  transcript().textContent = "";
  full.clear();
  chipKeys.clear();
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

// showSessions is the picker: the list command describes the newest page of
// sessions of this project, and one click on a row switches the conversation
// to it. Older pages load on demand, so opening the picker does not describe
// the whole family. A running turn is refused by the server, so the rows say
// so instead of dying on a click. The head of the view carries the mark that
// empties the family.
function showSessions() {
  const gen = ++sessionListGen;
  return command("list_sessions", { offset: 0, limit: SESSION_PAGE }).then((r) => {
    if (gen !== sessionListGen) return;
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    sessions = r.data.sessions || [];
    sessionsTotal = r.data.total || sessions.length;
    const body = $("modalBody");
    body.textContent = "";
    sessionsMoreBtn = null;
    if (!sessions.length) {
      body.appendChild(noteRow("no sessions for this project yet"));
    } else {
      sessions.forEach((s) => body.appendChild(sessionRow(s)));
    }
    if (sessions.length < sessionsTotal) {
      sessionsMoreBtn = mk("button", "more");
      sessionsMoreBtn.type = "button";
      sessionsMoreBtn.textContent = "load more sessions (" + sessions.length + " of " + sessionsTotal + ")";
      sessionsMoreBtn.onclick = loadMoreSessions;
      body.appendChild(sessionsMoreBtn);
    }
    $("modalTitle").textContent = "sessions (" + sessionsTotal + ")"
      + (running ? " - a turn is running" : "");
    $("sessionsDeleteAll").hidden = sessionsTotal < 2;
    $("modal").showModal();
  });
}

// loadMoreSessions asks for the page after the ones on screen and appends it
// below them, keeping the rows already shown in place.
function loadMoreSessions() {
  if (sessionsLoadingMore || !sessionsMoreBtn || sessions.length >= sessionsTotal) return;
  sessionsLoadingMore = true;
  const gen = sessionListGen;
  const more = sessionsMoreBtn;
  more.disabled = true;
  more.textContent = "loading...";
  return command("list_sessions", { offset: sessions.length, limit: SESSION_PAGE }).then((r) => {
    sessionsLoadingMore = false;
    if (gen !== sessionListGen) return;
    if (!r.success) {
      more.disabled = false;
      more.textContent = "load more sessions (" + sessions.length + " of " + sessionsTotal + ")";
      meta(r.error.code + ": " + r.error.message, "error");
      return;
    }
    const page = r.data.sessions || [];
    sessionsTotal = r.data.total || sessionsTotal;
    if (!page.length) {
      more.remove();
      sessionsMoreBtn = null;
      return;
    }
    const body = $("modalBody");
    page.forEach((s) => body.insertBefore(sessionRow(s), more));
    sessions = sessions.concat(page);
    if (sessions.length >= sessionsTotal) {
      more.remove();
      sessionsMoreBtn = null;
    } else {
      more.disabled = false;
      more.textContent = "load more sessions (" + sessions.length + " of " + sessionsTotal + ")";
    }
  }).catch((err) => {
    sessionsLoadingMore = false;
    if (gen !== sessionListGen) return;
    more.disabled = false;
    more.textContent = "load more sessions (" + sessions.length + " of " + sessionsTotal + ")";
    meta("loading more sessions failed: " + ((err && err.message) || err), "error");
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
    startSession("resumed " + r.data.session_path, r.data.session_path);
  });
}

function newSession() {
  return command("new_session").then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    startSession("new session: " + r.data.session_path, r.data.session_path);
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
