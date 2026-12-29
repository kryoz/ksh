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
    option.textContent = m.name || m.id;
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
    ? "advisor: on" + (model ? " (" + model + ")" : "") + " - click for settings"
    : "advisor: off" + (model ? " (" + model + ")" : "") + " - click for settings";
  mark.setAttribute("aria-label", mark.title);
}

// showAdvisor opens the advisor settings modal: enabled, model and reasoning
// effort in one form. The save sends one set command, so the three land
// together and the watcher restarts on the new model and effort.
function showAdvisor() {
  openPanel("Advisor", (body) => {
    const status = document.createElement("div");
    status.className = "advisor-status";
    status.textContent = "Loading...";
    body.appendChild(status);
    Promise.all([command("get_settings"), command("list_models")]).then(([settings, models]) => {
      if (!settings.success) {
        status.textContent = settings.error.code + ": " + settings.error.message;
        return;
      }
      const advisor = settings.data.advisor || {};
      const efforts = settings.data.efforts || [];
      const form = document.createElement("form");
      form.className = "advisor-form";
      form.noValidate = true;
      const enabledLabel = document.createElement("label");
      enabledLabel.className = "advisor-toggle";
      const enabled = document.createElement("input");
      enabled.type = "checkbox";
      enabled.checked = !!advisor.enabled;
      enabled.setAttribute("aria-label", "advisor enabled");
      const enabledText = document.createElement("span");
      enabledText.textContent = "Enabled";
      enabledLabel.appendChild(enabled);
      enabledLabel.appendChild(enabledText);
      form.appendChild(enabledLabel);
      const modelLabel = document.createElement("label");
      modelLabel.className = "advisor-field";
      const modelText = document.createElement("span");
      modelText.textContent = "Model";
      const modelSelect = document.createElement("select");
      modelSelect.setAttribute("aria-label", "advisor model");
      const modelList = (models.success && Array.isArray(models.data)) ? models.data : [];
      for (const m of modelList) {
        const option = document.createElement("option");
        option.value = m.id;
        option.textContent = m.name || m.id;
        modelSelect.appendChild(option);
      }
      if (advisor.model) {
        modelSelect.value = advisor.model;
      }
      if (!modelList.length) {
        const option = document.createElement("option");
        option.value = "";
        option.textContent = "no models in catalog";
        modelSelect.appendChild(option);
      }
      modelLabel.appendChild(modelText);
      modelLabel.appendChild(modelSelect);
      form.appendChild(modelLabel);
      const effortLabel = document.createElement("label");
      effortLabel.className = "advisor-field";
      const effortText = document.createElement("span");
      effortText.textContent = "Reasoning effort";
      const effortSelect = document.createElement("select");
      effortSelect.setAttribute("aria-label", "advisor reasoning effort");
      const none = document.createElement("option");
      none.value = "";
      none.textContent = "endpoint default";
      effortSelect.appendChild(none);
      for (const effort of efforts) {
        const option = document.createElement("option");
        option.value = effort;
        option.textContent = effort;
        effortSelect.appendChild(option);
      }
      effortSelect.value = advisor.reasoningEffort || "";
      effortLabel.appendChild(effortText);
      effortLabel.appendChild(effortSelect);
      form.appendChild(effortLabel);
      const numberField = (labelText, ariaLabel, min, max, current) => {
        const fieldLabel = document.createElement("label");
        fieldLabel.className = "advisor-field";
        const text = document.createElement("span");
        text.textContent = labelText;
        const input = document.createElement("input");
        input.type = "number";
        input.min = String(min);
        input.max = String(max);
        input.value = String(current);
        input.setAttribute("aria-label", ariaLabel);
        fieldLabel.appendChild(text);
        fieldLabel.appendChild(input);
        form.appendChild(fieldLabel);
        return input;
      };
      const reviewInterval = numberField("Review every Nth turn", "advisor review interval", 1, 16, advisor.reviewInterval || 5);
      const maxNotesPerUpdate = numberField("Max notes per review (non-blocker)", "advisor max notes per update", 1, 32, advisor.maxNotesPerUpdate || 4);
      const immuneTurns = numberField("Immune turns after an interrupt", "advisor immune turns", 0, 16, advisor.immuneTurns != null ? advisor.immuneTurns : 3);
      const continueLabel = document.createElement("label");
      continueLabel.className = "advisor-field";
      const continueText = document.createElement("span");
      continueText.textContent = "Minimum severity that wakes an idle agent";
      const continueSelect = document.createElement("select");
      continueSelect.setAttribute("aria-label", "advisor continue severity");
      for (const severity of ["nit", "concern", "blocker"]) {
        const option = document.createElement("option");
        option.value = severity;
        option.textContent = severity;
        continueSelect.appendChild(option);
      }
      continueSelect.value = advisor.continueSeverity || "blocker";
      continueLabel.appendChild(continueText);
      continueLabel.appendChild(continueSelect);
      form.appendChild(continueLabel);
      const reviewModeLabel = document.createElement("label");
      reviewModeLabel.className = "advisor-field";
      const reviewModeText = document.createElement("span");
      reviewModeText.textContent = "Review mode";
      const reviewModeSelect = document.createElement("select");
      reviewModeSelect.setAttribute("aria-label", "advisor review mode");
      for (const [value, label] of [["turn", "Every turn"], ["agent-end", "Only at agent end"]]) {
        const option = document.createElement("option");
        option.value = value;
        option.textContent = label;
        reviewModeSelect.appendChild(option);
      }
      reviewModeSelect.value = advisor.reviewMode || "turn";
      reviewModeLabel.appendChild(reviewModeText);
      reviewModeLabel.appendChild(reviewModeSelect);
      form.appendChild(reviewModeLabel);
      const error = document.createElement("div");
      error.className = "advisor-error";
      error.hidden = true;
      error.setAttribute("role", "alert");
      form.appendChild(error);
      const save = document.createElement("button");
      save.type = "submit";
      save.textContent = "Save";
      form.appendChild(save);
      form.addEventListener("submit", (e) => {
        e.preventDefault();
        if (save.disabled) return;
        save.disabled = true;
        error.hidden = true;
        command("advisor", { action: "set", enabled: enabled.checked, model: modelSelect.value, reasoningEffort: effortSelect.value, reviewInterval: parseInt(reviewInterval.value, 10), maxNotesPerUpdate: parseInt(maxNotesPerUpdate.value, 10), immuneTurns: parseInt(immuneTurns.value, 10), continueSeverity: continueSelect.value, reviewMode: reviewModeSelect.value }).then((r) => {
          if (!r.success) {
            save.disabled = false;
            error.textContent = r.error.code + ": " + r.error.message;
            error.hidden = false;
            return;
          }
          paintAdvisor(r.data);
          $("modal").close();
          meta("advisor: " + (r.data.enabled ? "on (" + (r.data.model || "") + ")" : "off") + " (saved to the project config)");
        });
      });
      status.remove();
      body.appendChild(form);
      modelSelect.focus();
    });
  });
}
// templateRow builds the system prompt pick of the rail: the built-in
// specialization template of the project, chosen from the vocabulary the settings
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
      meta(r.success ? "specialization: " + (select.value || "none")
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
