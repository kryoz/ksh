// The review of the project memory: the inbox, the actions over one proposal and
// what a turn carried. The page is a thin client over the memory_review command,
// so a terminal and a browser take the same actions and mean the same thing.

// The three screens of the memory: the proposals that wait, the records that
// are stored, and the numbers the memory keeps about itself. One panel, one tab
// bar, so a review and a browser are the same place.
const memoryTabs = [
  { id: "inbox", label: "Входящие" },
  { id: "notes", label: "Записи" },
  { id: "state", label: "Состояние" },
];

let memoryTab = "inbox";

function showMemoryReview() {
  openMemoryPanel("Память проекта", (body) => {
    body.appendChild(memoryTabBar((id) => {
      memoryTab = id;
      showMemoryReview();
    }));
    const pane = document.createElement("div");
    body.appendChild(pane);
    drawMemoryTab(pane);
  });
}

// memoryTabBar is the row of tabs; the active one is marked, not hidden.
function memoryTabBar(pick) {
  const bar = document.createElement("div");
  bar.className = "memory-tabs";
  for (const tab of memoryTabs) {
    const button = document.createElement("button");
    button.textContent = tab.label;
    if (tab.id === memoryTab) button.className = "on";
    button.onclick = () => pick(tab.id);
    bar.appendChild(button);
  }

  return bar;
}

function drawMemoryTab(pane) {
  if (memoryTab === "notes") return drawMemoryNotes(pane);
  if (memoryTab === "state") return drawMemoryState(pane);

  command("memory_review", { action: "inbox" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    drawMemoryInbox(pane, r.data);
    refreshMemoryBadge();
  });
}

// drawMemoryInbox fills the panel with the proposals and their actions.
function drawMemoryInbox(body, data) {
  body.textContent = "";

  const head = document.createElement("p");
  head.textContent = data.text;
  body.appendChild(head);

  if (!data.items || !data.items.length) return;

  for (const item of data.items) {
    body.appendChild(memoryCard(item));
  }
}
// The browser keeps its filters between opens: a screen that forgets the query
// the user typed is a screen that starts over.
const memoryFilter = { query: "", type: "", staleOnly: false };

const memoryTypes = ["", "decision", "convention", "gotcha", "attempt", "pointer"];

// drawMemoryNotes is the browser of the notes: a search, a type filter, a stale
// filter and one card per record. The stale reason comes from the same check a
// recall runs, so the browser and the turn never disagree about it.
function drawMemoryNotes(pane) {
  pane.textContent = "";

  const controls = document.createElement("div");
  controls.className = "memory-controls";

  const search = document.createElement("input");
  search.className = "memory-search";
  search.placeholder = "поиск по записям";
  search.value = memoryFilter.query;
  search.onkeydown = (event) => {
    if (event.key !== "Enter") return;
    memoryFilter.query = search.value;
    drawMemoryTab(pane);
  };

  const type = document.createElement("select");
  type.className = "memory-type";
  for (const value of memoryTypes) {
    const option = document.createElement("option");
    option.value = value;
    option.textContent = value === "" ? "все типы" : value;
    if (value === memoryFilter.type) option.selected = true;
    type.appendChild(option);
  }
  type.onchange = () => { memoryFilter.type = type.value; drawMemoryTab(pane); };

  const stale = document.createElement("label");
  stale.className = "memory-stale-filter";
  const box = document.createElement("input");
  box.type = "checkbox";
  box.checked = memoryFilter.staleOnly;
  box.onchange = () => { memoryFilter.staleOnly = box.checked; drawMemoryTab(pane); };
  stale.appendChild(box);
  stale.appendChild(document.createTextNode("только устаревшие"));

  const go = document.createElement("button");
  go.textContent = "Найти";
  go.onclick = () => { memoryFilter.query = search.value; drawMemoryTab(pane); };

  controls.appendChild(search);
  controls.appendChild(type);
  controls.appendChild(stale);
  controls.appendChild(go);
  pane.appendChild(controls);

  const list = document.createElement("div");
  pane.appendChild(list);

  command("memory_review", {
    action: "search",
    query: memoryFilter.query,
    type: memoryFilter.type,
    staleOnly: memoryFilter.staleOnly,
  }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    list.textContent = "";
    const head = document.createElement("p");
    head.textContent = r.data.text;
    list.appendChild(head);
    for (const item of r.data.items || []) list.appendChild(memoryNoteCard(item));
  });
}

// memoryNoteCard is one stored record: what it is, how old it is and why it may
// no longer be true.
function memoryNoteCard(item) {
  const card = document.createElement("div");
  card.className = "memory-card" + (item.reason ? " stale" : "");

  const title = document.createElement("div");
  title.className = "memory-title";
  title.textContent = item.id + " [" + item.type + "] " + item.title;
  card.appendChild(title);

  const metaLine = document.createElement("div");
  metaLine.className = "memory-meta";
  metaLine.textContent = item.status + ", обновлена " + item.age +
    (item.reason ? ", " + item.reason : "");
  card.appendChild(metaLine);

  return card;
}

