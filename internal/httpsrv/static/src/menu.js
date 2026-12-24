// showMenu is the settings sheet: the model the agent runs on and the reasoning
// effort of the running model. The values come from the server, so the sheet
// shows what the project runs on, not what this tab last picked. The system
// prompt pick lives in the rail, beside the style mark.
function showMenu() {
  return command("get_settings").then((settings) => {
    if (!settings.success) { meta(settings.error.code + ": " + settings.error.message, "error"); return; }
    // The model row picks from the catalog of the open project, so the sheet reads it
    // as well: the pick is the setting a reader reaches for first.
    command("list_models").then((models) => {
      const data = settings.data;
      const body = $("modalBody");
      body.textContent = "";
      body.appendChild(sectionTitle("model"));
      body.appendChild(modelRow(models.success ? models.data || [] : []));
      body.appendChild(sectionTitle("reasoning effort"));
      body.appendChild(effortRow(data));
      $("modalTitle").textContent = "settings" + (running ? " - a turn is running" : "");
      $("sessionsDeleteAll").hidden = true;
      $("modal").showModal();
      // The rail carries the system prompt pick, so it is rebuilt from the
      // same settings answer the sheet reads.
      templateRow(data);
      paintStyle(data.style);
    });
  });
}

// modelRow picks the model the running session works on, and the mark beside it
// stores the pick as the default of the global catalog: the next run without --model
// opens on it. The list is the catalog of the open project, so a project switch
// rebuilds it, and the pick reaches the agent at once: the sheet has no Apply button
// to forget.
function modelRow(models) {
  const row = mk("div", "setting");
  const select = document.createElement("select");
  models.forEach((m) => {
    const option = document.createElement("option");
    option.value = m.id;
    option.textContent = m.id;
    select.appendChild(option);
  });
  if (currentModel) select.value = currentModel;
  select.onchange = () => command("set_model", { model: select.value }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    // The state read is the source of the running model, and the sheet's select is
    // marked from it: a session carries its model, so the answer is the truth here.
    refreshState();
  });
  row.appendChild(select);

  const save = mk("button");
  save.type = "button";
  save.title = "make the selected model the default";
  save.setAttribute("aria-label", "make the selected model the default");
  save.appendChild(icon("check"));
  save.onclick = () => command("set_model", { model: select.value, save: true }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    // A refused save still leaves the pick running: the page says so, not silence.
    if (r.data.error) { meta("default model not saved: " + r.data.error, "error"); return; }
    meta("default model: " + r.data.model + " (" + (r.data.config || "global catalog") + ")");
    refreshState();
  });
  row.appendChild(save);

  return row;
}

// sectionTitle is the heading of one block of the settings sheet.
function sectionTitle(text) {
  const node = mk("h4");
  node.textContent = text;

  return node;
}

// pickRow is one setting a select changes: the choice is sent as soon as it is
// made, so the sheet has no Apply button to forget.
function pickRow(options, current, onPick) {
  const row = mk("div", "setting");
  const select = document.createElement("select");
  options.forEach((item) => {
    const option = document.createElement("option");
    option.value = item.value;
    option.textContent = item.label;
    select.appendChild(option);
  });
  select.value = current;
  select.onchange = () => onPick(select.value);
  row.appendChild(select);

  return row;
}

// currentStyle is the change style the project runs on, kept so the style mark
// toggles the other way and paints the scenario that runs now.
let currentStyle = "";
// styleLoaded and templateLoaded mark the first server answer the rail has
// painted, so a late startup refresh never overwrites a pick made meanwhile.
let styleLoaded = false;
let templateLoaded = false;

// paintStyle repaints the style mark for the scenario that runs: the shield
// for restrained, the spark for creative, and the title names the next pick.
function paintStyle(style) {
  styleLoaded = true;
  currentStyle = style === "creative" ? "creative" : "";
  const mark = $("style");
  if (!mark) return;
  mark.textContent = "";
  mark.appendChild(icon(currentStyle === "creative" ? "spark" : "shield"));
  mark.title = "change style: " + (currentStyle || "restrained") + " (click for " +
    (currentStyle === "creative" ? "restrained" : "creative") + ")";
  mark.setAttribute("aria-label", mark.title);
}

// refreshStyle seeds the style mark from the server: the pick is project state,
// so a reload paints what the project runs, not what this tab last picked.
function refreshStyle() {
  if (styleLoaded) return;
  command("get_settings").then((r) => {
    if (r.success) paintStyle(r.data.style);
  });
}
// refreshTemplate seeds the system prompt pick from the server: the list is
// project state, so a reload paints the templates the project offers, not an
// empty select until the settings sheet happens to open.
function refreshTemplate() {
  if (templateLoaded) return;
  command("get_settings").then((r) => {
    if (r.success) templateRow(r.data);
  });
}
// templateRow builds the system prompt pick of the rail: the built-in
// language template of the project, chosen from the vocabulary the settings
// answer carries. The pick is saved to the project config and the running
// session recompiles its prompt; the empty value asks for no template,
// leaving the authored slots alone.
function templateRow(data) {
  templateLoaded = true;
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

// effortRow picks the reasoning effort of the running model. The empty value is
// the endpoint deciding, and it is a choice a reader can make, so it is on the list.
function effortRow(data) {
  const options = [{ value: "", label: "endpoint default" }].concat(
    (data.efforts || []).map((effort) => ({ value: effort, label: effort })));

  return pickRow(options, data.effort || "", (value) => {
    command("set_effort", { effort: value }).then((r) => {
      meta(r.success
        ? "reasoning effort: " + (value || "endpoint default")
          + (value ? " (saved to the project config)" : " (project key removed)")
        : r.error.code + ": " + r.error.message, r.success ? "" : "error");
      refreshState();
    });
  });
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
