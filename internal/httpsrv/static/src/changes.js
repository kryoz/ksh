// The changed files of the working tree: the rail button opens the list, and
// its bubble counts them. The server answers the changed_files command with
// the porcelain status of every path that differs from HEAD.

function showChangedFiles() {
  openPanel("Changed files", (body) => {
    const list = document.createElement("div");
    list.className = "changed-list";
    list.textContent = "Reading...";
    body.appendChild(list);
    command("changed_files").then((r) => {
      if (!r.success) {
        list.textContent = r.error.code + ": " + r.error.message;
        return;
      }
      drawChangedFiles(list, r.data.files || []);
    });
  }, { wide: true });
}

function drawChangedFiles(list, files) {
  list.textContent = "";
  if (!files.length) {
    const empty = document.createElement("div");
    empty.className = "changed-empty";
    empty.textContent = "No changed files: the working tree is clean.";
    list.appendChild(empty);
    return;
  }
  for (const file of files) {
    const wrap = document.createElement("div");
    wrap.className = "changed-item";
    const row = mk("div", "changed-row");
    row.setAttribute("role", "button");
    row.setAttribute("aria-expanded", "false");
    row.tabIndex = 0;
    row.title = "show the diff";
    const status = mk("span", "changed-status");
    status.textContent = file.status;
    status.title = statusLabel(file.status);
    row.appendChild(status);
    const path = mk("span", "changed-path");
    path.textContent = file.path;
    row.appendChild(path);
    wrap.appendChild(row);
    let open = null;
    let inflight = null;
    const toggle = () => {
      if (open) {
        open.remove();
        open = null;
        row.setAttribute("aria-expanded", "false");
        row.classList.remove("open");
        return;
      }
      open = document.createElement("div");
      open.className = "changed-diff";
      open.textContent = "Reading diff...";
      wrap.appendChild(open);
      row.setAttribute("aria-expanded", "true");
      row.classList.add("open");
      if (!inflight) {
        inflight = command("changed_file_diff", { path: file.path }).then((r) => {
          inflight = null;
          if (!open) return;
          if (!r.success) {
            open.textContent = r.error.code + ": " + r.error.message;
            return;
          }
          drawFileDiff(open, r.data.diff, r.data.truncated);
        });
      }
    };
    row.onclick = toggle;
    row.onkeydown = (ev) => {
      if (ev.key === "Enter" || ev.key === " ") {
        ev.preventDefault();
        toggle();
      }
    };
    list.appendChild(wrap);
  }
}

// drawFileDiff renders one unified diff side by side, the way GitLab shows
// it: the old side and the new side next to each other, additions green,
// deletions red, with the line numbers of both sides.
function drawFileDiff(container, diff, truncated) {
  container.textContent = "";
  if (!diff) {
    container.appendChild(plainBlock("No content changes."));
    return;
  }
  if (/^Binary files /m.test(diff)) {
    container.appendChild(plainBlock("Binary file: no text diff."));
    return;
  }
  const hunks = parseUnifiedDiff(diff);
  if (!hunks.length) {
    container.appendChild(plainBlock("No content changes."));
    return;
  }
  let additions = 0;
  let deletions = 0;
  for (const hunk of hunks) {
    for (const line of hunk.lines) {
      if (line.type === "add") additions++;
      if (line.type === "del") deletions++;
    }
  }
  const head = mk("div", "diff-head");
  head.textContent = additions + " additions, " + deletions + " deletions"
    + (truncated ? " (diff truncated)" : "");
  container.appendChild(head);
  const table = document.createElement("table");
  table.className = "diff-table";
  const tbody = document.createElement("tbody");
  for (const hunk of hunks) {
    const headerRow = document.createElement("tr");
    headerRow.className = "diff-hunk";
    const headerCell = document.createElement("td");
    headerCell.colSpan = 4;
    headerCell.textContent = hunk.header;
    headerRow.appendChild(headerCell);
    tbody.appendChild(headerRow);
    appendPairedRows(tbody, hunk.lines);
  }
  table.appendChild(tbody);
  container.appendChild(table);
}

