"use strict";
// The tasks board is the second view of the same page. The server owns every
// task row: the page keeps only the current list page, its cursor and its filters.
const TASK_STATUSES = ["NEW", "IN PROGRESS", "CODE REVIEW", "PENDING", "DONE", "CANCELED"];
const TASK_STYLES = ["restrained", "creative"];
const TASK_WORKFLOW = {
  common: ["NEW", "IN PROGRESS", "DONE"],
  coding: ["NEW", "IN PROGRESS", "CODE REVIEW", "DONE"]
};
const TASK_STYLE_LABEL = { restrained: "constrained", creative: "creative" };
const TASK_STYLE_ICON = { restrained: "stone", creative: "spark" };
const TASK_PAGE_SIZE = 20;
const TASK_RESYNC_GAP_MS = 10000;
const TASK_MANAGER_POLL_MS = 10000;

const taskState = {
  byId: new Map(),
  order: [],
  page: 0,
  total: 0,
  loading: false,
  gen: 0,
  filters: { status: "", project: "" },
  filterTimer: 0,
  statusTimer: 0,
  source: null,
  disconnectedAt: 0,
  manager: null,
  languages: [],
  efforts: [],
  historyTask: "",
  historyGen: 0,
  dragId: "",
  dropAfter: false,
  reorderBusy: false,
  repaintPending: false
};
// boardURL and projectURL keep the access token on every move between the two
// views: the server guards both the page and the event stream with it.
function boardURL(from) {
  let url = "/?view=tasks";
  if (from) url += "&project=" + encodeURIComponent(from);
  if (token) url += "&token=" + encodeURIComponent(token);
  return url;
}

function projectURL(root, taskID, sessionPath) {
  let url = "/";
  const params = [];
  if (root) params.push("project=" + encodeURIComponent(root));
  if (taskID) params.push("task=" + encodeURIComponent(taskID));
  if (sessionPath) params.push("session=" + encodeURIComponent(sessionPath));
  if (token) params.push("token=" + encodeURIComponent(token));
  if (params.length) url += "?" + params.join("&");
  return url;
}

// closeBoard is the board's close: it returns to the project client the board
// was opened from, carried as ?project= by boardURL. A board opened directly
// has no origin, so it falls back to the server's default project.
function closeBoard() {
  location.href = projectURL(projectParam || "");
}

// taskActions is the board's view of the manual transitions the manager's
// validator allows; the server still checks every transition on its own.
function taskActions(task, manager) {
  switch (task.status) {
    case "NEW":
      if (manager && !manager.enabled) {
        return [
          { action: "start", label: "Запустить" },
          { action: "cancel", label: "Отменить", danger: true }
        ];
      }
      return [{ action: "cancel", label: "Отменить", danger: true }];
    case "IN PROGRESS":
    case "CODE REVIEW":
      return [
        { action: "pause", label: "Пауза", needsText: true },
        { action: "approve", label: "Готово" },
        { action: "cancel", label: "Отменить", danger: true }
      ];
    case "PENDING":
      return [
        { action: "answer", label: "Ответить", needsText: true },
        { action: "cancel", label: "Отменить", danger: true }
      ];
    default:
      return [];
  }
}

// taskTargetSession chooses the live session of a task: the review session on
// CODE REVIEW and on a pause that came out of review, the coding session otherwise.
function taskTargetSession(task) {
  const onReview = task.status === "CODE REVIEW"
    || (task.status === "PENDING" && task.previousStatus === "CODE REVIEW");
  if (onReview && task.reviewSessionPath) return task.reviewSessionPath;
  return task.sessionPath || "";
}

// taskSessions lists the sessions the manager created for a task: the main
// run and, for coding tasks, the code-review run. A session the task never
// got is not listed, and a review that fell back to coding cleared its path.
function taskSessions(task) {
  const sessions = [];
  if (task.sessionPath) sessions.push({ kind: "main", label: "основная", path: task.sessionPath });
  if (task.reviewSessionPath && task.reviewSessionPath !== task.sessionPath) {
    sessions.push({ kind: "review", label: "код-ревью", path: task.reviewSessionPath });
  }
  return sessions;
}

// sessionShortName shows the session id part of a "<db>#<id>" handle; the
// full handle stays in the row's title.
function sessionShortName(path) {
  const at = String(path || "").indexOf("#");
  return at >= 0 ? String(path).slice(at + 1) : String(path || "");
}

// "Войти" goes to the live session, so it only shows while the task is in
// work: a NEW, PENDING, DONE or CANCELED task has no current run to enter.
function taskCanDive(task) {
  return task.status === "IN PROGRESS" || task.status === "CODE REVIEW";
}

// taskReservationLabel names the remaining slot reservation of a paused task;
// an expired reservation means the task waits for a free slot after the answer.
function taskReservationLabel(task, now) {
  if (task.status !== "PENDING") return { text: "", expired: false };
  const until = Number(task.pauseReservationUntil) || 0;
  if (!until || until <= now) return { text: "бронь истекла, ждёт слота", expired: true };
  const left = Math.ceil((until - now) / 1000);
  const mm = String(Math.floor(left / 60));
  const ss = String(left % 60).padStart(2, "0");
  return { text: "бронь: " + mm + ":" + ss, expired: false };
}

// The board shows manual queue rank first, then newest first.
// The scheduler keeps manual rank first but starts equal-rank tasks oldest first.
function taskCompare(a, b) {
  return (Number(b.queueRank) || 0) - (Number(a.queueRank) || 0)
    || (Number(b.createdAt) || 0) - (Number(a.createdAt) || 0)
    || (String(a.id) < String(b.id) ? 1 : String(a.id) > String(b.id) ? -1 : 0);
}

function taskCanDrag(task) {
  return !!task && task.status === "NEW";
}

function taskNewIds() {
  return taskState.order.filter((id) => {
    const task = taskState.byId.get(id);
    return taskCanDrag(task);
  });
}

// taskReorderIds moves draggedID before or after targetID within the NEW subset.
function taskReorderIds(ids, draggedID, targetID, after) {
  if (!ids.includes(draggedID) || !ids.includes(targetID) || draggedID === targetID) return ids.slice();
  const rest = ids.filter((id) => id !== draggedID);
  let at = rest.indexOf(targetID);
  if (after) at++;
  rest.splice(at, 0, draggedID);
  return rest;
}

// taskProjectName reduces the canonical root to the directory name the board
// shows as the project's name; the full root stays in the card's details.
function taskProjectName(root) {
  const parts = String(root || "").replace(/\/+$/, "").split("/");
  return parts[parts.length - 1] || String(root || "");
}

// taskNewer reports whether a is a later snapshot than b; an equal timestamp
// lets the newer arrival win, since full snapshots carry no version number.
function taskNewer(a, b) {
  return Number(a.updatedAt) > Number(b.updatedAt);
}

