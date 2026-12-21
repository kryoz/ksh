// ctxTotals is the last request metric of this window's own agent, kept so the
// header can go back to it when a child run ends; childCtx says the numbers on
// screen are a child's and not this window's.
let ctxTotals = null;
let childCtx = false;

// report shows a server report as a collapsed block: it is there when asked
// for, and it never owns the screen.
function report(title, text) {
  // The page follows the tail only while the reader stands on it: an answer
  // that lands while they read above does not move the page.
  const stick = atBottom();
  const node = document.createElement("details");
  node.className = "block report";
  const summary = document.createElement("summary");
  summary.textContent = title;
  node.appendChild(summary);
  const body = document.createElement("pre");
  body.textContent = text;
  node.appendChild(body);
  breakStrip();
  transcript().appendChild(node);
  if (stick) scrollDown();
}

// prettyAnswer renders a command answer the way a terminal prints it. A report
// carries its human text next to the machine fields, so the text wins; shapes
// without one get a reader form of their own, and the JSON dump stays only for
// a shape the page does not know.
function prettyAnswer(data) {
  if (typeof data === "string") return data;
  if (data && typeof data.text === "string" && data.text.trim()) return data.text;
  if (Array.isArray(data)) return modelsText(data);
  if (data && data.report && Array.isArray(data.report.sections)) return inspectorText(data.report, data.verdict);
  if (data && typeof data.output === "string") return data.output + (data.is_error ? "\n[command failed]" : "");
  if (data && typeof data.model === "string") return modelText(data);
  return JSON.stringify(data, null, 2);
}

// modelsText lays the catalog out as an aligned table, the running model marked.
function modelsText(models) {
  const rows = models.map((m) => [
    (currentModel === m.id ? "* " : "  ") + m.id,
    m.provider || "openai",
    m.context_window ? kfmt(m.context_window) : "-",
    m.max_output ? kfmt(m.max_output) : "-",
    [m.vision ? "vision" : "", m.reasoning_effort ? "effort " + m.reasoning_effort : ""].filter(Boolean).join(", "),
  ]);
  rows.unshift(["  model", "provider", "ctx", "out", "caps"]);
  return tableText(rows);
}

// inspectorText renders the prompt analytics: the totals, the cache identity,
// the heaviest pieces and the findings, the way a reader scans them.
function inspectorText(report, verdict) {
  const t = report.totals || {};
  const lines = [
    "model " + (report.model_id || "?") + "   verdict " + (verdict || report.verdict || "?"),
    "prompt " + kfmt(t.prompt_tokens || 0) + " of " + (t.context_window ? kfmt(t.context_window) : "?")
      + " (" + (t.window_used ? Math.round(t.window_used * 100) + "%" : "-") + "): "
      + ["system " + kfmt(t.system_tokens || 0), "tools " + kfmt(t.tools_tokens || 0),
        "history " + kfmt(t.history_tokens || 0), "tail " + kfmt(t.tail_tokens || 0)].join(", "),
  ];
  const cache = report.cache || {};
  if (cache.prefix_hash) {
    lines.push("cache: prefix " + cache.prefix_hash.slice(0, 8)
      + (cache.prev_prefix_hash ? " (was " + cache.prev_prefix_hash.slice(0, 8) + ")" : "")
      + ", " + (cache.hit ? "hit" : "miss") + ", cacheable " + kfmt(cache.cacheable_tokens || 0)
      + (cache.est_saved_usd ? ", est saved $" + cache.est_saved_usd.toFixed(4) : ""));
  }
  const tools = report.tools || {};
  if (tools.count) {
    const top = (tools.top || []).slice(0, 5).map((w) => w.name + " " + kfmt(w.tokens)).join(", ");
    lines.push("tools: " + tools.count + " schemas, " + kfmt(tools.tokens || 0) + " tok" + (top ? "; top " + top : ""));
  }
  const history = report.history || {};
  if (history.messages) {
    const heavy = (history.heaviest || []).slice(0, 3).map((r) =>
      r.role + " " + kfmt(r.tokens) + ' "' + String(r.preview || "").replace(/\s+/g, " ").trim().slice(0, 50) + '"'
    ).join(", ");
    lines.push("history: " + history.messages + " messages, " + kfmt(history.tokens || 0) + " tok" + (heavy ? "; heaviest " + heavy : ""));
  }
  (report.signals || []).forEach((s) =>
    lines.push("signal [" + s.severity + "] " + s.code + ": " + s.message + (s.fix ? " fix: " + s.fix : "")));
  const layers = (report.sections || []).map((sec) =>
    ["  " + sec.slot, sec.scope, kfmt(sec.tokens) + " tok", sec.share ? Math.round(sec.share * 100) + "%" : "-",
      sec.cacheable ? "cacheable" : ""].filter(Boolean).join("  "));
  if (layers.length) lines.push("layers:", ...layers);
  return lines.join("\n");
}

