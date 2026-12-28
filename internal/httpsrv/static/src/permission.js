// The approval gate: a mutating tool asks the user before it runs, and this
// window is one of the places the answer is given. The server waits for the
// answer, so a request that is never answered ends as a refusal on its own.

// approvalShown is the request the one dialog of the page carries now.
// approvalQueue holds the requests that arrived while that dialog was busy with
// something else, in the order they arrived: a call the agent waits on must not
// be lost behind an open panel.
let approvalShown = null;
const approvalQueue = [];

// showPermission takes one request: the dialog is free, the call is drawn and
// answered from it; the dialog is busy, the request waits in the queue and the
// header badge counts it.
function showPermission(data) {
  if (!data || !data.request_id) return;
  if (approvalShown || approvalQueue.length || $("modal").open) approvalQueue.push(data);
  else approvalShown = data;
  paintApprovalBadge();
  if (approvalShown) drawApproval();
}

// settlePermission drops a request this window no longer owns: the answer came
// from the server - from this window or from another one watching the same
// project, or the call expired on its own - and the second pair of eyes has
// nothing left to answer.
function settlePermission(data) {
  if (!data || !data.request_id) return;
  const known = (approvalShown && approvalShown.request_id === data.request_id) ||
    approvalQueue.some((item) => item.request_id === data.request_id);
  if (!known) return;

  if (approvalShown && approvalShown.request_id === data.request_id) {
    approvalShown = null;
    $("modal").close();
    showNextApproval();
    return;
  }
  dropApproval(data.request_id);
}

// answerPermission sends the decision and retires the request: the answer of the
// first window stands, so this window stops asking about it. A refusal from the
// server means the same - the call is no longer this window's to answer - so the
// request leaves the dialog either way, and a dead modal is not left behind.
function answerPermission(request, decision) {
  command("answer_permission", { request_id: request.request_id, decision: decision }).then((r) => {
    if (!r.success) meta("approval: " + r.error.code + ": " + r.error.message, "error");
    else meta((decision.indexOf("allow") === 0 ? "allowed " : "refused ") + (request.title || request.tool));
    dropApproval(request.request_id);
    $("modal").close();
    showNextApproval();
  });
}

// drawApproval fills the dialog with the call the agent asks about: what runs,
// the arguments in full, and the answers the server accepts. The answers come
// from the request, so the page invents no decision of its own.
function drawApproval() {
  const request = approvalShown;
  if (!request) return;

  openPanel("Approval: " + request.tool, (body) => {
    body.appendChild(mkText("code", "approval-call", request.title || request.tool));
    if (request.directory) body.appendChild(mkText("p", "approval-note", "Directory: " + request.directory));
    const allowActions = mk("div", "memory-actions");
    const rejectActions = mk("div", "memory-actions");
    (request.options || []).forEach((option) => {
      const allows = option.kind && option.kind.indexOf("allow") === 0;
      const button = memoryButton(option.name, option.id,
        () => answerPermission(request, option.id), allows ? "" : "danger");
      if (allows) allowActions.appendChild(button);
      else rejectActions.appendChild(button);
    });
    body.appendChild(allowActions);
    body.appendChild(rejectActions);
    body.appendChild(mkText("p", "approval-note", "Nothing runs until you allow it. Closing this dialog leaves the call waiting."));
  });
}

// showNextApproval opens the request that waited longest.
function showNextApproval() {
  if (approvalShown || $("modal").open) return;
  approvalShown = approvalQueue.shift() || null;
  paintApprovalBadge();
  if (approvalShown) drawApproval();
}

// reopenApproval is the click of the badge: a dialog the reader closed leaves its
// call waiting, and the badge is how the window opens it again. A closed dialog
// clears approvalShown from nothing, so the call drawn there is drawn again.
function reopenApproval() {
  if (!approvalShown) {
    showNextApproval();

    return;
  }
  if ($("modal").open) return;
  drawApproval();
}

// dropApproval takes one request out of the queue and the dialog, and repaints
// the badge that counts what is still waiting.
function dropApproval(requestID) {
  const at = approvalQueue.findIndex((item) => item.request_id === requestID);
  if (at >= 0) approvalQueue.splice(at, 1);
  if (approvalShown && approvalShown.request_id === requestID) approvalShown = null;
  paintApprovalBadge();
}

// paintApprovalBadge counts the calls this window is holding the answer for. A
// dialog the reader closed leaves a call waiting, and the badge is how the
// window says so: without it an unanswered call is invisible.
function paintApprovalBadge() {
  const el = $("approvalBtn");
  if (!el) return;
  const waiting = approvalQueue.length + (approvalShown ? 1 : 0);
  el.hidden = waiting === 0;

  let badge = el.querySelector(".count");
  if (!waiting) {
    if (badge) badge.remove();
    return;
  }
  if (!badge) {
    badge = mk("span", "count");
    el.appendChild(badge);
  }
  badge.textContent = String(waiting);
}