function taskMatchesFilters(task, filters) {
  if (filters.status && task.status !== filters.status) return false;
  if (filters.project && task.project !== filters.project) return false;
  return true;
}
// taskCommitDefault matches the manager: commit is on for coding tasks by default.
function taskCommitDefault(type) {
  return type === "coding";
}
const TASK_MAX_ATTACHMENTS = 10;
const TASK_MAX_ATTACHMENT_BYTES = 8 * 1024 * 1024;
const TASK_MAX_ATTACHMENTS_SIZE = 16 * 1024 * 1024;

function taskAttachmentURL(id) {
  return "/task-attachment?id=" + encodeURIComponent(id)
    + "&token=" + encodeURIComponent(token);
}

function taskFileSize(size) {
  const bytes = Number(size) || 0;
  if (bytes < 1024) return bytes + " B";
  if (bytes < 1024 * 1024) return (bytes / 1024).toFixed(1) + " KB";
  return (bytes / (1024 * 1024)).toFixed(1) + " MB";
}

function taskReadFiles(input) {
  const files = Array.from(input.files || []);
  input.value = "";
  if (!files.length) return Promise.resolve([]);
  return Promise.all(files.map((file) => new Promise((resolve, reject) => {
    if (file.size > TASK_MAX_ATTACHMENT_BYTES) {
      reject(new Error("файл " + file.name + " больше 8 MB"));
      return;
    }
    const reader = new FileReader();
    reader.onerror = () => reject(new Error("не удалось прочитать " + file.name));
    reader.onload = () => {
      const url = String(reader.result);
      const head = url.slice(0, url.indexOf(","));
      resolve({
        name: file.name,
        mime: (head.split(":")[1] || "").split(";")[0],
        size: file.size,
        data_b64: url.split(",")[1] || ""
      });
    };
    reader.readAsDataURL(file);
  })));
}

// One validation source for the create and edit forms, matching the manager checks. Field errors are returned by field name.
function taskCreateError(fields) {
  const errors = {};
  if (!String(fields.project || "").trim()) errors.project = "укажите канонический корень проекта";
  if (!String(fields.description || "").trim()) errors.description = "введите описание задачи";
  const type = fields.type || "coding";
  if (type !== "common" && type !== "coding") errors.type = "тип: common или coding";
  const style = fields.style || "";
  if (style && !TASK_STYLES.includes(style)) errors.style = "характер: constrained или creative";
  const lang = String(fields.lang || "").trim().toLowerCase();
  if (lang && lang !== "none" && !/^[a-z][a-z0-9_-]*$/.test(lang)) errors.lang = "неверный шаблон промпта";
  return errors;
}

function taskTextError(action, text) {
  if ((action === "answer" || action === "pause") && !String(text || "").trim()) {
    return "нужен непустой текст";
  }
  return "";
}

function taskTime(ms) {
  const at = new Date(Number(ms) || 0);
  return isNaN(at.getTime()) ? "-" : at.toLocaleString();
}

function taskManagerText(status) {
  const state = status.enabled ? "on" : "off";
  const locks = status.locks && status.locks.length ? " | lock: " + status.locks.join(", ") : "";
  return state + " | слоты " + status.busySlots + "/" + status.maxWorkers
    + " | брони " + status.reservations + locks;
}

function initBoard() {
  $("boardBack").appendChild(icon("close"));
  $("boardBack").onclick = closeBoard;
  $("boardSettings").appendChild(icon("gear"));
  $("boardSettings").onclick = showSettings;
  $("taskHistoryClose").onclick = closeTaskHistory;

  const status = $("taskFilterStatus");
  const all = document.createElement("option");
  all.value = "";
  all.textContent = "все статусы";
  status.appendChild(all);
  for (const name of TASK_STATUSES) {
    const option = document.createElement("option");
    option.value = name;
    option.textContent = name;
    status.appendChild(option);
  }
  status.onchange = () => {
    taskState.filters.status = status.value;
    loadTasks(true);
  };
  const project = $("taskFilterProject");
  project.oninput = () => {
    clearTimeout(taskState.filterTimer);
    taskState.filterTimer = setTimeout(() => {
      taskState.filters.project = project.value.trim();
      loadTasks(true);
    }, 250);
  };

  $("taskCreateBtn").onclick = () => openTaskForm();
  $("taskRefreshBtn").onclick = () => { loadTasks(); loadManagerStatus(); };
  $("taskPrevBtn").onclick = () => goTaskPage(taskState.page - 1);
  $("taskNextBtn").onclick = () => goTaskPage(taskState.page + 1);
  $("taskMgrOn").onclick = () => managerCommand("on");
  $("taskMgrOff").onclick = () => managerCommand("off");
  $("taskMgrForceOff").onclick = () => {
    if (!window.confirm("force off прервёт активные ходы, но сохранит статусы и lock'и проектов. Продолжить?")) return;
    managerCommand("force_off");
  };

  // Snapshot first, then the stream: the board does not miss changes between
  // the two reads, and the resync on reconnect covers a stream without page state.
  Promise.all([loadTasks(true), loadManagerStatus(), loadTaskSettings()]).then(boardListen, boardListen);
  loadProjectSuggestions();
  setInterval(updateReservationLabels, 1000);
  setInterval(loadManagerStatus, TASK_MANAGER_POLL_MS);
  document.addEventListener("visibilitychange", () => {
    if (!document.hidden && taskState.disconnectedAt
        && Date.now() - taskState.disconnectedAt >= TASK_RESYNC_GAP_MS) {
      loadTasks();
      loadManagerStatus();
    }
  });
}

function managerButtons(busy) {
  for (const id of ["taskMgrOn", "taskMgrOff", "taskMgrForceOff"]) {
    $(id).disabled = busy;
  }
}

function managerCommand(action) {
  managerButtons(true);
  return command("tasks", { action }).then((r) => {
    managerButtons(false);
    if (!r.success) { meta("tasks: " + r.error.code + ": " + r.error.message, "error"); return; }
    paintManager(r.data);
    meta("tasks: " + action + (action === "force_off" ? " (статусы и lock'и сохранены)" : ""));
  }, () => {
    managerButtons(false);
    meta("tasks: запрос не удался", "error");
  });
}

function paintManager(status) {
  const changed = !taskState.manager || !!taskState.manager.enabled !== !!status.enabled;
  taskState.manager = status;
  $("taskMgrState").textContent = taskManagerText(status);
  const on = !!status.enabled;
  $("taskMgrOn").classList.toggle("on", on);
  $("taskMgrOff").classList.toggle("on", !on);
  $("taskMgrOn").setAttribute("aria-pressed", String(on));
  $("taskMgrOff").setAttribute("aria-pressed", String(!on));
  if (changed) paintTaskList();
}

function loadManagerStatus() {
  return command("tasks", { action: "status" }).then((r) => {
    if (!r.success) { meta("tasks status: " + r.error.code + ": " + r.error.message, "error"); return; }
    paintManager(r.data);
  }, () => meta("tasks status: запрос не удался", "error"));
}

// loadTaskSettings reads the prompt template vocabulary from the project
// settings so the create form offers the same templates as the rail. The board
// has no project of its own, so unset fields stay unset and are inherited from
// the target task's project on the server.
function loadTaskSettings() {
  return command("get_settings", {}).then((r) => {
    if (!r.success || !r.data) return;
    taskState.languages = Array.isArray(r.data.languages) ? r.data.languages : [];
    taskState.efforts = Array.isArray(r.data.efforts) ? r.data.efforts : [];
  }, () => {});
}

