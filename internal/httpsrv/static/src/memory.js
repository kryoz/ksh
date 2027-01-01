// The review of the project memory: the inbox, the actions over one proposal and
// what a turn carried. The page is a thin client over the memory_review command,
// so a terminal and a browser take the same actions and mean the same thing.

// The three screens of the memory: the proposals that wait, the records that
// are stored, and the numbers the memory keeps about itself. One panel, one tab
// bar, so a review and a browser are the same place.
const memoryTabs = [
  { id: "inbox", label: "Входящие" },
  { id: "notes", label: "Записи" },
  { id: "archive", label: "Архив" },
  { id: "state", label: "Состояние" },
];

// memoryPageSize is how many records one load brings, the same page size as
// the session picker: the panel opens on a page and the rest come on
// "Показать ещё", instead of the whole memory.
const memoryPageSize = 30;
let memoryTab = "inbox";
// memoryPane is the pane of the open memory panel, so an inbox arrival can
// redraw the list the user is looking at. Null when the panel is closed.
let memoryPane = null;
// memoryInboxLoaded is how many inbox proposals the open panel has shown,
// so a memory_inbox arrival reloads the loaded pages instead of dropping
// the user back to the first page. Reset when the panel opens.
let memoryInboxLoaded = 0;

function showMemoryReview() {
  openPanel("Память проекта", (body) => {
    memoryInboxLoaded = 0;
    body.appendChild(memoryTabBar((id) => {
      memoryTab = id;
      showMemoryReview();
    }));
    const pane = document.createElement("div");
    body.appendChild(pane);
    memoryPane = pane;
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
  if (memoryTab === "notes") return drawMemoryNotes(pane, "notes");
  if (memoryTab === "archive") return drawMemoryNotes(pane, "archive");
  if (memoryTab === "state") return drawMemoryState(pane);

  loadMemoryInbox(pane);
}

// loadMemoryInbox loads the inbox for the panel: the first page on a fresh
// open, and on a memory_inbox redraw the pages already shown, fetched in
// memoryPageSize steps so a feed past the server cap comes back whole.
function loadMemoryInbox(pane) {
  const want = memoryInboxLoaded > 0 ? memoryInboxLoaded : memoryPageSize;
  const items = [];
  let first = null;
  const step = (offset) => command("memory_review", {
    action: "inbox", limit: memoryPageSize, offset: offset,
  }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    if (!first) first = r.data;
    items.push(...(r.data.items || []));
    if (items.length >= want || items.length >= (r.data.total || items.length)) {
      drawMemoryInbox(pane, Object.assign({}, first, { items: items }));
      refreshMemoryBadge();
      return;
    }
    return step(items.length);
  });
  step(0);
}

// drawMemoryInbox fills the panel with the first page of proposals and a
// "Показать ещё" for the rest: the inbox is paged like the notes browser.
function drawMemoryInbox(body, data) {
  body.textContent = "";

  const head = document.createElement("p");
  head.textContent = data.text;
  body.appendChild(head);

  if (!data.items || !data.items.length) return;

  const list = document.createElement("div");
  body.appendChild(list);
  for (const item of data.items) {
    list.appendChild(memoryCard(item));
  }
  memoryInboxLoaded = data.items.length;
  if (data.items.length < (data.total || data.items.length)) {
    memoryLoadMore(list, (offset) => command("memory_review", {
      action: "inbox", limit: memoryPageSize, offset: offset,
    }), memoryCard, data.items.length, data.total || data.items.length, (loaded) => { memoryInboxLoaded = loaded; });
  }
}

// memoryLoadMore adds a "Показать ещё" after a list: it fetches the next page
// at the number already shown and appends it, like the session picker, and
// drops itself once the loaded count reaches the total. fetchPage takes the
// offset; onLoaded, when given, tracks the loaded count for a redraw.
function memoryLoadMore(list, fetchPage, renderItem, loaded, total, onLoaded) {
  const button = document.createElement("button");
  button.className = "memory-more";
  button.textContent = "Показать ещё";
  button.onclick = () => {
    button.disabled = true;
    fetchPage(loaded).then((r) => {
      if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); button.disabled = false; return; }
      const page = r.data.items || [];
      for (const item of page) list.appendChild(renderItem(item));
      loaded += page.length;
      if (r.data.total) total = r.data.total;
      if (onLoaded) onLoaded(loaded);
      if (loaded >= total) button.remove(); else button.disabled = false;
    });
  };
  list.after(button);
}
// The browser keeps its filters between opens: a screen that forgets the query
// the user typed is a screen that starts over.
const memoryFilter = { query: "", type: "", staleOnly: false };

