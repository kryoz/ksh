// showProjects is the project picker: the recents of this install and the
// directories of the browsed path, each under its own heading. One click opens a
// directory as the project; the mark beside the row walks into the directory
// instead, and the mark on a recent row takes that row out of the list. A window
// that was opened as a new agent opens on this picker, and its note says so: the
// server opens a picked directory beside the projects that run, so the pick of a
// directory is the pick of an agent of this window's own. The search field
// narrows the rows already on screen, fuzzy and ranked as the reader types.
// sectionTitle is a heading over one group of the picker: the recents and the
// directories of the browsed path each stand under their own.
function sectionTitle(text) {
  const node = mk("h4");
  node.textContent = text;
  return node;
}

function showProjects(path) {
  return command("list_projects", { path: path || "" }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    const data = r.data;
    const recent = data.recent || [];
    const dirs = data.dirs || [];
    const body = $("modalBody");
    body.textContent = "";
    body.appendChild(noteRow("open project: " + data.root));

    const search = mk("input", "project-search");
    search.type = "search";
    search.placeholder = "поиск проектов";
    search.setAttribute("aria-label", "поиск проектов");
    search.autocomplete = "off";
    search.spellcheck = false;
    search.disabled = !recent.length && !dirs.length;
    body.appendChild(search);

    const groups = [];
    const addGroup = (title) => {
      const box = mk("div", "project-group");
      const head = sectionTitle(title);
      box.appendChild(head);
      body.appendChild(box);
      const group = { box: box, head: head, rows: [] };
      groups.push(group);
      return group;
    };
    let order = 0;
    const addRow = (group, row, name, rowPath) => {
      row.projectOrder = order++;
      if (name !== undefined) {
        row.projectName = name;
        row.projectPath = rowPath;
      }
      group.rows.push(row);
      group.box.appendChild(row);
    };

    if (recent.length) {
      const group = addGroup("recent");
      recent.forEach((ref) => addRow(group,
        projectRow(ref.path, ref.name, ref.name + (ref.active ? " (open)" : (ref.exists ? "" : " (missing)")), ref.active, data.at, true),
        ref.name, ref.path));
    }
    const dirGroup = addGroup("directories in " + data.at);
    if (data.parent) addRow(dirGroup, upRow(data.parent));
    dirs.forEach((dir) => addRow(dirGroup,
      projectRow(dir.path, dir.name, dir.project ? "project" : "", false, data.at),
      dir.name, dir.path));

    const empty = noteRow("");
    body.appendChild(empty);
    const filter = () => {
      const query = search.value.trim();
      let visible = 0;
      for (const group of groups) {
        const matches = [];
        for (const row of group.rows) {
          // A row without a name is the way back up, not a project to search.
          const score = row.projectName === undefined
            ? (query ? -1 : 0)
            : fuzzyProjectScore(row.projectName, row.projectPath, query);
          row.hidden = score < 0;
          if (score >= 0) matches.push({ row: row, score: score });
        }
        group.head.hidden = !matches.length;
        matches.sort((a, b) => b.score - a.score || a.row.projectOrder - b.row.projectOrder);
        matches.forEach((item) => group.box.appendChild(item.row));
        visible += matches.length;
      }
      empty.textContent = query ? "ничего не найдено" : "no directories to pick here";
      empty.hidden = query ? visible > 0 : (recent.length || dirs.length) > 0;
    };
    search.oninput = filter;
    filter();

    $("modalTitle").textContent = "Проекты в " + data.at;
    $("sessionsDeleteAll").hidden = true;
    $("modal").showModal();
    if (!search.disabled) search.focus();
  });
}

