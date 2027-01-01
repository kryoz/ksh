// settingsGen counts the scope loads: a response for an abandoned scope must
// not replace the form the reader switched to.
let settingsGen = 0;

// showSettings opens the settings panel: the declarative sections of
// config.json, with a switch between global defaults and this project.
function showSettings() {
  openPanel("Settings", (body) => {
    loadSettings(body, "");
  }, { wide: true });
}

function loadSettings(body, scope) {
  const gen = ++settingsGen;
  body.textContent = "";
  const status = document.createElement("div");
  status.className = "cfg-status";
  status.textContent = "Loading...";
  body.appendChild(status);
  const params = scope ? { scope } : undefined;
  command("get_config", params).then((r) => {
    if (gen !== settingsGen) return;
    if (!r.success) {
      status.textContent = r.error.code + ": " + r.error.message;
      return;
    }
    status.remove();
    buildSettingsForm(body, r.data);
  }, () => {
    if (gen !== settingsGen) return;
    status.textContent = "settings could not be loaded";
  });
}

// buildSettingsForm draws the declarative schema the server sent and collects
// only the keys the reader actually changed into one set_config command.
function buildSettingsForm(body, data) {
  const form = mk("form", "cfg-form");
  form.noValidate = true;
  const scopes = mk("div", "cfg-scopes");
  scopes.setAttribute("role", "group");
  scopes.setAttribute("aria-label", "Config scope");
  for (const item of data.scopes || []) {
    const btn = mk("button", "cfg-scope" + (item.key === data.scope ? " on" : ""));
    btn.type = "button";
    btn.textContent = item.label;
    btn.title = item.config;
    btn.setAttribute("aria-pressed", String(item.key === data.scope));
    btn.onclick = () => {
      if (save.disabled || item.key === data.scope) return;
      loadSettings(body, item.key);
    };
    scopes.appendChild(btn);
  }
  form.appendChild(scopes);
  const head = mk("div", "cfg-head");
  head.textContent = "Config file: " + (data.config || ".ksh/config.json");
  form.appendChild(head);

  const fields = [];
  const globalScope = data.scope === "global";
  for (const section of data.sections || []) {
    const box = mk("details", "cfg-section");
    const summary = mk("summary", "cfg-summary");
    const name = mk("span", "cfg-name");
    name.textContent = section.label;
    summary.appendChild(name);
    const badge = mk("span", "cfg-badge" + (section.live ? " live" : ""));
    badge.textContent = section.live ? "live" : "restart";
    summary.appendChild(badge);
    box.appendChild(summary);
    if (section.note) {
      const note = mk("div", "cfg-note");
      note.textContent = section.note;
      box.appendChild(note);
    }
    const grid = mk("div", "cfg-grid");
    box.appendChild(grid);
    for (const field of section.fields || []) {
      const row = mk("label", "cfg-field" + (field.kind === "bool" ? " check" : ""));
      const title = mk("span", "cfg-label");
      title.textContent = field.label;
      const control = settingsControl(field);
      row.appendChild(field.kind === "bool" ? control : title);
      row.appendChild(field.kind === "bool" ? title : control);
      grid.appendChild(row);

      const original = field.scopedValue == null ? null : field.scopedValue;
      const display = original == null ? field.inheritedValue : original;
      settingsSet(control, field.kind, display);

      const hint = mk("span", "cfg-hint");
      let text = "";
      if (field.kind === "select") {
        const fallback = (field.options || []).find((o) => o.value === field.default);
        text = "default: " + (fallback ? fallback.label : String(field.default));
      } else {
        text = "default: " + String(field.default);
      }
      if (original == null) {
        if (field.source === "global") {
          text += " / inherited from global: " + settingsLabel(field, field.inheritedValue);
        } else {
          text += " / inherited from default";
        }
      } else {
        text += " / set in this scope";
      }
      if (globalScope && field.projectValue != null) {
        text += " / project overrides: " + settingsLabel(field, field.projectValue);
      }
      if (field.note) text += " - " + field.note;
      hint.textContent = text;
      grid.appendChild(hint);

      const item = { section: section.key, key: field.key, kind: field.kind, control, original, display, reset: false };
      const clearReset = () => { item.reset = false; };
      control.addEventListener("input", clearReset);
      control.addEventListener("change", clearReset);
      if (original != null) {
        const reset = mk("button", "cfg-reset");
        reset.type = "button";
        reset.appendChild(icon("reset"));
        reset.title = "Remove " + field.key + " from this scope and inherit";
        reset.setAttribute("aria-label", reset.title);
        reset.onclick = () => {
          item.reset = true;
          settingsSet(control, field.kind, display);
          error.hidden = true;
        };
        if (field.kind === "bool") {
          // The check row is already inline: the reset sits beside the label.
          row.appendChild(reset);
        } else {
          // Inline next to the control, not a separate grid cell of its own.
          const controls = mk("div", "cfg-controls");
          controls.appendChild(control);
          controls.appendChild(reset);
          row.appendChild(controls);
        }
      }
      fields.push(item);
    }
    form.appendChild(box);
  }

  const error = mk("div", "cfg-error");
  error.hidden = true;
  error.setAttribute("role", "alert");
  form.appendChild(error);
  const actions = mk("div", "cfg-actions");
  const revert = mk("button", "cfg-revert");
  revert.type = "button";
  revert.textContent = "Revert";
  revert.onclick = () => {
    for (const item of fields) {
      item.reset = false;
      settingsSet(item.control, item.kind, item.display);
    }
    error.hidden = true;
  };
  actions.appendChild(revert);
  const save = mk("button", "cfg-save");
  save.type = "submit";
  save.textContent = "Save";
  actions.appendChild(save);
  form.appendChild(actions);

  form.addEventListener("submit", (e) => {
    e.preventDefault();
    if (save.disabled) return;
    const changes = [];
    for (const item of fields) {
      if (item.control.disabled) continue;
      if (item.reset) {
        changes.push({ section: item.section, key: item.key, value: null });
        continue;
      }
      const value = settingsGet(item.control, item.kind);
      if (item.kind !== "bool" && item.kind !== "select" && !Number.isInteger(value)) {
        error.textContent = item.section + "." + item.key + ": enter a whole number";
        error.hidden = false;
        return;
      }
      if (value === item.display) continue;
      changes.push({ section: item.section, key: item.key, value });
    }
    if (!changes.length) {
      $("modal").close();
      return;
    }
    save.disabled = true;
    error.hidden = true;
    command("set_config", { scope: data.scope, changes }).then((r) => {
      if (!r.success) {
        save.disabled = false;
        error.textContent = r.error.code + ": " + r.error.message;
        error.hidden = false;
        return;
      }
      $("modal").close();
      refreshRail();
      meta("settings saved (" + changes.length + (changes.length === 1 ? " key" : " keys")
        + ", " + data.scope + ")");
    }, () => {
      save.disabled = false;
      error.textContent = "settings could not be saved";
      error.hidden = false;
    });
  });

  body.appendChild(form);
  const first = form.querySelector(".cfg-summary");
  if (first) first.focus();
}