const memoryTypes = ["", "decision", "convention", "gotcha", "attempt", "pointer"];

// drawMemoryNotes is the browser of the notes: a search, a type filter, a stale
// filter and one card per record. The stale reason comes from the same check a
// recall runs, so the browser and the turn never disagree about it.
function drawMemoryNotes(pane, tier) {
  tier = tier || "notes";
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
  if (tier === "notes") {
    const consolidate = document.createElement("button");
    consolidate.textContent = "Консолидировать записи";
    consolidate.title = "Проверить принятые записи на дубли и устаревшие: тихие stale-пометки снимутся правилом без модели, а модель предложит keep, merge_into, supersede или archive, и подсказки применятся автоматически, без подтверждения. То же, что ksh mem consolidate --notes";
    consolidate.onclick = () => runMemoryConsolidation();
    controls.appendChild(consolidate);
  }
  pane.appendChild(controls);

  const list = document.createElement("div");
  pane.appendChild(list);

  const fetchPage = (offset) => command("memory_review", {
    action: "search",
    tier: tier,
    query: memoryFilter.query,
    type: memoryFilter.type,
    staleOnly: tier === "notes" && memoryFilter.staleOnly,
    limit: memoryPageSize,
    offset: offset,
  });
  fetchPage(0).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const head = document.createElement("p");
    head.textContent = r.data.text;
    list.appendChild(head);
    for (const item of r.data.items || []) list.appendChild(memoryNoteCard(item, tier));
    if ((r.data.items || []).length < (r.data.total || 0)) {
      memoryLoadMore(list, fetchPage, (item) => memoryNoteCard(item, tier),
        (r.data.items || []).length, r.data.total || 0);
    }
  });
}

// runMemoryConsolidation asks before it spends a model call, then opens the
// log modal and runs the notes consolidation into it. The suggestions apply
// at once, so the log is the record of what changed, not a list to approve.
function runMemoryConsolidation() {
  command("memory_review", { action: "search", tier: "notes", status: "active" }).then((r) => {
    const count = r.success && r.data ? r.data.count : 0;
    const what = count ? count + " принятых записей" : "принятые записи";
    if (!confirm("Запустить консолидацию " + what + "? Тихие stale-пометки снимутся правилом без модели, а модель проверит дубли и остальные устаревшие записи; подсказки (keep, merge_into, supersede, archive) применятся автоматически, без подтверждения. Изменения видны в логе и в консолидациях.log.")) return;
    openPanel("Консолидация памяти", (body) => {
      const status = document.createElement("p");
      status.textContent = "Проверка записей… модель работает, это может занять время.";
      body.appendChild(status);
      const log = document.createElement("div");
      log.className = "consol-log";
      body.appendChild(log);
      const close = document.createElement("button");
      close.textContent = "Закрыть и вернуться к записям";
      close.disabled = true;
      close.onclick = () => showMemoryReview();
      body.appendChild(close);
      command("memory_review", { action: "consolidate_notes" }).then((res) => {
        close.disabled = false;
        if (!res.success) {
          status.textContent = "Консолидация не удалась.";
          const line = document.createElement("div");
          line.className = "consol-line err";
          line.textContent = res.error.code + ": " + res.error.message;
          log.appendChild(line);
          return;
        }
        status.textContent = res.data.text;
        drawConsolidationLog(log, res.data);
      });
    });
  });
}