// modelText is the answer of a model switch: where the agent runs now, and
// whether the choice was stored as the default.
function modelText(data) {
  let out = "model: " + data.model;
  if (data.saved === true) out += "\ndefault saved" + (data.config ? ": " + data.config : "");
  if (data.saved === false) out += "\ndefault not saved" + (data.error ? ": " + data.error : "");
  return out;
}

// tableText joins rows of cells into an aligned block: every column as wide as
// its widest cell, two spaces apart, the last column left ragged.
function tableText(rows) {
  const width = [];
  rows.forEach((row) => row.forEach((cell, i) => { width[i] = Math.max(width[i] || 0, String(cell).length); }));
  return rows.map((row) => row
    .map((cell, i) => (i === row.length - 1 ? String(cell) : padEnd(String(cell), width[i] + 2)))
    .join("").trimEnd()).join("\n");
}

function padEnd(text, size) {
  return text.length >= size ? text : text + " ".repeat(size - text.length);
}

// showSpeed puts the endpoint rates in the header, beside the context share: the
// reading describes the endpoint, not the answer it produced, and a rate that
// lands mid-turn must not push the transcript around.
function showSpeed(data) {
  const el = $("speed");
  el.textContent = "";
  if (data.prefill_tok_s > 0) el.appendChild(rateSpan("up", data.prefill_tok_s));
  if (data.decode_tok_s > 0) el.appendChild(rateSpan("down", data.decode_tok_s));
  if (!el.childNodes.length) return;
  const unit = document.createElement("span");
  unit.className = "unit";
  unit.textContent = "tok/s";
  el.appendChild(unit);
}

// rateSpan is one rate of the endpoint. The arrow names the direction the tokens
// move: up into the model for the prefill, down out of it for the decode, so the
// two rates tell apart by shape and by hue without a letter to decode.
function rateSpan(kind, value) {
  const span = document.createElement("span");
  span.className = "rate " + kind;
  span.title = kind === "up" ? "prefill tokens per second" : "decode tokens per second";
  span.textContent = (kind === "up" ? "\u2191 " : "\u2193 ") + rateText(value);
  return span;
}

function rateText(value) {
  if (value >= 1000) return (value / 1000).toFixed(1) + "k";
  return value >= 100 ? String(Math.round(value)) : value.toFixed(1);
}

// showCtx puts the size of this window's request in the header: the share of the
// model window the prompt takes is the number that decides a compaction, so it stays
// on screen rather than in a report block.
function showCtx(totals) {
  ctxTotals = totals || null;
  childCtx = false;
  paintCtx($("ctx"), totals, "ctx ");
}

// showChildCtx paints the request metric of a running child: the child shares the
// model of this window, so the share its own request fills is the number worth
// watching while it works. A line the stream priced with no window leaves the
// header on whatever it shows.
function showChildCtx(ev) {
  if (!ev || !ev.context_window || !ev.window_used) return;
  childCtx = true;
  paintCtx($("ctx"), ev, "sub ctx ");
}

// parentCtx puts the numbers of this window's own request back: a child run that
// ended leaves a share of a request that no longer runs, and the header must not
// keep it.
function parentCtx() {
  if (!childCtx) return;
  paintCtx($("ctx"), ctxTotals, "ctx ");
}

// paintCtx writes the share into the header: the mark names whose request the
// number describes, and a metric with no window priced leaves the readout empty.
function paintCtx(el, totals, mark) {
  const window = (totals && totals.context_window) || 0;
  const used = (totals && totals.window_used) || 0;
  el.title = childCtx ? "context window of the running subagent" : "context window";
  if (!window || !used) {
    el.textContent = "";
    el.className = "state";

    return;
  }
  el.textContent = mark + Math.round(used * 100) + "% "
    + kfmt(totals.prompt_tokens) + "/" + kfmt(window);
  el.className = "state" + (used >= 0.85 ? " warn" : "");
}

function kfmt(value) {
  return value >= 1000 ? (value / 1000).toFixed(value >= 10000 ? 0 : 1) + "k" : String(value);
}

// refreshCtx seeds the header before the first turn: the dry run costs one
// compile and answers with the request the agent is about to send.
function refreshCtx() {
  command("analyze_request", { dry_run: true }).then((r) => {
    if (r.success) showCtx(r.data.report && r.data.report.totals);
  });
}
