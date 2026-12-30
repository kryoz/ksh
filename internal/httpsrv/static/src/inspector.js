// The request inspector: the pre-flight analytics of the request the agent is about
// to send. Every number is taken from the analysis report as the core measured it,
// so the panel and the terminal read one measurement; the panel only draws it, and
// it draws it as a dashboard - a window gauge and a stack of the parts over the
// tables - because a reader opens the inspector to decide about a compaction, not
// to read JSON.

// The four parts the prompt is built of, in the order of the request. The colors
// are the hues of the sheet, so the stack and the legend of the layers table speak
// the same language.
const INSP_PARTS = [
  { key: "system_tokens", name: "система", color: "system" },
  { key: "tools_tokens", name: "схемы", color: "tools" },
  { key: "history_tokens", name: "история", color: "history" },
  { key: "tail_tokens", name: "хвост", color: "tail" },
];

function showInspector() {
  openPanel("Инспектор запроса", (body) => {
    const note = mk("p", "insp-note");
    note.textContent = "Считаю запрос...";
    body.appendChild(note);
    command("analyze_request").then((r) => {
      if (!r.success) {
        note.textContent = r.error.code + ": " + r.error.message;
        return;
      }
      body.textContent = "";
      drawInspector(body, r.data.report || {}, r.data.verdict);
    });
  });
}

function drawInspector(body, report, verdict) {
  const totals = report.totals || {};
  body.appendChild(inspHead(report, verdict, totals));
  body.appendChild(inspPanel("Состав запроса", "", inspParts(totals)));

  const signals = report.signals || [];
  body.appendChild(inspPanel("Сигналы", signals.length ? String(signals.length) : "",
    inspSignals(signals)));

  const sections = report.sections || [];
  body.appendChild(inspPanel("Слои запроса", layersMeta(sections, totals),
    inspLayers(sections)));

  const tools = report.tools || {};
  body.appendChild(inspPanel("Схемы инструментов", statMeta(tools),
    inspTools(tools), { fold: true, open: false }));

  const history = report.history || {};
  body.appendChild(inspPanel("История", statMeta(history),
    inspHistory(history), { fold: true, open: false }));

  body.appendChild(inspPanel("Кеш промпта", "", inspCache(report.cache || {})));
  body.appendChild(inspRaw(report, verdict));
}

// inspPanel is one block of the inspector: the frame and the head of a modal panel,
// so the inspector sits in the dialog the way the args and the result of a call do.
function inspPanel(title, metaText, node, opts) {
  const o = opts || {};
  const box = mk(o.fold ? "details" : "div", "panel");
  const head = mk(o.fold ? "summary" : "h4");
  head.appendChild(mkSpan("name", title));
  if (metaText) head.appendChild(mkSpan("meta", metaText));
  box.appendChild(head);
  box.appendChild(node);
  if (o.fold) box.open = !!o.open;
  return box;
}

// inspHead is the line the reader acts on: the verdict, the model, and the share of
// the window the request fills.
function inspHead(report, verdict, totals) {
  const v = verdict || report.verdict || "ok";
  const box = mk("div", "insp-head");
  box.appendChild(mkSpan("insp-verdict " + v, verdictLabel(v)));
  box.appendChild(mkSpan("insp-model", report.model_id || "?"));

  const window = totals.context_window || 0;
  const used = totals.window_used || 0;
  const gauge = mk("div", "insp-gauge" + (used >= 0.85 ? " warn" : used >= 0.7 ? " mid" : ""));
  const fill = mk("span", "fill");
  fill.style.width = window ? Math.min(100, Math.max(2, Math.round(used * 100))) + "%" : "0";
  gauge.appendChild(fill);
  const label = mkSpan("cap", window
    ? "окно " + Math.round(used * 100) + "%  ·  " + kfmt(totals.prompt_tokens || 0) + " / " + kfmt(window)
    : "окно контекста не задано");
  gauge.appendChild(label);
  box.appendChild(gauge);

  // The counts are an estimate until the endpoint calibrates it: a reader who sees
  // a share they cannot trust must know the calibration the share carries.
  if (totals.token_factor && Math.abs(totals.token_factor - 1) > 0.0005) {
    const cal = mkSpan("insp-cal", "x" + totals.token_factor.toFixed(3));
    cal.title = "калибровка оценки токенов";
    box.appendChild(cal);
  }
  return box;
}