function scheduleManagerStatus() {
  clearTimeout(taskState.statusTimer);
  taskState.statusTimer = setTimeout(loadManagerStatus, 200);
}

function loadProjectSuggestions() {
  return command("list_projects", {}).then((r) => {
    if (!r.success || !r.data) return;
    const refs = r.data.recent || [];
    const dirs = r.data.dirs || [];
    for (const ref of refs) suggestProject(ref.path);
    for (const dir of dirs) suggestProject(dir.path);
  });
}

function suggestProject(path) {
  if (!path) return;
  const list = $("taskProjectList");
  const options = list.children || [];
  if (Array.from(options).some((o) => o.value === path)) return;
  const option = document.createElement("option");
  option.value = path;
  list.appendChild(option);
}

function taskListParams() {
  const params = { limit: TASK_PAGE_SIZE, offset: taskState.page * TASK_PAGE_SIZE };
  if (taskState.filters.status) params.status = taskState.filters.status;
  if (taskState.filters.project) params.project = taskState.filters.project;
  return params;
}

function goTaskPage(page) {
  const pages = Math.max(1, Math.ceil(taskState.total / TASK_PAGE_SIZE));
  if (taskState.loading || page < 0 || page >= pages) return;
  taskState.page = page;
  loadTasks();
}

function setTaskListBusy(busy) {
  $("taskRefreshBtn").disabled = busy;
  $("taskPrevBtn").disabled = busy;
  $("taskNextBtn").disabled = busy;
}

function loadTasks(reset) {
  const gen = ++taskState.gen;
  taskState.loading = true;
  if (reset) {
    taskState.page = 0;
    taskState.total = 0;
    taskState.byId.clear();
    taskState.order.length = 0;
  }
  setTaskListBusy(true);
  paintTaskList();
  return command("task_list", taskListParams()).then((r) => {
    if (gen !== taskState.gen) return;
    taskState.loading = false;
    setTaskListBusy(false);
    if (!r.success) {
      paintTaskList();
      meta("task_list: " + r.error.code + ": " + r.error.message, "error");
      return;
    }
    const page = r.data || {};
    const tasks = page.tasks || [];
    const total = Number(page.total);
    taskState.total = Number.isFinite(total) && total >= 0
      ? total : tasks.length + taskState.page * TASK_PAGE_SIZE;
    if (!tasks.length && taskState.page > 0) {
      const lastPage = Math.max(0, Math.ceil(taskState.total / TASK_PAGE_SIZE) - 1);
      taskState.page = Math.min(taskState.page - 1, lastPage);
      loadTasks();
      return;
    }
    taskState.byId.clear();
    taskState.order.length = 0;
    for (const task of tasks) {
      taskState.byId.set(task.id, task);
      taskState.order.push(task.id);
      suggestProject(task.project);
    }
    taskState.order.sort((a, b) => taskCompare(taskState.byId.get(a) || {}, taskState.byId.get(b) || {}));
    paintTaskList();
  }, () => {
    if (gen !== taskState.gen) return;
    taskState.loading = false;
    setTaskListBusy(false);
    paintTaskList();
    meta("task_list: запрос не удался", "error");
  });
}

// upsertTask applies one full snapshot from task_update or from a command answer.
// A snapshot outside the current page reloads the page so page boundaries and
// the total stay aligned with the server.
function upsertTask(task) {
  if (!task || !task.id) return;
  const visible = taskMatchesFilters(task, taskState.filters);
  const had = taskState.order.includes(task.id);
  if (!visible && !had) return;
  if (visible !== had) {
    loadTasks();
    return;
  }
  const old = taskState.byId.get(task.id);
  if (old && taskNewer(old, task)) return;
  taskState.byId.set(task.id, task);
  const before = taskState.order.join("\0");
  taskState.order.sort((a, b) => taskCompare(taskState.byId.get(a) || {}, taskState.byId.get(b) || {}));
  if (before === taskState.order.join("\0") && !taskState.dragId) {
    const card = $("taskList").querySelector('.task-card[data-id="' + CSS.escape(task.id) + '"]');
    if (card) {
      card.replaceWith(buildTaskCard(task));
      return;
    }
  }
  paintTaskList();
}

// The canonical draggable mark is .task-card.draggable plus the grip icon:
// the card is grabbed anywhere its grab cursor shows.
function wireTaskDrag(card, task) {
  if (!taskCanDrag(task)) return;
  card.classList.add("draggable");
  card.draggable = !taskState.reorderBusy;
  card.ondragstart = (e) => {
    // Buttons, inputs and links carry the pointer cursor and their own
    // behavior: a drag may only start where the grab cursor shows.
    const onControl = e && e.target && e.target.closest
      && e.target.closest("button, input, textarea, select, a");
    if (taskState.reorderBusy || onControl) {
      if (e && e.preventDefault) e.preventDefault();
      return;
    }
    taskState.dragId = task.id;
    card.classList.add("dragging");
    if (e && e.dataTransfer) {
      e.dataTransfer.effectAllowed = "move";
      e.dataTransfer.setData("text/plain", task.id);
    }
  };
  card.ondragend = () => {
    taskState.dragId = "";
    clearTaskDropMarks();
    card.classList.remove("dragging");
    if (taskState.repaintPending) paintTaskList();
  };
}

function wireTaskDropTarget(card, task) {
  if (!taskCanDrag(task)) return;
  card.ondragover = (e) => {
    if (!taskState.dragId || taskState.dragId === task.id || taskState.reorderBusy) return;
    e.preventDefault();
    if (e.dataTransfer) e.dataTransfer.dropEffect = "move";
    const rect = card.getBoundingClientRect();
    const after = e.clientY > rect.top + rect.height / 2;
    clearTaskDropMarks();
    taskState.dropAfter = after;
    card.classList.toggle("drop-before", !after);
    card.classList.toggle("drop-after", after);
  };
  card.ondrop = (e) => {
    e.preventDefault();
    const dragged = taskState.dragId;
    const after = taskState.dropAfter;
    clearTaskDropMarks();
    taskState.dragId = "";
    const original = taskNewIds();
    const ids = taskReorderIds(original, dragged, task.id, after);
    if (ids.join("\0") !== original.join("\0")) runTaskReorder(ids);
  };
}

function clearTaskDropMarks() {
  taskState.dropAfter = false;
  for (const card of document.querySelectorAll(".task-card.drop-before, .task-card.drop-after")) {
    card.classList.remove("drop-before", "drop-after");
  }
}

function setTaskDragBusy(busy) {
  for (const card of document.querySelectorAll(".task-card.draggable")) {
    card.draggable = !busy;
  }
}

