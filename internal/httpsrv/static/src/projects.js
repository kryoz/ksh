// showProjects is the project picker: the recents of this install and the
// directories of the browsed path, each under its own heading. One click opens a
// directory as the project; the mark beside the row walks into the directory
// instead.
function showProjects(path) {
  return command("list_projects", { path: path || "" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const data = r.data;
    const recent = data.recent || [];
    const dirs = data.dirs || [];
    const body = $("modalBody");
    body.textContent = "";
    body.appendChild(noteRow("open project: " + data.root + (running ? " - a turn is running" : "")));
    if (recent.length) {
      body.appendChild(sectionTitle("recent"));
      recent.forEach((ref) => body.appendChild(
        projectRow(ref.path, ref.name, ref.name + (ref.active ? " (open)" : (ref.exists ? "" : " (missing)")), ref.active)));
    }
    body.appendChild(sectionTitle("directories in " + data.at));
    if (data.parent) body.appendChild(upRow(data.parent));
    dirs.forEach((dir) => body.appendChild(
      projectRow(dir.path, dir.name, dir.project ? "project" : "", false)));
    if (!dirs.length && !recent.length) {
      body.appendChild(noteRow("no directories to pick here"));
    }
    $("modalTitle").textContent = "projects in " + data.at;
    $("sessionsDeleteAll").hidden = true;
    $("modal").showModal();
  });
}

// projectRow is one pickable directory: its title is the name to read, its facts
// line the full path and what marks it. The row is a container and not a button:
// the mark that walks into a directory sits beside the one that opens it.
function projectRow(path, name, note, active) {
  const row = mk("div", "session" + (active ? " active" : ""));
  row.title = path;

  const open = mk("button", "open");
  open.type = "button";
  open.disabled = running;

  const title = mk("span", "title");
  title.textContent = name;
  open.appendChild(title);

  const facts = mk("span", "facts");
  facts.textContent = [path, note].filter(Boolean).join("  |  ");
  open.appendChild(facts);

  open.onclick = () => {
    $("modal").close();
    setProject(path);
  };
  row.appendChild(open);

  const dive = mk("button", "into");
  dive.type = "button";
  dive.title = "open this directory";
  dive.setAttribute("aria-label", "open this directory");
  dive.appendChild(icon("folder"));
  dive.onclick = () => showProjects(path);
  row.appendChild(dive);

  return row;
}

// upRow is the way back: the parent of the browsed directory, which is a place to
// browse from and not a project to open.
function upRow(parent) {
  const row = mk("div", "session");
  row.title = parent;

  const up = mk("button", "open");
  up.type = "button";

  const title = mk("span", "title");
  title.textContent = "..";
  up.appendChild(title);

  const facts = mk("span", "facts");
  facts.textContent = parent;
  up.appendChild(facts);

  up.onclick = () => showProjects(parent);
  row.appendChild(up);

  return row;
}

// setProject moves the whole app to another project directory: the model catalog,
// the system prompt and the session file are that directory's from the answer on,
// so the page reloads everything it shows.
function setProject(path) {
  return command("set_project", { path: path }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    projectRoot = r.data.root;
    loadModels();
    startSession("project: " + r.data.root);
  });
}