// fuzzyScore ranks a subsequence match of query in text: an exact substring,
// a word start and adjacent hits score higher; -1 means there is no match.
function fuzzyScore(text, query) {
  const hay = String(text || "").toLowerCase();
  const needle = query.toLowerCase();
  if (!needle) return 0;
  const exact = hay.indexOf(needle);
  if (exact >= 0) return 100 - Math.min(exact, 50) + (exact === 0 ? 20 : 0);
  let at = 0;
  let prev = -2;
  let score = 20;
  for (const ch of needle) {
    const pos = hay.indexOf(ch, at);
    if (pos < 0) return -1;
    if (pos === prev + 1) score += 6;
    if (pos === 0 || /[\s\/._-]/.test(hay.charAt(pos - 1))) score += 8;
    score -= pos - at;
    prev = pos;
    at = pos + 1;
  }
  return score;
}

// fuzzyProjectScore prefers a match in the name over one deep in the full path.
function fuzzyProjectScore(name, path, query) {
  if (!query) return 0;
  const inName = fuzzyScore(name, query);
  const inPath = fuzzyScore(path, query);
  if (inName < 0 && inPath < 0) return -1;
  return Math.max(inName < 0 ? -1 : inName + 20, inPath);
}

// projectRow is one pickable directory: its title is the name to read, its facts
// line the full path and what marks it. The row is a container and not a button:
// the mark that walks into a directory sits beside the one that opens it. A row of
// the recents carries one more mark, which takes the row out of the list. A row
// stays openable while a turn runs: the server opens the picked directory beside
// the projects that work, so a turn of this window is no reason to refuse a pick.
function projectRow(path, name, note, active, at, recent) {
  const row = mk("div", "session" + (active ? " active" : ""));
  row.title = path;

  const open = mk("button", "open");
  open.type = "button";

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

  if (recent) {
    const drop = mk("button", "kill");
    drop.type = "button";
    drop.title = "remove from the recent projects";
    drop.setAttribute("aria-label", "remove from the recent projects");
    drop.appendChild(icon("drop"));
    drop.onclick = () => forgetProject(path, at);
    row.appendChild(drop);
  }

  return row;
}

// forgetProject takes one row out of the recent-project list of this install. The
// directory on disk is left alone, so the ask names the list and not the folder.
// The picker opens on the same directory the row was read from.
function forgetProject(path, at) {
  if (!window.confirm("Remove this project from the recent list?\nThe directory is not deleted.\n" + path)) return;
  command("forget_project", { path: path }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    meta("removed from the recent projects: " + path);
    showProjects(at);
  });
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

// setProject moves this window to another project directory. The server opens that
// directory beside the projects it already runs - a window that is reading another
// project is left alone - and the window addresses its own commands to the new one:
// the model catalog, the system prompt and the session file are that directory's
// from the answer on, so the page reloads everything it shows.
function setProject(path) {
  return command("set_project", { path: path }).then((r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    projectRoot = r.data.root;
    keepProjectInUrl();
    refreshRail();
    listen();
    startSession("project: " + r.data.root, r.data.session_path);
  });
}

// newWindowURL is the address of a window opened as a new agent: this page, its
// token and its project, with the mark that opens the project picker on arrival. A
// window opened on the project of the window that opened it is a second pair of
// eyes on the session being worked on there, and a new agent needs a project of its
// own, which the server opens beside the running ones.
function newWindowURL() {
  const url = new URL(location.href);
  url.searchParams.set("new", "1");
  return url.href;
}

// startNewWindow is the first move of a window that came as a new agent: the picker
// stands open at once. The mark leaves the address with it, so a reload of the
// window is a plain reload and not a second ask.
function startNewWindow() {
  const url = new URL(location.href);
  url.searchParams.delete("new");
  history.replaceState(null, "", url);
  showProjects();
}

// keepProjectInUrl writes the project of this window into the address, so a reload
// of the page opens on the same project and a copied link opens on it too.
function keepProjectInUrl() {
  const url = new URL(location.href);
  if (projectRoot) url.searchParams.set("project", projectRoot);
  else url.searchParams.delete("project");
  history.replaceState(null, "", url);
}
