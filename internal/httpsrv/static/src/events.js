// The stream carries everything the agent does. The server keeps no per-connection
// history to replay, so a reconnect keeps the transcript it has and a gap is
// closed only by a reload. It is the stream of one project: a server runs many, and
// a window reads the events of the project it works on.
let source = null;

// listen opens the event stream of this window's project and closes the stream of
// the project it worked on before, so a window follows its own project.
function listen() {
  if (source) source.close();
  let url = "/events?token=" + encodeURIComponent(token);
  if (projectRoot) url += "&project=" + encodeURIComponent(projectRoot);
  source = new EventSource(url);
  source.onopen = () => { $("status").textContent = "connected"; refreshState(); };
  source.onerror = () => { $("status").textContent = "reconnecting"; closeStream(); };

  // The server names no SSE record: every event arrives on the default channel
  // and apply dispatches it by the type inside the payload, so the page keeps no
  // copy of the protocol event list to fall out of step with.
  source.onmessage = (event) => apply(JSON.parse(event.data));
}

function apply(event) {
  const data = event.data || {};
  // A structural event must not overtake the deltas that streamed before it: the
  // pending frame is written first, so the transcript keeps the event order.
  if (frame && event.type !== "text_delta" && event.type !== "thinking_delta") flush();
  switch (event.type) {
    case "text_delta":
      if (!pending.text && !pending.thinking) pending.order = "text";
      pending.text += data.text;
      schedule();
      break;
    case "thinking_delta":
      if (!pending.text && !pending.thinking) pending.order = "thinking";
      pending.thinking += data.thinking;
      schedule();
      break;
    case "toolcall_delta":
      growTool(data);
      break;
    case "tool_start": {
      closeStream();
      const argsText = data.args ? JSON.stringify(data.args) : "";
      const made = takeForming(data.id, data.name) || toolChip(data.id, data.name, argsText);
      made.settle(data.name, argsText);
      cards.set(data.id, made);
      break;
    }
    case "tool_update": {
      const card = cards.get(data.id);
      if (card) {
        card.live(data.text);
        subagentGrow(card, data.text);
        if (modalKey === card.key) refreshModal();
        break;
      }
      const sink = cmdLive.get(data.id);
      if (sink) sink(data.text);
      break;
    }
    case "tool_end": {
      const content = (data.is_error ? "error: " : "") + (data.content || "");
      // A call answered without starting was cut short: its forming chip takes
      // the answer, so the row shows one chip and not a call that never ended.
      const card = cards.get(data.id) || takeForming(data.id, data.name) || toolChip(data.id, data.name, "");
      card.done(content, data.is_error);
      cards.delete(data.id);
      // A child run that ended leaves its share of the window on the header: the
      // numbers of this window's own request go back.
      if (card.sub) parentCtx();
      if (data.name === "todo" && carriesTodoPlan(data.content)) setTodo(todoPlan(data.content));
      break;
    }
    case "request_report":
      if (data.report) showCtx(data.report.totals);
      break;
    case "speed_report":
      showSpeed(data);
      break;
    case "log":
      meta("[" + data.level + "] " + data.message, data.level === "error" ? "error" : "");
      break;
    case "turn_start":
      // A new turn is the model writing again: a chip left forming by the last
      // turn is a call that never ran.
      sealForming();
      break;
    case "agent_end":
      // The run is over: a call whose arguments never settled never ran, and a
      // call that started without an answer was cut short with the run.
      sealForming();
      sealRunning();
      // A run that ends with no reader on this tab leaves the tab asking for one:
      // the answer is ready, and the disc of the tab is where a reader looks.
      if (document.hidden) markUnseen();
      break;
    case "turn_end":
      // Every call of the turn has started by now, so a chip left forming is a
      // call whose arguments never settled: it stops here, not at the run's end.
      sealForming();
      closeStream();
      refreshState();
      refreshChangedBadge();
      break;
    case "agent_settled":
      sealForming();
      closeStream();
      refreshState();
      refreshChangedBadge();
      // Live blocks carry no entry id, so they have no fork mark: reloading
      // the history gives the new messages their fork buttons. A reader
      // scrolled up keeps their place and gets the marks on the next load.
      if (atBottom()) loadHistory();
      break;
    case "model_change":
      currentModel = data.model;
      paintModelSelect();
      refreshState();
      break;
    case "project_change":
      // A server that runs many projects never moves a project under a window, so
      // this event only renames the header: the window keeps working on the project
      // it addressed, and the address of a window is its own to change.
      showProject(data.project);
      break;
    case "memory_inbox":
      // A proposal landed while this window was open: the badge follows the
      // stream, and an inbox the user is looking at redraws itself. Other
      // tabs keep their state; only the badge is theirs to share.
      refreshMemoryBadge();
      if (memoryTab === "inbox" && memoryPane && memoryPane.isConnected &&
          $("modal").open && !memoryPane.querySelector(".memory-edit")) {
        drawMemoryTab(memoryPane);
      }
      break;
    case "permission_request":
      // The agent is waiting on this window: nothing runs until the answer
      // lands, so the modal opens over whatever the reader was doing.
      showPermission(data);
      break;
    case "advisor_note":
      // The same block a loaded history draws for a stored note: the live
      // event carries the note plain, without the envelope the model was sent.
      const entry = block("advisor", "ADVISOR " + data.severity, { text: () => data.note });
      render(entry.body, data.note);
      if (entry.stick) scrollDown();
      break;
    case "permission_settled":
      settlePermission(data);
      break;
    default:
      break;
  }
}

// A window closed over a running turn leaves the turn with no reader, so the
// browser is asked for its leave dialog while the agent works. The page cannot
// write the words of that dialog: the browser owns them, and the page only says
// that leaving now costs something, and the returnValue assignment is the legacy
// form a Safari still asks for. An idle window closes without a question.
window.addEventListener("beforeunload", (e) => {
  if (!running) return;
  e.preventDefault();
  e.returnValue = "";
});

// The news a background tab was keeping is over the moment the reader returns: the
// blink stops, and the disc of the tab goes back to the state of the agent.
document.addEventListener("visibilitychange", () => {
  if (!document.hidden) clearUnseen();
});

loadHistory();
loadCommands();
refreshState();
refreshCtx();
refreshMemoryBadge();
refreshChangedBadge();
listen();
// A window opened as a new agent goes straight to the project picker: staying on
// the project of the window that opened it is a second pair of eyes on a session
// that window is working on, not a new agent.
if (newWindowParam) startNewWindow();
setInterval(refreshState, 5000);
setInterval(refreshChangedBadge, 10000);
setInterval(tickSlow, 1000);
