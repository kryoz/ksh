// showAttachCount puts the number of picked pictures on the attachment mark: the
// file list of the hidden input is not a thing the sheet can show.
function showAttachCount() {
  const files = Array.from($("image").files || []);
  const mark = $("attach");
  mark.classList.toggle("has", files.length > 0);
  mark.title = files.length ? files.map((file) => file.name).join(", ") : "attach an image";

  const badge = mark.querySelector(".count");
  if (!files.length) {
    if (badge) badge.remove();
    return;
  }
  if (badge) {
    badge.textContent = String(files.length);
    return;
  }
  mark.appendChild(mk("span", "count"));
  mark.querySelector(".count").textContent = String(files.length);
}

// The footer carries the three marks of the draft: the send glyph, the stop
// glyph and the attachment clip, drawn like every other icon of the page.
// The rail toggle folds the left column away on a wide window: the choice is
// kept like the sizes of the rails, and the button stays at the foot of the
// column to bring it back. On a narrow window the header is a bar and never folds.
function railOff() {
  try { return localStorage.getItem("ksh.rail") === "off"; } catch (e) { return false; }
}
function applyRail() {
  const off = railOff() && !NARROW.matches;
  document.body.classList.toggle("rail-off", off);
  const toggle = $("railToggle");
  toggle.title = off ? "show the project rail" : "collapse the project rail";
  toggle.setAttribute("aria-label", toggle.title);
  toggle.replaceChildren(icon(off ? "menu" : "panel"));
}
$("railToggle").onclick = () => {
  try { localStorage.setItem("ksh.rail", railOff() ? "on" : "off"); } catch (e) { /* nothing to keep the choice in */ }
  applyRail();
};
$("send").appendChild(icon("send"));
$("abort").appendChild(icon("stop"));
$("attach").appendChild(icon("clip"));
$("modalClose").appendChild(icon("close"));
// The mark of a new window: the control opens a second tab on this same agent,
// so it carries the glyph of a window beside a window.
$("tab").appendChild(icon("tab"));
$("modelSave").appendChild(icon("check"));
// The two session controls are marks, not words: a plus opens a session, the
// arrow circling a clock opens the list of the ones that were.
$("new").appendChild(icon("plus"));
$("sessions").appendChild(icon("history"));
// The mark that empties the family is the trash a row of the list carries, and it
// needs one too: a control with no mark reads as a label and never as a button.
$("sessionsDeleteAll").appendChild(icon("trash"));
// The request inspector is a mark, not a word: the bug says what it digs out.
$("inspector").appendChild(icon("bug"));
// The memory review is a mark too: the brain is the mark the memory tools carry.
$("memoryBtn").appendChild(icon("brain"));
// The skills of the project are a mark too: the book is the mark a skill carries
// on its chip and on its card.
$("skillsBtn").appendChild(icon("book"));
// The list mark names the Task pipeline link at the head of the rail.
$("tasksLink").prepend(icon("list"));
// The ticket mark names the quiet transform action among the composer marks.
$("taskTransform").prepend(icon("ticket"));
// The gear opens the settings panel: every project setting the rail does not
// carry, from the two child roles to the restart-only feature sections.
$("settingsBtn").appendChild(icon("gear"));
$("settingsBtn").onclick = () => showSettings();
// The advisor mark toggles the watcher on and off; the gear opens the settings
// panel with the model and every other advisor key.
$("advisorBtn").appendChild(icon("eye"));
$("advisorBtn").onclick = () => {
  const mark = $("advisorBtn");
  if (mark.disabled) return;
  mark.disabled = true;
  command("advisor", { action: "toggle" }).then((r) => {
    mark.disabled = false;
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    paintAdvisor(r.data);
    meta("advisor: " + (r.data && r.data.enabled ? "on" : "off"));
  }, () => {
    mark.disabled = false;
    meta("advisor: request failed", "error");
  });
};
// The changed-files mark is the diff of the working tree against HEAD, and
// its bubble counts what differs.
$("changedBtn").appendChild(icon("diff"));
// The approval gate is a mark too: the shield is the mark of a call the agent
// will not run on its own. The button counts what waits and opens it again.
$("approvalBtn").appendChild(icon("shield"));
$("approvalBtn").onclick = reopenApproval;
$("send").onclick = submit;
// The @ popup owns the arrows, enter, tab and escape while it is open, and the
// draft owns every other key: the popup takes a key only when it answers it.
$("input").addEventListener("keydown", (e) => {
  if (mentionKey(e)) return;
  if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); submit(); }
});
$("input").addEventListener("input", refreshMention);
$("input").addEventListener("click", refreshMention);
$("input").addEventListener("input", saveDraft);
$("input").addEventListener("blur", closeMention);
if (!boardMode) restoreDraft();
$("abort").onclick = () => command("abort").then(refreshState);
// The attachment mark opens the picker the hidden input owns, and its badge
// counts what the draft carries: the file list itself stays off the sheet.
$("attach").onclick = () => $("image").click();
$("image").onchange = showAttachCount;
$("new").onclick = newSession;
// A new window is this page with the same token: one process runs many windows, so
// the new one is opened to pick a project of its own and becomes an agent of its
// own, not a second pair of eyes on the session this window works on.
$("tab").onclick = () => window.open(newWindowURL(), "_blank");
$("sessions").onclick = showSessions;
$("projects").onclick = () => showProjects();
$("sessionsDeleteAll").onclick = deleteAllSessions;
$("inspector").onclick = showInspector;
$("modelSave").onclick = () => command("set_model", { model: $("modelSelect").value, save: true }).then((r) => {
  if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
  // A refused save still leaves the pick running: the page says so, not silence.
  if (r.data.error) { meta("default model not saved: " + r.data.error, "error"); return; }
  meta("default model: " + r.data.model + " (" + (r.data.config || "global catalog") + ")");
  refreshState();
});
// The style mark toggles the scenario: one click switches the other way, and
// the answer repaints the mark, so the button always shows what runs now.
$("style").onclick = () => {
  command("set_style", { style: currentStyle === "creative" ? "restrained" : "creative" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    paintStyle(r.data.style);
    meta("change style: " + (r.data.style || "restrained"));
  });
};
$("memoryBtn").onclick = showMemoryReview;
$("skillsBtn").onclick = showSkills;
$("changedBtn").onclick = showChangedFiles;
$("theme").onclick = cycleTheme;
$("modalClose").onclick = () => $("modal").close();
// A click on the backdrop lands on the dialog itself; a click on the panel
// bubbles from a child, so only the dialog target closes it.
$("modal").onclick = (e) => { if (e.target === $("modal")) $("modal").close(); };
applyTheme();
splitter("splitRail", "rail");
splitter("splitDock", "dock");
splitter("splitFoot", "foot");

// The plan strip of a narrow window: the handle opens the list and closes it, and
// the aria state moves with it. On a wide window the rail is open by right, so the
// handle is the heading of the rail: it reports the list open and answers no tap.
const NARROW = window.matchMedia("(max-width: 720px)");
function paintPlanStrip() {
  const handle = $("planToggle");
  const open = $("dock").classList.contains("open");
  handle.disabled = !NARROW.matches;
  handle.setAttribute("aria-expanded", NARROW.matches ? String(open) : "true");
  handle.title = NARROW.matches ? (open ? "hide the plan" : "show the plan") : "plan";
}
$("planToggle").onclick = () => {
  $("dock").classList.toggle("open");
  paintPlanStrip();
};
// A window that widens out of the strip closes it: the rail shows the plan whole.
NARROW.addEventListener("change", () => {
  $("dock").classList.remove("open");
  paintPlanStrip();
});
paintPlanStrip();
// A window that crosses the narrow edge repaints the rail: the fold answers
// the wide layout only, so a bar window never loses its header.
NARROW.addEventListener("change", applyRail);
applyRail();
if (!boardMode) refreshRail();