function runTaskReorder(ids) {
  if (taskState.reorderBusy) return;
  taskState.reorderBusy = true;
  setTaskDragBusy(true);
  return command("task_reorder", { ids }).then((r) => {
    taskState.reorderBusy = false;
    setTaskDragBusy(false);
    if (!r.success) {
      meta("task_reorder: " + r.error.code + ": " + r.error.message, "error");
      return;
    }
    for (const task of (r.data && r.data.tasks) || []) {
      if (!task || !task.id) continue;
      const old = taskState.byId.get(task.id);
      // A status change that arrived while reorder was in flight wins at equal timestamps.
      const stale = old && (Number(old.updatedAt) > Number(task.updatedAt) ||
        (Number(old.updatedAt) === Number(task.updatedAt) && old.status !== task.status));
      if (!stale) taskState.byId.set(task.id, task);
    }
    taskState.order.sort((a, b) => taskCompare(taskState.byId.get(a) || {}, taskState.byId.get(b) || {}));
    paintTaskList();
    meta("порядок New обновлён");
  }, () => {
    taskState.reorderBusy = false;
    setTaskDragBusy(false);
    meta("task_reorder: запрос не удался", "error");
  });
}

// Repainting during an HTML5 drag destroys the source card and cancels the
// drop, so stream updates wait until dragend.
function paintTaskList() {
  if (taskState.dragId) {
    taskState.repaintPending = true;
    return;
  }
  taskState.repaintPending = false;
  taskState.dragId = "";
  const list = $("taskList");
  list.textContent = "";
  if (!taskState.order.length) {
    const empty = mk("div", "task-empty");
    empty.textContent = taskState.loading ? "загрузка..." : "задач нет";
    list.appendChild(empty);
  } else {
    for (const id of taskState.order) {
      const task = taskState.byId.get(id);
      if (task) list.appendChild(buildTaskCard(task));
    }
  }
  const pages = Math.max(1, Math.ceil(taskState.total / TASK_PAGE_SIZE));
  $("taskPageState").textContent = "Страница " + (taskState.page + 1) + " из " + pages
    + " (" + taskState.total + ")";
  $("taskPrevBtn").hidden = taskState.page <= 0;
  $("taskNextBtn").hidden = (taskState.page + 1) * TASK_PAGE_SIZE >= taskState.total;
  $("taskPrevBtn").disabled = taskState.loading;
  $("taskNextBtn").disabled = taskState.loading;
}

// taskWorkflow lays out the status path of a task: PENDING is inserted where
// the pause interrupted it, and CANCELED takes the terminal place of DONE.
function taskWorkflow(task) {
  const flow = (Object.hasOwn(TASK_WORKFLOW, task.type)
    ? TASK_WORKFLOW[task.type] : TASK_WORKFLOW.coding).slice();
  if (task.status === "CANCELED") {
    flow[flow.length - 1] = "CANCELED";
    return flow;
  }
  if (task.status === "PENDING") {
    const at = flow.indexOf(task.previousStatus || "");
    const insertAt = at >= 0 && at < flow.length - 1 ? at + 1 : flow.length - 1;
    flow.splice(insertAt, 0, "PENDING");
  }
  return flow;
}

function buildTaskPipeline(task) {
  const flow = taskWorkflow(task);
  const current = flow.indexOf(task.status);
  const row = mk("div", "task-pipeline");
  row.setAttribute("role", "list");
  row.setAttribute("aria-label", "Pipeline");
  for (let i = 0; i < flow.length; i++) {
    if (i) {
      const arrow = mk("span", "pipeline-arrow" + (current >= i ? " passed" : ""));
      arrow.setAttribute("aria-hidden", "true");
      arrow.textContent = "→";
      row.appendChild(arrow);
    }
    const step = mk("span", "pipeline-step"
      + (i === current ? " current" : current >= 0 && i < current ? " passed" : ""));
    step.setAttribute("role", "listitem");
    if (i === current) step.setAttribute("aria-current", "step");
    const dot = mk("span", "dot");
    dot.setAttribute("aria-hidden", "true");
    step.appendChild(dot);
    const label = mk("span", "label");
    label.textContent = flow[i];
    step.appendChild(label);
    row.appendChild(step);
  }
  return row;
}

function buildTaskCard(task) {
  const card = mk("article", "task-card");
  card.dataset.id = task.id;
  card.dataset.status = task.status;

  const head = mk("div", "task-head");
  if (taskCanDrag(task)) {
    // The grip is a sign, not a control: the whole card is the drag source.
    const handle = mk("span", "task-drag-handle");
    handle.title = "Порядок New: карточку можно тащить мышью";
    handle.appendChild(icon("grip"));
    head.appendChild(handle);
  }
  const projectName = mk("span", "task-project-name");
  projectName.textContent = taskProjectName(task.project);
  head.appendChild(projectName);
  const id = mk("span", "task-id");
  id.textContent = "#" + task.id;
  head.appendChild(id);
  head.appendChild(mk("span", "grow"));
  const type = mk("span", "task-type");
  type.textContent = task.type || "coding";
  type.title = "task type: " + (task.type || "coding");
  head.appendChild(type);
  const lang = mk("span", "task-lang");
  lang.textContent = task.lang || "none";
  lang.title = "system prompt template: " + (task.lang || "none");
  head.appendChild(lang);
  const styleName = TASK_STYLES.includes(task.style) ? task.style : "restrained";
  const style = mk("span", "task-style");
  style.title = "change style: " + styleName;
  style.appendChild(icon(TASK_STYLE_ICON[styleName]));
  const styleText = mk("span");
  styleText.textContent = TASK_STYLE_LABEL[styleName];
  style.appendChild(styleText);
  head.appendChild(style);
  if (task.model || task.reasoningEffort) {
    const model = mk("span", "task-model");
    model.title = "model override: " + (task.model || "(project default)") + (task.reasoningEffort ? ", reasoningEffort: " + task.reasoningEffort : "");
    const name = mk("span", "task-model-name");
    name.textContent = task.model || "по умолчанию";
    model.appendChild(name);
    if (task.reasoningEffort) {
      const effort = mk("span", "task-model-effort");
      effort.textContent = "· " + task.reasoningEffort;
      model.appendChild(effort);
    }
    head.appendChild(model);
  }
  card.appendChild(head);

  const projectLine = mk("div", "task-project");
  projectLine.title = task.project || "";
  const projectRoot = mk("span", "root");
  projectRoot.textContent = task.project || "";
  projectLine.appendChild(projectRoot);
  card.appendChild(projectLine);
  card.appendChild(buildTaskPipeline(task));

  const desc = mk("div", "task-desc");
  desc.textContent = task.description || "";
  card.appendChild(desc);
  const attached = Array.isArray(task.attachments) ? task.attachments : [];
  if (attached.length) {
    const box = mk("div", "task-attachments");
    for (const file of attached) {
      const link = mk("a", "task-attach");
      link.href = taskAttachmentURL(file.id);
      link.download = file.name || "attachment";
      link.appendChild(icon("clip"));
      const label = mk("span", "name");
      label.textContent = file.name || "attachment";
      link.appendChild(label);
      const size = mk("span", "size");
      size.textContent = taskFileSize(file.size);
      link.appendChild(size);
      box.appendChild(link);
    }
    card.appendChild(box);
  }
  const facts = mk("div", "task-facts");
  for (const [label, value] of [
    ["создано", taskTime(task.createdAt)],
    ["обновлено", taskTime(task.updatedAt)]
  ]) {
    const span = mk("span");
    span.textContent = label + ": " + value;
    facts.appendChild(span);
  }
  card.appendChild(facts);

  if (task.status === "PENDING") {
    const pending = mk("div", "task-pending");
    const reason = mk("div", "reason");
    reason.textContent = task.pendingText || "пауза без текста";
    pending.appendChild(reason);
    const reserve = taskReservationLabel(task, Date.now());
    const label = mk("span", "reservation" + (reserve.expired ? " expired" : ""));
    label.dataset.reserve = "1";
    label.textContent = reserve.text;
    pending.appendChild(label);
    card.appendChild(pending);
  }

  const actions = mk("div", "task-actions");
  for (const spec of taskActions(task, taskState.manager)) {
    const btn = mk("button", spec.danger ? "danger" : "");
    btn.type = "button";
    btn.textContent = spec.label;
    btn.dataset.action = spec.action;
    btn.onclick = () => {
      if (spec.needsText) openTaskTextForm(task, spec.action);
      else runTaskTransition(task.id, spec.action, "", btn);
    };
    actions.appendChild(btn);
  }
  if (task.status === "NEW") {
    const edit = mk("button", "");
    edit.type = "button";
    edit.textContent = "Изменить";
    edit.dataset.action = "edit";
    edit.onclick = () => openTaskForm(task);
    actions.appendChild(edit);
  }
  const active = taskState.historyTask === task.id;
  const history = mk("button", active ? "on" : "");
  history.type = "button";
  history.textContent = "История";
  history.dataset.action = "history";
  history.setAttribute("aria-expanded", String(active));
  history.setAttribute("aria-controls", "taskHistory");
  history.onclick = () => showTaskHistory(task.id);
  actions.appendChild(history);
  const del = mk("button", "danger");
  del.type = "button";
  del.textContent = "Удалить";
  del.dataset.action = "delete";
  del.onclick = () => openTaskDeleteForm(task);
  actions.appendChild(del);
  actions.appendChild(mk("span", "spacer"));
  if (taskCanDive(task)) {
    const dive = mk("button", "");
    dive.type = "button";
    dive.textContent = "Войти";
    dive.onclick = () => diveIntoTask(task);
    actions.appendChild(dive);
  }
  card.appendChild(actions);
  wireTaskDrag(card, task);
  wireTaskDropTarget(card, task);
  return card;
}