// drawMemoryState is the state screen: the numbers the memory keeps about
// itself. They are the same numbers an exporter would publish, so the screen
// does not depend on monitoring being up.
function drawMemoryState(pane) {
  pane.textContent = "";

  command("memory_review", { action: "stats" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }

    const head = document.createElement("p");
    head.textContent = r.data.text;
    pane.appendChild(head);

    const table = document.createElement("table");
    table.className = "memory-stats";
    for (const [label, value] of memoryStatRows(r.data.stats)) {
      const row = table.insertRow();
      const name = row.insertCell();
      name.textContent = label;
      const number = row.insertCell();
      number.textContent = value;
    }
    pane.appendChild(table);
  });
}

// memoryStatRows is the state as the pairs a screen prints.
function memoryStatRows(stats) {
  if (!stats) return [];

  const rows = [
    ["Записей в notes", String(stats.notes)],
    ["Ждёт разбора", String(stats.inbox)],
    ["В архиве", String(stats.archive)],
    ["Устаревших", stats.stale + " (" + stats.staleShare + ")"],
    ["Ядро памяти", stats.coreBytes + " байт"],
  ];
  if (stats.inboxOldest) rows.push(["Самая старая ждёт", stats.inboxOldest]);
  rows.push(
    ["Предложений за сессию", String(stats.proposals)],
    ["Доля принятых", stats.promoteShare],
    ["Чтений памяти", String(stats.recalls)],
    ["Средняя задержка", stats.recallAvg],
    ["Размер инъекции", stats.injectedAvg],
    ["Оценка полезно", String((stats.feedback || {}).useful || 0)],
    ["Оценка мимо", String((stats.feedback || {}).miss || 0)],
  );

  return rows;
}

// memoryCard is one proposal: what it says, what it changes and the two buttons.
function memoryCard(item) {
  const card = document.createElement("div");
  card.className = "memory-card";

  const title = document.createElement("div");
  title.className = "memory-title";
  title.textContent = item.id + " [" + item.type + "] " + item.title;
  card.appendChild(title);

  const metaLine = document.createElement("div");
  metaLine.className = "memory-meta";
  metaLine.textContent = "ждёт " + item.age + (item.updateOf ? ", обновление " + item.updateOf : "");
  card.appendChild(metaLine);

  if (item.suggestionAction) {
    const suggestion = document.createElement("div");
    suggestion.className = "memory-suggestion";
    const target = item.suggestionTarget ? " -> " + item.suggestionTarget : "";
    const reason = item.suggestionReason ? ": " + item.suggestionReason : "";
    suggestion.textContent = "Консолидатор: " + item.suggestionAction + target + reason;
    card.appendChild(suggestion);
  }

  if (item.diff) {
    const diff = document.createElement("pre");
    diff.className = "memory-diff";
    diff.textContent = item.diff;
    card.appendChild(diff);
  }

  const actions = document.createElement("div");
  actions.className = "memory-actions";

  const promote = document.createElement("button");
  promote.textContent = "Принять";
  promote.onclick = () => memoryAction("promote", item);
  actions.appendChild(promote);

  const reject = document.createElement("button");
  reject.className = "danger";
  reject.textContent = "Отклонить";
  reject.onclick = () => memoryAction("reject", item);
  actions.appendChild(reject);

  card.appendChild(actions);

  return card;
}

// memoryAction runs one decision over one proposal and redraws the panel: a
// review that does not show its own result is a review the user cannot follow.
// A record the web wrote is promoted only on an explicit yes, like the CLI's
// --confirm-web: a page that told the agent to write a memory is not a decision.
function memoryAction(action, item) {
  const params = { action: action, recordId: item.id };
  if (action === "promote" && item.origin === "agent-web" && !confirm(
      "Запись написана из веба. Принять её в память проекта?")) return;
  params.confirmWeb = action === "promote";
  command("memory_review", params).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    meta(r.data.text);
    showMemoryReview();
  });
}

// openMemoryPanel opens the modal with a title and a builder, the way the chip
// detail opens it: one dialog, one place a panel is drawn.
function openMemoryPanel(title, build) {
  $("sessionsDeleteAll").hidden = true;
  $("modalTitle").textContent = title;

  const body = $("modalBody");
  body.textContent = "";
  build(body);
  $("modal").showModal();
}

// refreshMemoryBadge puts the number of proposals in the header: an inbox nobody
// opens is the failure mode the indicator exists to catch. A project with no
// memory answers unsupported once; the badge stops asking after that instead of
// turning every page load into a refused request.
let memoryBadgeOff = false;

function refreshMemoryBadge() {
  if (memoryBadgeOff) return;
  command("memory_review", { action: "inbox" }).then((r) => {
    const el = $("memory");
    if (!r.success) {
      memoryBadgeOff = true;
      if (el) { el.textContent = ""; el.title = ""; }
      return;
    }
    if (!el) return;
    if (!r.data.count) {
      el.textContent = "";
      el.title = "";
      return;
    }
    el.textContent = "memory " + r.data.count;
    el.title = "самая старая ждёт " + r.data.oldest;
    el.className = "state warn";
  });
}