function settingsLabel(field, value) {
  if (field.kind === "select") {
    const chosen = (field.options || []).find((o) => o.value === String(value));
    if (chosen) return chosen.label;
  }
  return String(value);
}

function settingsControl(field) {
  let control;
  if (field.kind === "bool") {
    control = document.createElement("input");
    control.type = "checkbox";
  } else if (field.kind === "int" || field.kind === "seconds") {
    control = document.createElement("input");
    control.type = "number";
    control.step = "1";
    if (field.min != null) control.min = String(field.min);
    if (field.max != null) control.max = String(field.max);
  } else {
    control = document.createElement("select");
    for (const option of field.options || []) {
      const row = document.createElement("option");
      row.value = option.value;
      row.textContent = option.label;
      control.appendChild(row);
    }
  }
  control.setAttribute("aria-label", field.label);
  control.disabled = !!field.readOnly;
  return control;
}

function settingsSet(control, kind, value) {
  if (kind === "bool") control.checked = !!value;
  else if (kind === "select") {
    const wanted = String(value == null ? "" : value);
    control.value = wanted;
    if (control.value !== wanted && wanted !== "") {
      const missing = document.createElement("option");
      missing.value = wanted;
      missing.textContent = wanted;
      control.appendChild(missing);
      control.value = wanted;
    }
    const chosen = control.selectedOptions[0];
    control.title = chosen ? chosen.textContent : control.value;
  } else {
    control.value = value == null ? "" : String(value);
  }
}

function settingsGet(control, kind) {
  if (kind === "bool") return control.checked;
  if (kind === "select") return control.value;
  if (control.value === "") return NaN;
  const n = Number(control.value);
  if (!Number.isInteger(n)) return NaN;
  return n;
}