function verdictLabel(verdict) {
  if (verdict === "block") return "блок";
  if (verdict === "warn") return "внимание";
  return "ок";
}

// inspParts is the prompt as one bar of its parts and the legend that names them.
// The bar is measured against the whole prompt, so what the four parts leave over
// is visible as the empty of the bar and not swallowed by normalization.
function inspParts(totals) {
  const total = totals.prompt_tokens || 0;
  const box = mk("div", "insp-parts");

  const stack = mk("div", "insp-stack");
  for (const part of INSP_PARTS) {
    const tokens = totals[part.key] || 0;
    if (!tokens) continue;
    const seg = mk("span", "seg " + part.color);
    seg.style.width = (100 * tokens / Math.max(total, 1)).toFixed(2) + "%";
    seg.title = part.name + " " + kfmt(tokens) + " tok";
    stack.appendChild(seg);
  }
  box.appendChild(stack);

  const legend = mk("div", "insp-legend");
  for (const part of INSP_PARTS) {
    const tokens = totals[part.key] || 0;
    const item = mk("span", "item " + part.color);
    item.appendChild(mk("i", "swatch"));
    item.appendChild(mkSpan("name", part.name));
    item.appendChild(mkSpan("value", kfmt(tokens)));
    item.appendChild(mkSpan("share", total ? Math.round(100 * tokens / total) + "%" : "-"));
    legend.appendChild(item);
  }
  box.appendChild(legend);
  return box;
}

// inspSignals is the findings of the rules: severity, code, the layer it names, the
// words of the finding and the action that removes it.
function inspSignals(signals) {
  const box = mk("div", "insp-signals");
  if (!signals.length) {
    box.appendChild(mkSpan("insp-none", "сигналов нет"));
    return box;
  }
  for (const signal of signals) {
    const card = mk("div", "insp-signal " + (signal.severity || "info"));
    const line = mk("div", "line");
    line.appendChild(mkSpan("sev", severityLabel(signal.severity)));
    line.appendChild(mkSpan("code", signal.code || ""));
    if (signal.section) line.appendChild(mkSpan("section", signal.section));
    if (signal.tokens) line.appendChild(mkSpan("tokens", kfmt(signal.tokens) + " tok"));
    card.appendChild(line);
    card.appendChild(mkSpan("msg", signal.message || ""));
    if (signal.fix) card.appendChild(mkSpan("fix", "исправление: " + signal.fix));
    box.appendChild(card);
  }
  return box;
}

function severityLabel(severity) {
  if (severity === "block") return "блок";
  if (severity === "warn") return "внимание";
  return "инфо";
}

function layersMeta(sections, totals) {
  const parts = [sections.length + " слоёв", kfmt(totals.prompt_tokens || 0) + " tok"];
  return parts.join(" · ");
}

function statMeta(stat) {
  const parts = [];
  if (stat.count) parts.push(stat.count + " схем");
  if (stat.messages) parts.push(stat.messages + " сообщений");
  if (stat.tokens) parts.push(kfmt(stat.tokens) + " tok");
  if (stat.share) parts.push(Math.round(stat.share * 100) + "% окна");
  return parts.join(" · ");
}