function updateReservationLabels() {
  const now = Date.now();
  for (const label of document.querySelectorAll(".task-pending .reservation[data-reserve]")) {
    const card = label.closest(".task-card");
    const task = card && taskState.byId.get(card.dataset.id);
    if (!task) continue;
    const reserve = taskReservationLabel(task, now);
    label.textContent = reserve.text;
    label.classList.toggle("expired", reserve.expired);
  }
  const hint = document.querySelector(".task-form .reservation-hint");
  if (hint && hint.dataset.task) {
    const task = taskState.byId.get(hint.dataset.task);
    if (task) {
      const reserve = taskReservationLabel(task, now);
      hint.hidden = !reserve.expired;
    }
  }
}

function cardButtons(card, busy) {
  card.querySelectorAll(".task-actions button").forEach((btn) => { btn.disabled = busy; });
}

function runTaskTransition(id, action, text, btn) {
  const card = btn && btn.closest(".task-card");
  if (card) cardButtons(card, true);
  return command("task_transition", { id, action, text: text || undefined }).then((r) => {
    if (card) cardButtons(card, false);
    if (!r.success) { meta("task_transition: " + r.error.code + ": " + r.error.message, "error"); return; }
    upsertTask(r.data);
    loadManagerStatus();
    meta("задача #" + id + ": " + action);
  }, () => {
    if (card) cardButtons(card, false);
    meta("task_transition: запрос не удался", "error");
  });
}

// openTaskTextForm serves both pause and answer: both require a non-empty text,
// and both show the field error beside the field before the server is asked.
function openTaskTextForm(task, action) {
  openPanel((action === "pause" ? "Пауза" : "Ответ") + " — #" + task.id, (body) => {
    const form = mk("form", "task-form");
    form.noValidate = true;
    const label = mk("label");
    label.textContent = action === "pause" ? "Причина паузы" : "Ответ агенту";
    const input = mk("textarea");
    input.name = "text";
    input.required = true;
    input.setAttribute("aria-label", label.textContent);
    label.appendChild(input);
    const fieldError = mk("span", "field-error");
    fieldError.setAttribute("role", "alert");
    label.appendChild(fieldError);
    form.appendChild(label);

    if (action === "answer") {
      const hint = mk("div", "reservation-hint");
      hint.classList.add("field-error");
      hint.dataset.task = task.id;
      const reserve = taskReservationLabel(task, Date.now());
      hint.hidden = !reserve.expired;
      hint.textContent = "Бронь слота истекла: после ответа задача ждёт свободный слот.";
      form.appendChild(hint);
    }
    const formError = mk("div", "form-error");
    formError.hidden = true;
    form.appendChild(formError);
    const actions = mk("div", "form-actions");
    const submitBtn = mk("button");
    submitBtn.type = "submit";
    submitBtn.textContent = action === "pause" ? "Пауза" : "Ответить";
    const cancel = mk("button");
    cancel.type = "button";
    cancel.textContent = "Отмена";
    cancel.onclick = () => $("modal").close();
    actions.appendChild(submitBtn);
    actions.appendChild(cancel);
    form.appendChild(actions);

    form.onsubmit = (e) => {
      e.preventDefault();
      if (submitBtn.disabled) return;
      const text = input.value.trim();
      const error = taskTextError(action, text);
      fieldError.textContent = error;
      if (error) { input.focus(); return; }
      submitBtn.disabled = true;
      fieldError.textContent = "";
      formError.hidden = true;
      command("task_transition", { id: task.id, action, text }).then((r) => {
        submitBtn.disabled = false;
        if (!r.success) {
          formError.textContent = r.error.code + ": " + r.error.message;
          formError.hidden = false;
          return;
        }
        $("modal").close();
        // An answer only refreshes the pause reservation; the status change
        // that follows arrives as task_update from the manager.
        if (action !== "answer") upsertTask(r.data);
        loadManagerStatus();
      }, () => {
        submitBtn.disabled = false;
        formError.textContent = "запрос не удался";
        formError.hidden = false;
      });
    };
    body.appendChild(form);
    input.focus();
  }, { form: true });
}