// drawConsolidationLog renders one run as readable lines: what happened to
// each record, grouped by outcome, with the reason the model gave.
function drawConsolidationLog(log, data) {
  const items = data.items || [];
  if (!items.length) {
    const line = document.createElement("div");
    line.className = "consol-line";
    line.textContent = "Изменений нет: все записи актуальны.";
    log.appendChild(line);
    return;
  }
  const labels = {
    keep: "оставлена",
    merge_into: "слита в",
    supersede: "заменена на",
    archive: "в архив",
    confirm: "stale снят правилом",
    "confirm-error": "stale: ошибка правила",
  };
  for (const item of items) {
    const line = document.createElement("div");
    const verb = labels[item.suggestionAction] || item.suggestionAction;
    const target = item.suggestionTarget ? " " + item.suggestionTarget : "";
    const reason = item.suggestionReason ? " — " + item.suggestionReason : "";
    if (item.applyError) {
      line.className = "consol-line err";
      line.textContent = "✗ " + item.id + ": " + verb + target + reason + " (ошибка: " + item.applyError + ")";
    } else if (item.applied) {
      line.className = "consol-line ok";
      line.textContent = "✓ " + item.id + ": " + verb + target + reason + " (применено)";
    } else {
      line.className = "consol-line";
      line.textContent = "• " + item.id + ": " + verb + target + reason;
    }
    log.appendChild(line);
  }
  const note = document.createElement("p");
  note.className = "consol-note";
  note.textContent = "Полный лог прогонов записан в consolidations.log в корне памяти проекта.";
  log.appendChild(note);
}

// memoryNoteCard is one stored record: what it is, how old it is and why it may
// no longer be true.
function memoryNoteCard(item, tier) {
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

  if (tier === "notes" && item.suggestionAction) {
    const suggestion = document.createElement("div");
    suggestion.className = "memory-suggestion";
    const target = item.suggestionTarget ? " -> " + item.suggestionTarget : "";
    const reason = item.suggestionReason ? ": " + item.suggestionReason : "";
    suggestion.textContent = "Консолидатор: " + item.suggestionAction + target + reason;
    card.appendChild(suggestion);
  }
  const actions = document.createElement("div");
  actions.className = "memory-actions";

  if (tier === "archive") {
    actions.appendChild(memoryButton("Вернуть",
      "Вернуть запись в notes; она снова попадёт в recall",
      () => memoryAction("unarchive", item)));
  } else {
  // The decisions a review owes a stored record, the same the CLI offers:
  // refresh the hashes, rewrite the text, retire it under a replacement, retire
  // it for good. A confirm rides only with a stale record: it is the answer to
  // the mark, and a record without one has nothing to confirm.
  if (item.suggestionAction) {
    actions.appendChild(memoryButton("Применить подсказку",
      "Применить подсказку консолидатора: keep снимает её, merge_into/supersede помечают запись заменённой, archive уводит в архив",
      () => memoryAction("apply_suggestion", item)));
  }
  if (item.reason) {
    actions.appendChild(memoryButton("Подтвердить",
      "Записать свежие хеши источников: запись всё ещё про текущий код",
      () => memoryAction("confirm", item)));
  }
  actions.appendChild(memoryButton("Переписать",
    "Изменить текст записи; запись пройдёт через Gate",
    () => memoryEditForm(card, item)));
  actions.appendChild(memoryButton("Заменить",
    "Пометить запись заменённой другой; файл остаётся",
    () => memorySupersedeForm(card, item)));
  actions.appendChild(memoryButton("В архив",
    "Убрать запись из recall; файл переедет в archive/",
    () => memoryAction("archive", item)));
  actions.appendChild(memoryButton("Удалить",
    "Стереть запись из памяти проекта; обратный ход - В архив",
    () => memoryAction("delete", item), "danger"));
  }
  card.appendChild(actions);

  memoryDetailToggle(card, item);
  return card;
}

// memoryButton is one action of a card. Every decision of the review is a button
// of the same shape, so the shape is written once.
function memoryButton(label, title, onClick, cls) {
  const button = document.createElement("button");
  button.textContent = label;
  button.title = title;
  button.onclick = onClick;
  if (cls) button.className = cls;

  return button;
}

// memorySupersedeForm asks which record replaces this one: an identifier nobody
// can copy from anywhere is not a choice, so the form lists the active records of
// the memory by title and the human picks one.
function memorySupersedeForm(card, item) {
  const opened = card.querySelector(".memory-replace");
  if (opened) {
    opened.remove();

    return;
  }

  const form = document.createElement("div");
  form.className = "memory-edit memory-replace";
  form.textContent = "Читаю записи...";
  card.appendChild(form);

  command("memory_review", { action: "search", status: "active" }).then((r) => {
    if (!r.success) {
      form.textContent = r.error.code + ": " + r.error.message;

      return;
    }
    fillMemorySupersede(form, r.data.items || [], item);
  });
}