// inspLayers is the prompt by layers, in the order the request builds them: the share
// bar is what a reader scans for the heavy piece. A row opens on its slot name and
// carries the words of the layer below, so the numbers and the text of a layer are
// one click apart; the path and the hash ride the row as its title.
function inspLayers(sections) {
  if (!sections.length) return inspEmpty("слоёв нет");
  const table = mk("table", "insp-table");
  const head = mk("thead");
  const headRow = mk("tr");
  for (const name of ["слой", "область", "объём", "доля", "кеш"]) {
    headRow.appendChild(cell(name, name === "доля" ? "share" : ""));
  }
  head.appendChild(headRow);
  table.appendChild(head);

  const body = mk("tbody");
  for (const section of sections) body.appendChild(layerRow(section));
  table.appendChild(body);
  return table;
}

// layerRow is one layer of the request: the row of the table, and the text of
// the layer under it once the slot name is clicked. The text arrives with the
// report, so an open row costs no request of its own.
function layerRow(section) {
  const row = mk("tr", "insp-layer");
  if (section.path) row.title = section.path + (section.hash ? "\n" + section.hash : "");
  const name = mk("td", "slot");
  const label = mk("span", "name");
  label.textContent = section.slot || "?";
  name.appendChild(label);
  row.appendChild(name);
  row.appendChild(cell(section.scope || "", "scope"));
  row.appendChild(cell(kfmt(section.tokens || 0) + " tok", "value"));
  row.appendChild(shareCell(section.share || 0));
  row.appendChild(cell(section.cacheable ? "кеш" : "менл.",
    "tag " + (section.cacheable ? "on" : "off")));

  if (section.text) {
    label.setAttribute("role", "button");
    label.setAttribute("aria-expanded", "false");
    label.tabIndex = 0;
    label.title = "показать текст слоя";
    const detail = mk("tr", "insp-layer-text");
    const cellEl = mk("td");
    cellEl.colSpan = 5;
    cellEl.appendChild(plainBlock(section.text));
    detail.appendChild(cellEl);
    detail.hidden = true;
    const toggle = () => {
      detail.hidden = !detail.hidden;
      label.classList.toggle("open", !detail.hidden);
      label.setAttribute("aria-expanded", String(!detail.hidden));
    };
    label.onclick = toggle;
    label.onkeydown = (ev) => {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        toggle();
      }
    };
    // A fragment, not a wrapper element: a tbody inside a tbody is not valid
    // table markup and the browser drops the row out of the table.
    const frag = document.createDocumentFragment();
    frag.appendChild(row);
    frag.appendChild(detail);
    return frag;
  }
  return row;
}

function shareCell(share) {
  const td = mk("td", "share");
  const bar = mk("span", "bar");
  const fill = mk("span", "fill");
  fill.style.width = Math.min(100, Math.max(share > 0 ? 2 : 0, Math.round(share * 100 * 4))) + "%";
  bar.appendChild(fill);
  td.appendChild(bar);
  td.appendChild(mkSpan("pct", (share * 100).toFixed(share >= 0.1 ? 0 : 1) + "%"));
  return td;
}

// inspTools is the catalog of the request: every schema of it, ranked by weight,
// so the bar of a tool is measured against the heaviest of the whole list. A row
// opens on its own name and carries the description the model reads for the tool.
function inspTools(tools) {
  const box = mk("div", "insp-rank");
  const list = tools.tools || tools.top || [];
  if (!list.length) {
    box.appendChild(mkSpan("insp-none", "схем нет"));
    return box;
  }
  const heaviest = list.reduce((max, item) => Math.max(max, item.tokens || 0), 0);
  for (const item of list) box.appendChild(toolRow(item, heaviest));
  return box;
}

