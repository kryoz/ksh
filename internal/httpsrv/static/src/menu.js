// fillModelSelect fills the model pick of the readout with the catalog of the
// open project. The pick reaches the agent at once: there is no Apply button
// to forget, and the save mark beside it stores the pick as the default.
function fillModelSelect(models) {
  const select = $("modelSelect");
  if (!select) return;
  select.textContent = "";
  models.forEach((m) => {
    const option = document.createElement("option");
    option.value = m.id;
    option.textContent = m.id;
    select.appendChild(option);
  });
  if (currentModel) select.value = currentModel;
  // The field clips a long model id, so the tooltip carries it whole.
  select.title = select.value || "";
  select.onchange = () => { select.title = select.value; command("set_model", { model: select.value }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    // The state read is the source of the running model, so the pick is
    // re-marked from it after the change lands.
    refreshState();
  }); };
}

// fillEffortSelect fills the reasoning-effort pick of the readout. The empty
// value is the endpoint deciding, and it is a choice a reader can make, so it
// is on the list.
function fillEffortSelect(data) {
  const select = $("effortSelect");
  if (!select) return;
  select.textContent = "";
  const none = document.createElement("option");
  none.value = "";
  none.textContent = "endpoint default";
  select.appendChild(none);
  (data.efforts || []).forEach((effort) => {
    const option = document.createElement("option");
    option.value = effort;
    option.textContent = effort;
    select.appendChild(option);
  });
  select.value = data.effort || "";
  select.onchange = () => {
    const value = select.value;
    command("set_effort", { effort: value }).then((r) => {
      meta(r.success
        ? "reasoning effort: " + (value || "endpoint default")
          + (value ? " (saved to the project config)" : " (project key removed)")
        : r.error.code + ": " + r.error.message, r.success ? "" : "error");
      refreshState();
    });
  };
}

// currentStyle is the change style the project runs on, kept so the style mark
// toggles the other way and paints the scenario that runs now.
let currentStyle = "";
// railGen counts the paints of the rail: a read started before a paint (a pick
// made meanwhile, or a project switch) is stale, and its answer is dropped.
let railGen = 0;

// paintStyle repaints the style mark for the scenario that runs: the stone
// face for restrained, the spark for creative, and the title names the next pick.
function paintStyle(style) {
  railGen++;
  currentStyle = style === "creative" ? "creative" : "";
  const mark = $("style");
  if (!mark) return;
  mark.textContent = "";
  mark.appendChild(icon(currentStyle === "creative" ? "spark" : "stone"));
  mark.title = "change style: " + (currentStyle || "restrained") + " (click for " +
    (currentStyle === "creative" ? "restrained" : "creative") + ")";
  mark.setAttribute("aria-label", mark.title);
}

// refreshRail seeds the rail picks (the system prompt, the change style, and
// the model and effort picks of the readout) from the server: all are project
// state, so a reload or a project switch paints what the project runs on, not
// what this tab last picked.
function refreshRail() {
  const gen = ++railGen;
  Promise.all([command("get_settings"), command("list_models")]).then(([settings, models]) => {
    if (gen !== railGen || !settings.success) return;
    templateRow(settings.data);
    paintStyle(settings.data.style);
    paintAdvisor(settings.data.advisor);
    fillEffortSelect(settings.data);
    if (models.success) fillModelSelect(models.data || []);
  });
}

// paintAdvisor paints the tools-main advisor mark for the state the server
// runs: on is pressed, off is not, and the title names the model it watches
// with. The choice is a project setting, so a reload paints what the project
// saved, not what this tab last picked.
function paintAdvisor(advisor) {
  const mark = $("advisorBtn");
  if (!mark) return;
  const enabled = !!(advisor && advisor.enabled);
  const model = (advisor && advisor.model) || "";
  mark.setAttribute("aria-pressed", String(enabled));
  mark.classList.toggle("on", enabled);
  mark.title = enabled
    ? "advisor: on" + (model ? " (" + model + ")" : "") + " - click to turn off"
    : "advisor: off" + (model ? " (" + model + ")" : "") + " - click to turn on";
  mark.setAttribute("aria-label", mark.title);
}

// toggleAdvisor flips the advisor and repaints from the answer: the server
// stores the choice in the project config, so a refused toggle (no model
// configured) says so instead of repainting a state that did not land.
function toggleAdvisor() {
  command("advisor", { action: "toggle" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    paintAdvisor(r.data);
    meta("advisor: " + (r.data.enabled ? "on (" + (r.data.model || "") + ")" : "off") + " (saved to the project config)");
  });
}
// templateRow builds the system prompt pick of the rail: the built-in
// language template of the project, chosen from the vocabulary the settings
// answer carries. The pick is saved to the project config and the running
// session recompiles its prompt; the empty value asks for no template,
// leaving the authored slots alone.
function templateRow(data) {
  const select = $("langPick");
  select.textContent = "";
  const none = document.createElement("option");
  none.value = "";
  none.textContent = "none";
  select.appendChild(none);
  (data.languages || []).forEach((language) => {
    const option = document.createElement("option");
    option.value = language;
    option.textContent = language;
    select.appendChild(option);
  });
  select.value = data.language || "";
  select.onchange = () => {
    command("set_lang", { language: select.value }).then((r) => {
      meta(r.success ? "language template: " + (select.value || "none")
        : r.error.code + ": " + r.error.message, r.success ? "" : "error");
    });
  };
}

// resumeSlash is /resume: no argument opens the picker, a number opens the row of
// the list the picker last showed, the way the terminal resolves it.
function resumeSlash(args) {
  if (!args) { showSessions(); return; }
  const pos = parseInt(args, 10);
  if (!Number.isInteger(pos) || pos < 1 || pos > sessions.length) {
    meta("usage: /resume opens the picker, /resume <number> opens one");
    return;
  }
  resumeSession(sessions[pos - 1].path);
}

// deleteSlash is /delete: no argument opens the picker, a number removes the row
// of the list the picker last showed, the way the terminal resolves it.
function deleteSlash(args) {
  if (!args) { showSessions(); return; }
  const pos = parseInt(args, 10);
  if (!Number.isInteger(pos) || pos < 1 || pos > sessions.length) {
    meta("usage: /delete opens the picker, /delete <number> removes one");
    return;
  }
  deleteSessionFile(sessions[pos - 1]);
}
