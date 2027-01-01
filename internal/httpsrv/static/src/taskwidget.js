"use strict";
// The rail carries the tracker task whose session this window follows, so the
// reader knows what the agent works on without leaving the conversation.
const TASK_WIDGET_STATUSES = { "IN PROGRESS": true, "CODE REVIEW": true, "PENDING": true };
const TASK_WIDGET_LIMIT = 200;
const TASK_WIDGET_POLL_TIMEOUT = 15000;
const taskWidgetState = { task: null, gen: 0, busy: false, key: "", since: 0 };

function taskWidgetMatches(task) {
  return Boolean(task && TASK_WIDGET_STATUSES[task.status]);
}

// task_list is filtered by project root, so the card follows the active ticket
// of this project in the live session as well as in the ticket's own session.
function taskWidgetPick(tasks, path) {
  const active = tasks.filter(taskWidgetMatches);
  return active.find((t) => path === t.sessionPath || path === t.reviewSessionPath) || active[0] || null;
}

function paintTaskWidget(task) {
  taskWidgetState.task = task || null;
  const node = $("taskWidget");
  node.hidden = !task;
  node.dataset.status = task ? task.status : "";
  node.textContent = "";
  if (!task) {
    node.removeAttribute("title");
    node.removeAttribute("aria-label");
    return;
  }

  const head = mk("span", "task-widget-head");
  const id = mk("span", "task-widget-id");
  id.textContent = "#" + task.id;
  const status = mk("span", "task-widget-status");
  status.textContent = task.status;
  head.appendChild(id);
  head.appendChild(status);

  const text = mk("span", "task-widget-text");
  text.textContent = task.description || "";
  node.appendChild(head);
  node.appendChild(text);
  node.title = "Задача #" + task.id + ": " + (task.description || "");
  node.setAttribute("aria-label", "Задача #" + task.id + ", статус " + task.status + ". Открыть детали");
}

// refreshTaskWidget follows the state poll and turn boundaries: the stream of a
// project carries no task_update, so the snapshot comes from task_list.
function refreshTaskWidget() {
  if (boardMode) return;
  const root = projectRoot;
  const path = sessionPath;
  if (!root || !path) { paintTaskWidget(null); return; }
  const key = root + "\0" + path;
  const now = Date.now();
  // A stalled request must not freeze the widget forever; the generation check
  // keeps its late answer from painting over the newer poll.
  if (taskWidgetState.busy && taskWidgetState.key === key &&
      now - taskWidgetState.since < TASK_WIDGET_POLL_TIMEOUT) return;
  const gen = ++taskWidgetState.gen;
  taskWidgetState.busy = true;
  taskWidgetState.key = key;
  taskWidgetState.since = now;

  command("task_list", { project: root, limit: TASK_WIDGET_LIMIT }).then((r) => {
    // A poll from a session that was replaced must not paint over the new one.
    if (gen !== taskWidgetState.gen) return;
    taskWidgetState.busy = false;
    if (boardMode || projectRoot !== root || sessionPath !== path) return;
    if (!r.success) { paintTaskWidget(null); return; }
    const tasks = r.data && Array.isArray(r.data.tasks) ? r.data.tasks : [];
    paintTaskWidget(taskWidgetPick(tasks, path));
  }, () => {
    if (gen !== taskWidgetState.gen) return;
    taskWidgetState.busy = false;
    paintTaskWidget(null);
  });
}

function taskInfoPanel(title, node) {
  const box = mk("div", "panel");
  const head = document.createElement("h4");
  head.textContent = title;
  box.appendChild(head);
  box.appendChild(node);
  return box;
}

function openTaskInfo(task) {
  if (!task) return;
  openPanel("Задача #" + task.id, (body) => {
    body.appendChild(taskInfoPanel("Описание", textNode(task.description || "(пусто)")));

    const grid = mk("div", "task-info-facts");
    const styleName = TASK_STYLES.includes(task.style) ? TASK_STYLE_LABEL[task.style] : "constrained";
    for (const [label, value] of [
      ["статус", task.status],
      ["тип", task.type || "coding"],
      ["проект", task.project || ""],
      ["шаблон промпта", task.lang || "из проекта"],
      ["характер", styleName],
      ["commit по завершении", task.commitOnDone ? "да" : "нет"],
      ["создано", taskTime(task.createdAt)],
      ["обновлено", taskTime(task.updatedAt)],
      ["сессия", task.sessionPath || ""],
      ["сессия ревью", task.reviewSessionPath || ""]
    ]) {
      const row = mk("div", "task-info-row");
      const key = mk("span", "key");
      key.textContent = label;
      const val = mk("span", "val");
      val.textContent = value || "-";
      row.appendChild(key);
      row.appendChild(val);
      grid.appendChild(row);
    }
    body.appendChild(taskInfoPanel("Метаданные", grid));

    if (task.pendingText) {
      body.appendChild(taskInfoPanel("Причина паузы", textNode(task.pendingText)));
    }
  });
}

function initTaskWidget() {
  if (boardMode) return;
  $("taskWidget").onclick = () => openTaskInfo(taskWidgetState.task);
  paintTaskWidget(null);
}

initTaskWidget();