// toolRow is one tool of the catalog: the row a ranking shows, and the description
// under it once the name is clicked. The description arrives with the report, so
// an open row costs no request of its own.
function toolRow(item, heaviest) {
  const row = rankRow(item.name, item.tokens, heaviest);
  row.className = "insp-row insp-tool";
  if (!item.description) return row;
  const head = mk("span", "name");
  head.textContent = item.name;
  head.setAttribute("role", "button");
  head.setAttribute("aria-expanded", "false");
  head.tabIndex = 0;
  head.title = "показать описание";
  row.firstChild.replaceWith(head);
  const desc = mk("div", "insp-desc");
  desc.textContent = item.description;
  desc.hidden = true;
  row.appendChild(desc);
  const toggle = () => {
    desc.hidden = !desc.hidden;
    head.classList.toggle("open", !desc.hidden);
    head.setAttribute("aria-expanded", String(!desc.hidden));
  };
  head.onclick = toggle;
  head.onkeydown = (ev) => {
    if (ev.key === "Enter" || ev.key === " ") {
      ev.preventDefault();
      toggle();
    }
  };
  return row;
}

// inspHistory is the conversation: the count over the list of the heaviest entries,
// each with the preview the analysis carried.
function inspHistory(history) {
  const box = mk("div", "insp-rank");
  const heavy = history.heaviest || [];
  if (!history.messages) {
    box.appendChild(mkSpan("insp-none", "истории нет"));
    return box;
  }
  const widest = heavy.reduce((max, item) => Math.max(max, item.tokens || 0), 0);
  for (const item of heavy) {
    const row = rankRow(item.role || "?", item.tokens, widest);
    row.className = "insp-entry";
    const preview = mkSpan("preview", oneLine(item.preview));
    preview.title = String(item.preview || "");
    row.appendChild(preview);
    box.appendChild(row);
  }
  if (!heavy.length) box.appendChild(mkSpan("insp-none", "тяжёлых записей нет"));
  return box;
}

function rankRow(name, tokens, widest) {
  const row = mk("div", "insp-row");
  row.appendChild(mkSpan("name", name));
  const bar = mk("span", "bar");
  const fill = mk("span", "fill");
  fill.style.width = (100 * (tokens || 0) / Math.max(widest, 1)).toFixed(1) + "%";
  bar.appendChild(fill);
  row.appendChild(bar);
  row.appendChild(mkSpan("value", kfmt(tokens || 0) + " tok"));
  return row;
}

// inspCache is the identity of the cache prefix: the two hashes, the hit, and what
// the hit is worth. The hashes are the whole point of the panel, so they print in
// full and not clipped.
function inspCache(cache) {
  const box = mk("div", "insp-rows");
  inspRow(box, "префикс", cache.prefix_hash || "-");
  inspRow(box, "был", cache.prev_prefix_hash || "-");
  const hit = mkSpan("value " + (cache.hit ? "on" : "off"), cache.hit ? "попадание" : "промах");
  inspRow(box, "кеш", hit);
  inspRow(box, "кешируемо", kfmt(cache.cacheable_tokens || 0) + " tok");
  inspRow(box, "экономия", cache.est_saved_usd ? "$" + cache.est_saved_usd.toFixed(4) : "-");
  return box;
}

function inspRow(box, name, value) {
  const row = mk("div", "insp-row");
  row.appendChild(mkSpan("name", name));
  if (typeof value === "string") row.appendChild(mkSpan("value", value));
  else row.appendChild(value);
  box.appendChild(row);
}

// inspRaw keeps the machine form of the report one click away: a reader who wants
// the bytes of a field takes them here, and the panel does not hide them.
function inspRaw(report, verdict) {
  const box = mk("details", "insp-raw");
  const head = mk("summary");
  head.appendChild(mkSpan("name", "отчёт целиком (JSON)"));
  box.appendChild(head);
  box.appendChild(plainBlock(JSON.stringify({ verdict: verdict, report: report }, null, 2)));
  return box;
}

function inspEmpty(text) {
  return mkText("div", "insp-none", text);
}

// mkText is an element of one class carrying its text: the page builds the
// inspector by nodes, so no text is ever parsed out of HTML.
function mkText(tag, cls, text) {
  const node = mk(tag, cls);
  node.textContent = text;
  return node;
}

function mkSpan(cls, text) {
  return mkText("span", cls, text);
}

function cell(text, cls) {
  return mkText("td", cls, text);
}
