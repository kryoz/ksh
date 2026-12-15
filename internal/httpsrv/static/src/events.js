// The stream carries everything the agent does. The server keeps no per-connection
// history to replay, so a reconnect keeps the transcript it has and a gap is
// closed only by a reload.
function listen() {
  const source = new EventSource("/events?token=" + encodeURIComponent(token));
  source.onopen = () => { $("status").textContent = "connected"; refreshState(); };
  source.onerror = () => { $("status").textContent = "reconnecting"; closeStream(); };

  source.onmessage = (event) => apply(JSON.parse(event.data));
  // Named SSE records are dispatched by their own name, so every protocol
  // event type is registered as a named listener.
  ["agent_start", "turn_start", "text_delta", "thinking_delta", "toolcall_delta",
   "message_end", "tool_start", "tool_update", "tool_end", "turn_end", "agent_end",
   "agent_settled", "request_report", "speed_report", "queue_update",
   "model_change", "project_change", "log"].forEach((type) => {
    source.addEventListener(type, (event) => apply(JSON.parse(event.data)));
  });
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
      break;
    case "turn_end":
    case "agent_settled":
      // Every call of the turn has started by now, so a chip left forming is a
      // call whose arguments never settled: it stops here, not at the run's end.
      sealForming();
      closeStream();
      refreshState();
      break;
    case "model_change":
      currentModel = data.model;
      $("models").value = data.model;
      refreshState();
      break;
    case "project_change":
      // The header names the project the agent runs on: a switch made in another
      // tab reaches this one as an event, and the label follows it.
      projectRoot = data.root || "";
      showProject(data.project);
      break;
    default:
      break;
  }
}

loadHistory();
loadModels();
loadCommands();
refreshState();
refreshCtx();
refreshMemoryBadge();
listen();
setInterval(refreshState, 5000);
setInterval(tickSlow, 1000);