// parseUnifiedDiff splits a unified diff into hunks with the line numbers
// of both sides. Header lines before the first hunk are dropped: the file
// names are already in the row above.
function parseUnifiedDiff(diff) {
  const hunks = [];
  let hunk = null;
  let oldNo = 0;
  let newNo = 0;
  for (const raw of diff.split("\n")) {
    const header = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(raw);
    if (header) {
      hunk = { header: raw, lines: [] };
      hunks.push(hunk);
      oldNo = parseInt(header[1], 10);
      newNo = parseInt(header[3], 10);
      continue;
    }
    if (!hunk) continue;
    if (raw === "") continue;
    if (raw.startsWith("+")) {
      hunk.lines.push({ type: "add", oldNo: null, newNo, text: raw.slice(1) });
      newNo++;
    } else if (raw.startsWith("-")) {
      hunk.lines.push({ type: "del", oldNo, newNo: null, text: raw.slice(1) });
      oldNo++;
    } else if (raw.startsWith("\\")) {
      continue;
    } else {
      const text = raw.startsWith(" ") ? raw.slice(1) : raw;
      hunk.lines.push({ type: "ctx", oldNo, newNo, text });
      oldNo++;
      newNo++;
    }
  }
  return hunks;
}

// appendPairedRows renders one hunk as side-by-side rows: a deletion and
// the addition that replaces it share a row, the rest stand alone with the
// other side empty, the way a two-column diff pairs the change.
function appendPairedRows(tbody, lines) {
  let dels = [];
  let adds = [];
  const flush = () => {
    const paired = Math.min(dels.length, adds.length);
    for (let i = 0; i < paired; i++) {
      tbody.appendChild(diffRow(dels[i], adds[i]));
    }
    for (let i = paired; i < dels.length; i++) tbody.appendChild(diffRow(dels[i], null));
    for (let i = paired; i < adds.length; i++) tbody.appendChild(diffRow(null, adds[i]));
    dels = [];
    adds = [];
  };
  for (const line of lines) {
    if (line.type === "del") {
      dels.push(line);
    } else if (line.type === "add") {
      adds.push(line);
    } else {
      flush();
      tbody.appendChild(diffRow(line, line));
    }
  }
  flush();
}

function diffRow(oldLine, newLine) {
  const row = document.createElement("tr");
  const kind = newLine && newLine.type === "add" ? "add"
    : oldLine && oldLine.type === "del" ? "del" : "";
  row.className = "diff-" + (kind || "ctx");
  row.appendChild(diffCell(oldLine ? oldLine.oldNo : null, "diff-no", sideClass(oldLine)));
  row.appendChild(diffCell(oldLine ? oldLine.text : "", "diff-text", sideClass(oldLine)));
  row.appendChild(diffCell(newLine ? newLine.newNo : null, "diff-no", sideClass(newLine)));
  row.appendChild(diffCell(newLine ? newLine.text : "", "diff-text", sideClass(newLine)));
  return row;
}

// sideClass names the change of one side: an added line tints green, a removed
// line red, a context line neither. The two sides of a paired row are marked
// independently, so a replacement shows red on the old side and green on the new.
function sideClass(line) {
  if (!line) return "";
  return line.type === "add" ? " is-add" : line.type === "del" ? " is-del" : "";
}

function diffCell(value, cls, extra) {
  const cell = document.createElement("td");
  cell.className = cls + (extra || "");
  cell.textContent = value === null || value === undefined ? "" : String(value);
  return cell;
}

// statusLabel names a porcelain code in words: the two letters alone say
// nothing to a reader who has not memorized the table.
function statusLabel(status) {
  const index = status.charAt(0);
  const worktree = status.charAt(1);
  if (status === "??") return "untracked";
  if (index === "R" || worktree === "R") return "renamed";
  if (index === "A" || worktree === "A") return "added";
  if (index === "D" || worktree === "D") return "deleted";
  if (index === "M" || worktree === "M") return "modified";
  return "changed";
}

// refreshChangedBadge puts the number of changed files on the rail button.
// A project that is no checkout answers an error: the badge stays off, the
// way the memory badge stops asking on a project with no memory.
function refreshChangedBadge() {
  command("changed_files").then((r) => {
    const el = $("changedBtn");
    if (!el) return;
    let badge = el.querySelector(".count");
    if (!r.success || !r.data.count) {
      if (badge) badge.remove();
      el.title = "Changed files";
      el.setAttribute("aria-label", "Changed files");
      return;
    }
    if (!badge) {
      badge = mk("span", "count");
      el.appendChild(badge);
    }
    badge.textContent = String(r.data.count);
    el.title = "Changed files: " + r.data.count;
    el.setAttribute("aria-label", "Changed files: " + r.data.count);
  });
}