// fillMemorySupersede lists the candidates: every active note but this one, the
// title first and the identifier after it, so the choice is read and not guessed.
function fillMemorySupersede(form, items, item) {
  form.textContent = "";

  const row = document.createElement("label");
  row.className = "memory-edit-row";
  const name = document.createElement("span");
  name.textContent = "заменяет запись";
  const pick = document.createElement("select");
  for (const candidate of items) {
    if (candidate.id === item.id) continue;
    const option = document.createElement("option");
    option.value = candidate.id;
    option.textContent = candidate.title + " [" + candidate.id + "]";
    pick.appendChild(option);
  }
  row.appendChild(name);
  row.appendChild(pick);
  form.appendChild(row);

  if (!pick.options.length) {
    form.textContent = "Активных записей для замены нет.";

    return;
  }

  const actions = document.createElement("div");
  actions.className = "memory-edit-actions";
  const ok = document.createElement("button");
  ok.textContent = "Заменить";
  ok.onclick = () => memoryAction("supersede", item, { target: pick.value });
  const cancel = document.createElement("button");
  cancel.textContent = "Отменить";
  cancel.onclick = () => form.remove();
  actions.appendChild(ok);
  actions.appendChild(cancel);
  form.appendChild(actions);
}

// memoryEditForm is the rewrite of a record: the fields open under their labels,
// filled from the server, and the same button pressed again closes the form.
function memoryEditForm(card, item) {
  const opened = card.querySelector(".memory-edit");
  if (opened) {
    opened.remove();

    return;
  }

  const form = document.createElement("div");
  form.className = "memory-edit";
  form.textContent = "Читаю запись...";
  card.appendChild(form);

  command("memory_review", { action: "detail", recordId: item.id }).then((r) => {
    if (!r.success) {
      form.textContent = r.error.code + ": " + r.error.message;

      return;
    }
    fillMemoryEdit(form, (r.data.items || [])[0], item);
  });
}

// fillMemoryEdit builds one box per editable field and posts the values back
// under the names the server sent: a form that named the fields of a record on
// its own would drift from it.
function fillMemoryEdit(form, detail, item) {
  form.textContent = "";

  const boxes = [];
  for (const field of (detail || {}).editable || []) {
    const row = document.createElement("label");
    row.className = "memory-edit-row";
    const name = document.createElement("span");
    name.textContent = field.label;
    const box = document.createElement(field.name === "title" ? "input" : "textarea");
    box.value = field.value || "";
    boxes.push([field.name, box]);
    row.appendChild(name);
    row.appendChild(box);
    form.appendChild(row);
  }

  const actions = document.createElement("div");
  actions.className = "memory-edit-actions";
  const save = document.createElement("button");
  save.textContent = "Сохранить";
  save.onclick = () => {
    const edits = {};
    for (const [name, box] of boxes) edits[name] = box.value;
    memoryAction("update", item, { edits });
  };
  const cancel = document.createElement("button");
  cancel.textContent = "Отменить";
  cancel.onclick = () => form.remove();
  actions.appendChild(save);
  actions.appendChild(cancel);
  form.appendChild(actions);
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

    const reindex = document.createElement("button");
    reindex.textContent = "Пересобрать индекс";
    reindex.title = "Пересобрать индекс поиска из файлов записей: то же, что ksh mem reindex";
    reindex.onclick = () => {
      reindex.disabled = true;
      command("memory_review", { action: "reindex" }).then((r) => {
        if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); reindex.disabled = false; return; }
        meta(r.data.text);
        showMemoryReview();
      });
    };
    pane.appendChild(reindex);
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
  memoryDetailToggle(card, item);

  return card;
}