function openTaskForm(task) {
  return loadTaskSettings().then(() => openPanel(task ? "Изменить — #" + task.id : "Создать", (body) => {
    loadProjectSuggestions();
    const form = mk("form", "task-form");
    form.noValidate = true;
    const fields = {};
    const errors = {};
    const addField = (name, text, control) => {
      const label = mk("label");
      label.textContent = text;
      control.name = name;
      label.appendChild(control);
      const err = mk("span", "field-error");
      err.setAttribute("role", "alert");
      label.appendChild(err);
      form.appendChild(label);
      fields[name] = control;
      errors[name] = err;
      control.addEventListener("input", () => { err.textContent = ""; });
    };
    const project = mk("input");
    project.type = "text";
    project.setAttribute("list", "taskProjectList");
    project.placeholder = "/path/to/project";
    project.required = true;
    if (task) project.value = task.project || "";
    addField("project", "Проект", project);
    const description = mk("textarea");
    description.required = true;
    if (task) description.value = task.description || "";
    addField("description", "Описание", description);

    let kept = task && Array.isArray(task.attachments) ? task.attachments.map((a) => Object.assign({}, a)) : [];
    let pending = [];
    const attachSection = mk("div", "task-attach-form");
    const attachTitle = mk("span", "attach-title");
    attachTitle.textContent = "Файлы";
    attachSection.appendChild(attachTitle);
    const fileInput = mk("input");
    fileInput.type = "file";
    fileInput.multiple = true;
    fileInput.name = "files";
    fileInput.setAttribute("aria-label", "Прикрепить файлы");
    const attachList = mk("div", "attach-list");
    const attachError = mk("span", "field-error");
    attachError.setAttribute("role", "alert");
    const paintAttachments = () => {
      attachList.textContent = "";
      for (const [kind, list] of [["kept", kept], ["pending", pending]]) {
        for (let i = 0; i < list.length; i++) {
          const file = list[i];
          const chip = mk("span", "attach-chip");
          const label = mk("span", "name");
          label.textContent = file.name || "attachment";
          chip.appendChild(label);
          const size = mk("span", "size");
          size.textContent = taskFileSize(file.size !== undefined ? file.size : (file.data_b64 ? Math.floor(file.data_b64.length * 3 / 4) : 0));
          chip.appendChild(size);
          const remove = mk("button", "attach-remove");
          remove.type = "button";
          remove.textContent = "×";
          remove.setAttribute("aria-label", "Убрать " + (file.name || "attachment"));
          remove.onclick = () => {
            if (kind === "kept") kept.splice(i, 1);
            else pending.splice(i, 1);
            attachError.textContent = "";
            paintAttachments();
          };
          chip.appendChild(remove);
          attachList.appendChild(chip);
        }
      }
    };
    const addPicked = (picked) => {
      if (!picked.length) return;
      attachError.textContent = "";
      let total = 0;
      for (const file of kept) total += file.size || 0;
      for (const file of pending) total += file.size || 0;
      for (const file of picked) {
        if (kept.length + pending.length >= TASK_MAX_ATTACHMENTS) {
          attachError.textContent = "не более " + TASK_MAX_ATTACHMENTS + " файлов";
          break;
        }
        total += file.size || 0;
        if (total > TASK_MAX_ATTACHMENTS_SIZE) {
          attachError.textContent = "файлы суммарно больше 16 MB";
          break;
        }
        pending.push(file);
      }
      paintAttachments();
    };
    let reading = Promise.resolve();
    const readInput = () => {
      reading = reading.then(() => taskReadFiles(fileInput).then(addPicked, (err) => {
        attachError.textContent = err.message;
      }));
      return reading;
    };
    fileInput.addEventListener("change", readInput);
    paintAttachments();
    attachSection.appendChild(fileInput);
    attachSection.appendChild(attachList);
    attachSection.appendChild(attachError);
    form.appendChild(attachSection);
    const type = mk("select");
    const coding = document.createElement("option");
    coding.value = "coding";
    coding.textContent = "coding";
    const common = document.createElement("option");
    common.value = "common";
    common.textContent = "common";
    type.appendChild(coding);
    type.appendChild(common);
    type.value = task ? (task.type || "coding") : "coding";
    addField("type", "Тип", type);
    const lang = mk("select");
    const inheritLang = document.createElement("option");
    inheritLang.value = "";
    inheritLang.textContent = "из проекта";
    lang.appendChild(inheritLang);
    const none = document.createElement("option");
    none.value = "none";
    none.textContent = "none";
    lang.appendChild(none);
    for (const name of taskState.languages) {
      const option = document.createElement("option");
      option.value = name;
      option.textContent = name;
      lang.appendChild(option);
    }
    if (task && task.lang && !Array.from(lang.options).some((o) => o.value === task.lang)) {
      const option = document.createElement("option");
      option.value = task.lang;
      option.textContent = task.lang;
      lang.appendChild(option);
    }
    lang.value = (task && task.lang) || "none";
    addField("lang", "Шаблон промпта", lang);
    // The form uses the same stone/spark toggle as the rail: two states, no selector.
    let style = task && TASK_STYLES.includes(task.style) ? task.style : "restrained";
    const styleBtn = mk("button", "style-toggle");
    styleBtn.type = "button";
    const paintStyleBtn = () => {
      const other = style === "creative" ? "restrained" : "creative";
      styleBtn.textContent = "";
      styleBtn.appendChild(icon(TASK_STYLE_ICON[style]));
      const label = mk("span");
      label.textContent = TASK_STYLE_LABEL[style];
      styleBtn.appendChild(label);
      styleBtn.title = "change style: " + TASK_STYLE_LABEL[style]
        + " (click for " + TASK_STYLE_LABEL[other] + ")";
      styleBtn.setAttribute("aria-label", styleBtn.title);
      styleBtn.setAttribute("aria-pressed", String(style === "creative"));
    };
    styleBtn.onclick = () => {
      style = style === "creative" ? "restrained" : "creative";
      paintStyleBtn();
      errors.style.textContent = "";
    };
    paintStyleBtn();
    addField("style", "Характер", styleBtn);
    // Editing keeps the stored commit choice unless the checkbox is changed.
    let commitTouched = !!task;
    const commit = mk("input");
    commit.type = "checkbox";
    commit.checked = task ? !!task.commitOnDone : taskCommitDefault(type.value);
    commit.addEventListener("change", () => { commitTouched = true; });
    type.addEventListener("change", () => {
      if (!commitTouched) commit.checked = taskCommitDefault(type.value);
    });
    const commitLabel = mk("label", "task-check");
    commitLabel.appendChild(commit);
    commitLabel.appendChild(document.createTextNode("Делать commit по завершении"));
    form.appendChild(commitLabel);
    const advisor = mk("input");
    advisor.type = "checkbox";
    advisor.checked = !!(task && task.advisor);
    const advisorLabel = mk("label", "task-check");
    advisorLabel.appendChild(advisor);
    advisorLabel.appendChild(document.createTextNode("Включить advisor"));
    form.appendChild(advisorLabel);
    // Model and reasoning effort override the target project's defaults. The
    // model list comes from the catalog of the project named in the form, so
    // changing the project reloads it; effort vocabulary is global.
    const model = mk("select");
    const defaultModel = document.createElement("option");
    defaultModel.value = "";
    defaultModel.textContent = "по умолчанию (проект)";
    model.appendChild(defaultModel);
    if (task && task.model) {
      const stored = document.createElement("option");
      stored.value = task.model;
      stored.textContent = task.model;
      model.appendChild(stored);
      model.value = task.model;
    }
    addField("model", "Модель", model);
    let modelLoadSeq = 0;
    const loadTaskModels = () => {
      const seq = ++modelLoadSeq;
      const target = (project.value || "").trim();
      command("list_models", {}, undefined, target || undefined).then((r) => {
        if (seq !== modelLoadSeq) return;
        if (!r.success || !Array.isArray(r.data)) return;
        const keep = model.value;
        while (model.options.length > 1) model.remove(1);
        for (const entry of r.data) {
          const option = document.createElement("option");
          option.value = entry.id;
          option.textContent = entry.name || entry.id;
          model.appendChild(option);
        }
        if (task && task.model && !Array.from(model.options).some((o) => o.value === task.model)) {
          const option = document.createElement("option");
          option.value = task.model;
          option.textContent = task.model;
          model.appendChild(option);
        }
        if (keep && Array.from(model.options).some((o) => o.value === keep)) {
          model.value = keep;
        } else if (seq === 1 && task && task.model && Array.from(model.options).some((o) => o.value === task.model)) {
          model.value = task.model;
        } else {
          model.value = "";
        }
      }, () => {});
    };
    project.addEventListener("change", loadTaskModels);
    loadTaskModels();
    const effort = mk("select");
    const defaultEffort = document.createElement("option");
    defaultEffort.value = "";
    defaultEffort.textContent = "по умолчанию";
    effort.appendChild(defaultEffort);
    for (const name of taskState.efforts) {
      const option = document.createElement("option");
      option.value = name;
      option.textContent = name;
      effort.appendChild(option);
    }
    if (task && task.reasoningEffort && !Array.from(effort.options).some((o) => o.value === task.reasoningEffort)) {
      const option = document.createElement("option");
      option.value = task.reasoningEffort;
      option.textContent = task.reasoningEffort;
      effort.appendChild(option);
    }
    effort.value = (task && task.reasoningEffort) || "";
    addField("reasoningEffort", "Степень рассуждения", effort);

    const formError = mk("div", "form-error");
    formError.hidden = true;
    form.appendChild(formError);
    const actions = mk("div", "form-actions");
    const submitBtn = mk("button");
    submitBtn.type = "submit";
    submitBtn.textContent = task ? "Сохранить" : "Создать";
    const cancel = mk("button");
    cancel.type = "button";
    cancel.textContent = "Отмена";
    cancel.onclick = () => $("modal").close();
    actions.appendChild(submitBtn);
    actions.appendChild(cancel);
    form.appendChild(actions);

    form.onsubmit = (e) => {
      e.preventDefault();
      if (submitBtn.disabled) return;
      submitBtn.disabled = true;
      formError.hidden = true;
      readInput().then(() => {
        submitBtn.disabled = false;
        if (attachError.textContent) return;
        const values = {
          project: project.value.trim(),
          description: description.value.trim(),
          type: type.value,
          lang: lang.value,
          style: style,
          commitOnDone: commit.checked,
          advisor: advisor.checked,
          model: model.value,
          reasoningEffort: effort.value,
          attachments: kept.concat(pending).map((a) => {
            const out = { name: a.name, mime: a.mime };
            if (a.id) out.id = a.id;
            if (a.size !== undefined) out.size = a.size;
            if (a.createdAt !== undefined) out.createdAt = a.createdAt;
            if (a.data_b64) out.data_b64 = a.data_b64;
            return out;
          })
        };
        const invalid = taskCreateError(values);
        for (const name of ["project", "description", "type", "lang", "style"]) errors[name].textContent = invalid[name] || "";
        if (Object.keys(invalid).length) return;
        submitBtn.disabled = true;
        const payload = task ? Object.assign({ id: task.id }, values) : values;
        command(task ? "task_edit" : "task_create", payload).then((r) => {
        submitBtn.disabled = false;
        if (!r.success) {
          formError.textContent = r.error.code + ": " + r.error.message;
          formError.hidden = false;
          return;
        }
        $("modal").close();
        if (task) {
          upsertTask(r.data);
          meta("задача #" + task.id + ": изменена");
          return;
        }
        meta("задача создана: #" + r.data.id);
        taskState.filters.status = "";
        taskState.filters.project = "";
        $("taskFilterStatus").value = "";
        $("taskFilterProject").value = "";
        loadTasks(true);
        loadManagerStatus();
      }, () => {
        submitBtn.disabled = false;
        formError.textContent = "запрос не удался";
        formError.hidden = false;
      });
      });
    };
    body.appendChild(form);
    (task ? description : project).focus();
  }, { form: true }));
}

