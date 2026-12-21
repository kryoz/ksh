const cards = new Map();

// cmdLive is the live sink of a streaming command: /bash and /research stream
// keyed by the command id, which no chip carries, so the panel is keyed here.
const cmdLive = new Map();

// TODO_MARK and TODO_CLASS are the face of a task status: the plan is a
// checklist, so a row carries its drawn mark, and the class the sheet paints.
const TODO_MARK = {
  completed: "check",
  abandoned: "drop",
  in_progress: "run",
  pending: "circle",
};

const TODO_CLASS = {
  completed: "done",
  abandoned: "dropped",
  in_progress: "active",
};

function setTodo(plan) {
  const items = (plan && plan.items) || [];
  const closed = items.filter((item) => item.status === "completed" || item.status === "abandoned").length;
  const todo = $("todo");
  $("todoTitle").textContent = items.length ? "Todo " + closed + "/" + items.length : "Todo";
  todo.textContent = "";
  todo.className = "";
  if (!items.length) {
    todo.className = "empty";
    todo.textContent = "no plan";
    return;
  }
  todo.appendChild(todoBar(closed, items.length));
  const list = mk("ul");
  let phase = "";
  items.forEach((item) => {
    // A phase is a heading of its own, so a task row carries only its text.
    if (item.phase && item.phase !== phase) {
      phase = item.phase;
      list.appendChild(phaseHead(phase));
    }
    list.appendChild(todoItem(item));
  });
  todo.appendChild(list);
}

// todoBar is the progress of the plan: closed tasks over the whole.
function todoBar(closed, total) {
  const bar = mk("div", "progress");
  const fill = document.createElement("i");
  fill.style.width = Math.round((closed / total) * 100) + "%";
  bar.appendChild(fill);
  return bar;
}

// phaseHead is one foldable group of the plan: the heading carries the rows
// under it until the next heading, and a tap or an Enter folds them away, so a
// long plan keeps the phase being worked on in view.
function phaseHead(name) {
  const head = mk("li", "phase");
  head.textContent = name;
  head.setAttribute("role", "button");
  head.setAttribute("tabindex", "0");
  head.setAttribute("aria-expanded", "true");
  const toggle = () => {
    const closed = head.classList.toggle("closed");
    head.setAttribute("aria-expanded", String(!closed));
    let row = head.nextElementSibling;
    while (row && !row.classList.contains("phase")) {
      row.hidden = closed;
      row = row.nextElementSibling;
    }
  };
  head.onclick = toggle;
  head.onkeydown = (e) => {
    if (e.key === "Enter" || e.key === " ") { e.preventDefault(); toggle(); }
  };
  return head;
}

// todoItem is one row of the plan: the mark of its status drawn, the text plain.
function todoItem(item) {
  const li = mk("li", TODO_CLASS[item.status] || "");
  li.appendChild(icon(TODO_MARK[item.status] || "circle"));
  const text = mk("span", "text");
  text.textContent = item.text;
  li.appendChild(text);
  return li;
}

// carriesTodoPlan reports whether a todo result states the list: every settled
// summary carries the progress line, and a call the harness never settled
// answers with a stub that has none.
function carriesTodoPlan(content) {
  return String(content || "").split("\n").some((line) => {
    const text = line.trim();
    return text.startsWith("Overall:") || text === "Todo list is empty." || text === "Todo list cleared.";
  });
}

// todoPlan reads the plan out of a todo tool result: the phase headings and
// their checklist rows, the text format the tool writes. The remaining-items
// head lists the same tasks again, and a child report follows the plan behind a
// blank line, so both end it there.
function todoPlan(content) {
  const phases = [];
  let inRemaining = false;
  for (const line of String(content || "").split("\n")) {
    const text = line.trim();
    if (text === "") break;
    if (text.startsWith("Errors: ") || text.startsWith("Overall:")) {
      inRemaining = false;
      continue;
    }
    if (text.startsWith("Remaining items")) {
      inRemaining = true;
      continue;
    }
    if (inRemaining) continue;
    const task = todoRow(line);
    if (task) {
      // Checklist rows always follow a heading; without one this is no plan.
      if (phases.length) phases[phases.length - 1].items.push(task);
      continue;
    }
    if (text.endsWith(":")) phases.push({ phase: text.slice(0, -1), items: [] });
  }

  const items = [];
  phases.forEach((phase) => {
    phase.items.forEach((task) => items.push({ phase: phase.phase, text: task.text, status: task.status }));
  });
  return { items: items };
}

// todoRow is one checklist row of the summary: the marker sets the status, and
// the trailing tag names the task in progress or dropped.
function todoRow(line) {
  const row = /^ {2}- \[( |X)\] (.+)$/.exec(line);
  if (!row) return null;
  let text = row[2].trim();
  let status = row[1] === "X" ? "completed" : "pending";
  if (text.endsWith(" (in progress)")) {
    text = text.slice(0, -" (in progress)".length);
    status = "in_progress";
  } else if (text.endsWith(" (dropped)")) {
    text = text.slice(0, -" (dropped)".length);
    status = "abandoned";
  }
  if (!text) return null;
  return { text: text, status: status };
}

// hydrateTodo takes the plan of the last todo result the history carries.
function hydrateTodo(messages) {
  for (let i = messages.length - 1; i >= 0; i--) {
    const m = messages[i];
    if (m.role !== "tool" || m.name !== "todo" || !carriesTodoPlan(m.content)) continue;
    setTodo(todoPlan(m.content));
    return;
  }
}
