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
$("send").appendChild(icon("send"));
$("abort").appendChild(icon("stop"));
$("attach").appendChild(icon("clip"));
$("modalClose").appendChild(icon("close"));
// The mark of a new window: the control opens a second tab on this same agent,
// so it carries the glyph of a window beside a window.
$("tab").appendChild(icon("tab"));
// The header mark beside the model select stores the pick as the default of the
// global catalog: the next run without --model opens on it.
$("modelsDefault").appendChild(icon("check"));
$("menu").appendChild(icon("gear"));
// The two session controls are marks, not words: a plus opens a session, the
// arrow circling a clock opens the list of the ones that were.
$("new").appendChild(icon("plus"));
$("sessions").appendChild(icon("history"));
// The request inspector is a mark, not a word: the bug says what it digs out.
$("inspector").appendChild(icon("bug"));
// The memory review is a mark too: the brain is the mark the memory tools carry.
$("memoryBtn").appendChild(icon("brain"));
// The skills of the project are a mark too: the book is the mark a skill carries
// on its chip and on its card.
$("skillsBtn").appendChild(icon("book"));
$("send").onclick = submit;
// The @ popup owns the arrows, enter, tab and escape while it is open, and the
// draft owns every other key: the popup takes a key only when it answers it.
$("input").addEventListener("keydown", (e) => {
  if (mentionKey(e)) return;
  if (e.key === "Enter" && !e.shiftKey) { e.preventDefault(); submit(); }
});
$("input").addEventListener("input", refreshMention);
$("input").addEventListener("click", refreshMention);
$("input").addEventListener("blur", closeMention);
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
$("inspector").onclick = () => command("analyze_request").then((r) => {
  if (r.success) report("verdict " + r.data.verdict, JSON.stringify(r.data.report, null, 2));
  else meta(r.error.message, "error");
});
$("menu").onclick = showMenu;
$("models").onchange = (e) => command("set_model", { model: e.target.value }).then(refreshState);
$("modelsDefault").onclick = () => command("set_model", { model: $("models").value, save: true }).then((r) => {
  if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
  // A refused save still leaves the pick running: the page says so, not silence.
  if (r.data.error) { meta("default model not saved: " + r.data.error, "error"); return; }
  meta("default model: " + r.data.model + " (" + (r.data.config || "global catalog") + ")");
  refreshState();
});
$("memoryBtn").onclick = showMemoryReview;
$("memory").onclick = showMemoryReview;
$("skillsBtn").onclick = showSkills;
$("theme").onclick = cycleTheme;
$("modalClose").onclick = () => $("modal").close();
// A click on the backdrop lands on the dialog itself; a click on the panel
// bubbles from a child, so only the dialog target closes it.
$("modal").onclick = (e) => { if (e.target === $("modal")) $("modal").close(); };
applyTheme();
splitter("splitDock", "dock");
splitter("splitFoot", "foot");