function openTaskDeleteForm(task) {
  openPanel("Удалить — #" + task.id, (body) => {
    const form = mk("form", "task-form");
    const final = task.status === "NEW" || task.status === "DONE" || task.status === "CANCELED";
    const warning = mk("div", "form-error");
    warning.textContent = final
      ? "Карточка и история изменений будут удалены без возможности восстановления."
      : "Задача будет отменена, активный ход остановлен, а карточка и история изменений удалены без возможности восстановления.";
    form.appendChild(warning);
    const formError = mk("div", "form-error");
    formError.hidden = true;
    form.appendChild(formError);
    const actions = mk("div", "form-actions");
    const submitBtn = mk("button", "danger");
    submitBtn.type = "submit";
    submitBtn.textContent = "Удалить";
    const cancel = mk("button");
    cancel.type = "button";
    cancel.textContent = "Отмена";
    cancel.onclick = () => $("modal").close();
    actions.appendChild(submitBtn);
    actions.appendChild(cancel);
    form.appendChild(actions);

    form.onsubmit = (e) => {
      e.preventDefault();
      if (submitBtn.disabled) return;
      submitBtn.disabled = true;
      formError.hidden = true;
      command("task_delete", { id: task.id }).then((r) => {
        submitBtn.disabled = false;
        if (!r.success) {
          formError.textContent = r.error.code + ": " + r.error.message;
          formError.hidden = false;
          return;
        }
        $("modal").close();
        if (taskState.historyTask === task.id) closeTaskHistory();
        loadTasks();
        loadManagerStatus();
        meta("задача #" + task.id + ": удалена");
      }, () => {
        submitBtn.disabled = false;
        formError.textContent = "запрос не удался";
        formError.hidden = false;
      });
    };
    body.appendChild(form);
    submitBtn.focus();
  }, { form: true });
}

// The change history lives in the right column of the board: opening a card's
function closeTaskHistory() {
  taskState.historyTask = "";
  taskState.historyGen++;
  const box = $("taskHistory");
  box.hidden = true;
  box.textContent = "";
  $("taskHistoryClose").hidden = true;
  for (const btn of document.querySelectorAll(".task-actions button[data-action='history']")) {
    btn.classList.remove("on");
    btn.setAttribute("aria-expanded", "false");
  }
}

