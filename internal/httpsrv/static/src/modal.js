// openDetail is the click target of a chip: the chip carries a mark the user
// scans, the modal carries the args, the live output and the result in full.
let modalKey = null;

function openDetail(key) {
  modalKey = key;
  // The tools of the session picker belong to that view alone.
  $("sessionsDeleteAll").hidden = true;
  buildModal();
  $("modal").showModal();
}

// buildModal fills the modal from the data a chip carries: the args, the live
// output, the result. The output of a child run is a stream of events, not a
// text, so it draws the blocks of the run; every other tool keeps the plain form.
function buildModal() {
  const data = full.get(modalKey);
  if (!data) return;
  const body = $("modalBody");
  body.textContent = "";
  const textNode = (text) => {
    if (!text) return null;
    const pre = document.createElement("pre");
    pre.textContent = text;

    return pre;
  };
  const section = (title, node) => {
    if (!node) return;
    const h = document.createElement("h4");
    h.textContent = title;
    body.appendChild(h);
    body.appendChild(node);
  };
  section("args", textNode(prettyJSON(data.args)));
  section("output", subHead(data.live) ? subagentPanel(data.live) : textNode(data.live));
  section("result", textNode(data.result));
  if (!body.childNodes.length) section("result", textNode("(empty)"));
  $("modalTitle").textContent = data.title;
}

// refreshModal keeps an open modal of a running call current: a subagent at
// work is worth watching while it works, not only after it settles.
function refreshModal() {
  if (modalKey && $("modal").open) buildModal();
}
