// showMenu is the settings sheet: the language template of the project's system
// prompt, the language scan, and the reasoning effort of the running model. The
// values come from the server, so the sheet shows what the project runs on, not
// what this tab last picked.
function showMenu() {
  return command("get_settings").then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const data = r.data;
    const body = $("modalBody");
    body.textContent = "";
    body.appendChild(sectionTitle("system prompt"));
    body.appendChild(templateRow(data));
    body.appendChild(detectRow());
    body.appendChild(sectionTitle("reasoning effort"));
    body.appendChild(effortRow(data));
    $("modalTitle").textContent = "settings" + (running ? " - a turn is running" : "");
    $("sessionsDeleteAll").hidden = true;
    $("modal").showModal();
  });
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

// templateRow picks the built-in language template of the system prompt. The
// choice is saved to the project config and the running session recompiles its
// prompt; the empty value asks for no template, leaving the authored slots alone.
function templateRow(data) {
  const options = [{ value: "", label: "none (authored slots only)" }].concat(
    (data.languages || []).map((language) => ({ value: language, label: language })));

  return pickRow(options, data.language || "", (value) => {
    command("set_lang", { language: value }).then((r) => {
      meta(r.success ? "language template: " + (value || "none")
        : r.error.code + ": " + r.error.message, r.success ? "" : "error");
    });
  });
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

// detectRow is the language scan, moved out of the header into the sheet: the
// report it answers with goes to the transcript, the sheet stays open for the next
// dial. The scan writes the same key the template picker writes.
function detectRow() {
  const row = mk("div", "setting");
  const note = mk("span", "note");
  note.textContent = "primary language of the project, saved to .ksh/config.json";
  const button = mk("button");
  button.type = "button";
  button.textContent = "Определить";
  button.onclick = () => {
    button.disabled = true;
    command("detect_lang").then((r) => {
      button.disabled = false;
      if (r.success) report("language", JSON.stringify(r.data, null, 2));
      else meta(r.error.code + ": " + r.error.message, "error");
    });
  };
  row.appendChild(note);
  row.appendChild(button);

  return row;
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