function showTaskHistory(id) {
  if (taskState.historyTask === id) { closeTaskHistory(); return; }
  taskState.historyTask = id;
  const box = $("taskHistory");
  box.hidden = false;
  $("taskHistoryClose").hidden = false;
  for (const btn of document.querySelectorAll(".task-actions button[data-action='history']")) {
    const on = btn.closest(".task-card").dataset.id === id;
    btn.classList.toggle("on", on);
    btn.setAttribute("aria-expanded", String(on));
  }
  loadTaskHistory(id, box);
}

function loadTaskHistory(id, box) {
  const gen = ++taskState.historyGen;
  box.textContent = "загрузка...";
  command("task_get", { id }).then((r) => {
    if (gen !== taskState.historyGen) return;
    if (!r.success) { box.textContent = "task_get: " + r.error.code + ": " + r.error.message; return; }
    box.textContent = "";
    const head = mk("div", "hist-head");
    head.textContent = "История #" + id;
    box.appendChild(head);
    const task = r.data.task || {};
    const sessions = taskSessions(task);
    if (sessions.length) {
      const section = mk("div", "hist-sessions");
      const title = mk("div", "hist-sessions-title");
      title.textContent = "Сессии";
      section.appendChild(title);
      for (const session of sessions) {
        const open = mk("button", "hist-session");
        open.type = "button";
        open.title = session.path;
        open.textContent = session.label + " · " + sessionShortName(session.path);
        open.onclick = () => diveIntoTask(task, session.path);
        section.appendChild(open);
      }
      box.appendChild(section);
    } else {
      const empty = mk("div", "hist-row");
      empty.textContent = "сессий пока нет";
      box.appendChild(empty);
    }
    const events = r.data.events || [];
    if (!events.length) {
      const empty = mk("div", "hist-row");
      empty.textContent = "переходов пока нет";
      box.appendChild(empty);
      return;
    }
    for (const ev of events) {
      const row = mk("div", "hist-row");
      const at = mk("span", "at");
      at.textContent = taskTime(ev.at);
      const move = mk("span", "move");
      move.textContent = (ev.fromStatus || "-") + " -> " + ev.toStatus;
      const actor = mk("span", "actor");
      actor.textContent = ev.actor;
      row.appendChild(at);
      row.appendChild(move);
      row.appendChild(actor);
      if (ev.reason) {
        const reason = mk("span", "reason");
        reason.textContent = ev.reason;
        row.appendChild(reason);
      }
      box.appendChild(row);
    }
  }, () => {
    if (gen === taskState.historyGen) box.textContent = "task_get: запрос не удался";
  });
}

function diveIntoTask(task, sessionPath) {
  const url = projectURL(task.project, task.id, sessionPath || taskTargetSession(task));
  // A new window keeps the board open, and the target rides the URL: a new
  // browsing context does not inherit the opener's sessionStorage. A blocked
  // popup falls back to this tab.
  if (!window.open(url, "_blank")) location.href = url;
}

function showTaskLockNote(id, detail) {
  const old = transcript().querySelector(".lock-note");
  if (old) old.remove();
  const note = mk("div", "block meta lock-note");
  const text = "Проект держит эксклюзивный lock задачи" + (id ? " #" + id : "")
    + ". Ручной prompt и steer отклоняются с busy: наблюдать ход можно, вмешиваться нельзя."
    + (detail ? " " + detail : "");
  note.appendChild(document.createTextNode(text));
  const link = mk("a");
  link.href = boardURL(projectRoot);
  link.onclick = openBoard;
  link.textContent = "К задачам";
  note.appendChild(link);
  transcript().insertBefore(note, transcript().firstChild);
}

// enterTaskTarget runs once after arriving from the board: open the task's
// session only when it is not already current, and say plainly why the project
// refuses manual prompts while a task holds its lock.
function enterTaskTarget() {
  if (!taskParam || !projectParam) return;
  const target = { id: taskParam, project: projectParam, sessionPath: taskSessionParam };
  // The handoff is one-shot, like the sessionStorage it replaced: a reload
  // or a new window from here is a plain project window, not a second entry
  // into the task session.
  const url = new URL(location.href);
  url.searchParams.delete("task");
  url.searchParams.delete("session");
  history.replaceState(null, "", url);
  return historyReady.then(() => {
    const gen = sessionGen;
    command("tasks", { action: "status" }).then((r) => {
      if (r.success && (r.data.locks || []).includes(target.project)) {
        showTaskLockNote(target.id);
      }
    }, () => { /* the lock banner also follows a busy answer */ });
    return command("get_state").then((r) => {
      if (!r.success) { meta("get_state: " + r.error.code + ": " + r.error.message, "error"); return; }
      // A session_change while the state was in flight already switched and
      // loaded the new transcript; the older answer must not undo it.
      if (gen !== sessionGen) return;
      const current = r.data.session_path || "";
      sessionPath = current;
      if (target.sessionPath && current !== target.sessionPath) {
        return command("resume_session", { path: target.sessionPath }).then((res) => {
          if (!res.success) {
            if (res.error.code === "busy") {
              showTaskLockNote(target.id, "Ход идёт в другой сессии проекта: resume_session отклонён с busy.");
            } else {
              meta("resume_session: " + res.error.code + ": " + res.error.message, "error");
            }
            return;
          }
          startSession("задача #" + target.id + ": " + res.data.session_path, res.data.session_path);
        });
      }
      meta("задача #" + target.id + ": открыт живой процесс проекта");
      refreshTaskWidget();
    }, () => meta("get_state: запрос не удался", "error"));
  });
}

function boardListen() {
  if (taskState.source) taskState.source.close();
  const url = "/events?view=tasks&token=" + encodeURIComponent(token);
  const source = new EventSource(url);
  taskState.source = source;
  $("taskConnState").textContent = "connecting";
  source.onopen = () => {
    $("taskConnState").textContent = "connected";
    if (taskState.disconnectedAt && Date.now() - taskState.disconnectedAt >= TASK_RESYNC_GAP_MS) {
      taskState.disconnectedAt = 0;
      loadTasks();
      loadManagerStatus();
    } else {
      taskState.disconnectedAt = 0;
    }
  };
  source.onerror = () => {
    $("taskConnState").textContent = "reconnecting";
    if (!taskState.disconnectedAt) taskState.disconnectedAt = Date.now();
  };
  source.onmessage = (event) => apply(JSON.parse(event.data));
}

function boardApply(event) {
  const data = event.data || {};
  switch (event.type) {
    case "task_update":
      upsertTask(data);
      scheduleManagerStatus();
      break;
    case "task_delete":
      if (taskState.historyTask === data.id) closeTaskHistory();
      loadTasks();
      scheduleManagerStatus();
      break;
    case "log":
      if (data.level === "warn" && /dropped \d+ events/.test(String(data.message || ""))) {
        meta("[" + data.level + "] " + data.message, "error");
        loadTasks();
        loadManagerStatus();
      } else {
        meta("[" + data.level + "] " + data.message, data.level === "error" ? "error" : "");
      }
      break;
    default:
      break;
  }
}

// Boot after all script parts are evaluated: an earlier call from events.js
// would read this part's consts before their initialization.
if (boardMode) initBoard();