// memoryDetailToggle makes the title of a card the handle of its detail: the
// fields a list leaves out are read on the first open, so a list of proposals
// stays cheap and an opened record is complete.
function memoryDetailToggle(card, item) {
  const title = card.querySelector(".memory-title");
  title.classList.add("memory-toggle");
  title.setAttribute("role", "button");
  title.tabIndex = 0;
  title.setAttribute("aria-expanded", "false");
  title.title = "Показать запись целиком";

  let open = null;
  let inflight = null;

  const toggle = () => {
    if (open) {
      open.remove();
      open = null;
      title.classList.remove("open");
      title.setAttribute("aria-expanded", "false");
      return;
    }

    open = document.createElement("div");
    open.className = "memory-detail";
    open.textContent = "Читаю запись...";
    card.appendChild(open);
    title.classList.add("open");
    title.setAttribute("aria-expanded", "true");

    // One read per card: a close and a fast reopen reuse the answer in flight.
    if (!inflight) {
      inflight = command("memory_review", { action: "detail", recordId: item.id })
        .then((r) => {
          inflight = null;
          // A card closed while the answer was in flight has nothing left to fill.
          if (!open) return;
          if (!r.success) {
            open.textContent = r.error.code + ": " + r.error.message;
            return;
          }
          fillMemoryDetail(open, (r.data.items || [])[0]);
        });
    }
  };
  title.onclick = toggle;
  title.onkeydown = (ev) => {
    if (ev.key === "Enter" || ev.key === " ") {
      ev.preventDefault();
      toggle();
    }
  };
}

// fillMemoryDetail writes the fields of one record into the open block. The
// labels come from the server: a client that named the fields of a record on its
// own would drift from it.
function fillMemoryDetail(box, item) {
  box.textContent = "";

  for (const field of (item || {}).detail || []) {
    const row = document.createElement("div");
    row.className = "memory-detail-row";
    const name = document.createElement("span");
    name.className = "memory-detail-name";
    name.textContent = field.label;
    const text = document.createElement("span");
    text.className = "memory-detail-value";
    text.textContent = field.value;
    row.appendChild(name);
    row.appendChild(text);
    box.appendChild(row);
  }
}

// memoryAction runs one decision over one record and redraws the panel: a review
// that does not show its own result is a review the user cannot follow. The extra
// carries what the action aims at beyond the record: the replacement of a
// supersede, the fields of a rewrite.
// A record the web wrote is promoted only on an explicit yes, like the CLI's
// --confirm-web: a page that told the agent to write a memory is not a decision.
function memoryAction(action, item, extra) {
  const params = Object.assign({ action: action, recordId: item.id }, extra || {});
  if (action === "promote" && item.origin === "agent-web" && !confirm(
      "Запись написана из веба. Принять её в память проекта?")) return;
  if (action === "archive" && !confirm(
      "Убрать запись " + item.id + " из recall? Файл переедет в archive/.")) return;
  if (action === "delete" && !confirm(
      "Удалить запись " + item.id + " из памяти проекта? Файл записи будет стёрт безвозвратно.")) return;
  params.confirmWeb = action === "promote" || action === "delete";
  command("memory_review", params).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    meta(r.data.text);
    showMemoryReview();
  });
}

// refreshMemoryBadge puts the number of proposals in the header: an inbox nobody
// opens is the failure mode the indicator exists to catch. A project with no
// memory answers unsupported once; the badge stops asking after that instead of
// turning every page load into a refused request.
let memoryBadgeOff = false;

function refreshMemoryBadge() {
  if (memoryBadgeOff) return;
  command("memory_review", { action: "inbox" }).then((r) => {
    const el = $("memoryBtn");
    if (!r.success) {
      memoryBadgeOff = true;
      if (el) {
        const badge = el.querySelector(".count");
        if (badge) badge.remove();
        el.title = "project memory inbox";
        el.setAttribute("aria-label", "project memory inbox");
      }
      return;
    }
    if (!el) return;
    let badge = el.querySelector(".count");
    if (!r.data.count) {
      if (badge) badge.remove();
      el.title = "project memory inbox";
      el.setAttribute("aria-label", "project memory inbox");
      return;
    }
    if (!badge) {
      badge = mk("span", "count");
      el.appendChild(badge);
    }
    badge.textContent = String(r.data.count);
    el.title = "самая старая ждёт " + r.data.oldest;
    el.setAttribute("aria-label", "project memory inbox: " + r.data.count);
  });
}