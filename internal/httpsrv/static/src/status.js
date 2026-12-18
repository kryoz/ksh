// report shows a server report as a collapsed block: it is there when asked
// for, and it never owns the screen.
function report(title, text) {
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
  scrollDown();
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

// showCtx puts the size of the request in the header: the share of the model
// window the prompt takes is the number that decides a compaction, so it stays
// on screen rather than in a report block.
function showCtx(totals) {
  const el = $("ctx");
  const window = (totals && totals.context_window) || 0;
  const used = (totals && totals.window_used) || 0;
  if (!window || !used) {
    el.textContent = "";
    el.className = "state";
    return;
  }
  el.textContent = "ctx " + Math.round(used * 100) + "% "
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
