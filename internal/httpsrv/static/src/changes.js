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
  });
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
    const row = mk("div", "changed-row");
    const status = mk("span", "changed-status");
    status.textContent = file.status;
    status.title = statusLabel(file.status);
    row.appendChild(status);
    const path = mk("span", "changed-path");
    path.textContent = file.path;
    row.appendChild(path);
    list.appendChild(row);
  }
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
