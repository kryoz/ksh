// The mention popup completes an @ token of the draft against the file system,
// the way the terminal does: the same list_files command feeds both, so the same
// project matches the project file list, kept fresh for MENTION_TTL; a prefix that
// names a place outside it ("~", "/", "..") asks the server for that one
// directory. A keystroke must not start a walk of the tree.
const MENTION_ROWS = 8;
// MENTION_MARK opens a mention and stays in the draft: the completed path is
// written after it, so the mark that says "this is a file" survives the pick.
const MENTION_MARK = "@";
// MENTION_DIRS bounds the directory listings kept between keystrokes: browsing a
// tree is a handful of directories, and a page that never forgets is a leak.
const MENTION_DIRS = 64;
// MENTION_TTL is how long a listing is served from the cache before the file
// system is asked again: the tree moves under a running agent - a tool writes a
// file - and a list read once per session never learns of it. The window bounds
// the walk of the tree a keystroke can start, not the freshness of the popup.
const MENTION_TTL = 5000;

// mentionFiles is the project candidate list: the files of list_files and the
// folders they go through, a folder ending in a slash. mentionRoot is the project
// it was read for, so a switch drops it, and mentionReadAt when it was read, so an
// aged listing is asked again. mentionRead is that read in flight, so a burst of
// keys asks once, and mentionDirs holds the listings of the directories a prefix
// named outside the project.
let mentionFiles = null;
let mentionRoot = "";
let mentionRead = null;
let mentionReadAt = 0;
const mentionDirs = new Map();
// mentionSeq counts the refreshes, so a reply that lands after the caret moved on
// is dropped instead of painting rows over a token the user has left behind.
let mentionSeq = 0;

// The open popup: the ranked rows, the selected one, and the range of the draft
// the token occupies. A row is what the pick writes and what the popup reads: the
// value carries the trailing slash of a folder, the label is the part of the path
// the typed directory does not already show.
let mentionItems = [];
let mentionIndex = 0;
let mentionFrom = -1;
let mentionTo = -1;

// mentionToken is the @ token the caret sits in: the last word of the draft
// before it, when that word starts with @. A caret past the word is not a token,
// so a completed path is not rewritten by the next keystroke.
function mentionToken() {
  const box = $("input");
  const before = box.value.slice(0, box.selectionStart);
  const head = before.slice(0, Math.max(before.lastIndexOf(" "), before.lastIndexOf("\n")) + 1);
  const word = before.slice(head.length);
  if (word.charAt(0) !== MENTION_MARK) return null;

  return { from: head.length, to: box.selectionStart, prefix: word.slice(1) };
}

// refreshMention opens the popup over the token under the caret, or closes it
// when there is no token: the popup follows the draft, it is not opened once.
function refreshMention() {
  const token = mentionToken();
  if (!token) {
    closeMention();
    return;
  }

  const asked = ++mentionSeq;
  mentionRows(token.prefix).then((rows) => {
    if (asked !== mentionSeq) return;
    if (!rows.length) {
      closeMention();
      return;
    }
    mentionFrom = token.from;
    mentionTo = token.to;
    mentionItems = rows;
    mentionIndex = 0;
    paintMention();
  }, (err) => {
    if (asked !== mentionSeq) return;
    closeMention();
    meta("file completion: " + err.message, "error");
  });
}

// mentionRows is what the popup offers for a prefix: the project files it matches
// against, or the entries of the directory it names with the way up first.
function mentionRows(prefix) {
  const scope = mentionScope(prefix);
  if (!scope) return mentionProject().then((files) => rankMention(files, prefix, ""));

  return mentionDirectory(scope.dir).then((files) => {
    const rows = rankMention(files, scope.base, scope.dir);
    const up = mentionUp(scope.dir);

    return up ? [{ value: up, label: "..", dir: true }].concat(rows) : rows;
  });
}

// mentionScope is the directory a prefix names and the part of it still being
// typed. The directory carries its trailing slash even when the typed prefix has
// none: a row is cut by it, so "~" cuts the mark and not the first character of
// the path. Only a prefix that reaches out of the project names one: "~" is the
// home, "/" the disk, ".." the directory above, and every other prefix is a
// fragment of a project path the project list already covers.
function mentionScope(prefix) {
  const outside = prefix.startsWith("~") || prefix.startsWith("/") || mentionWalksUp(prefix);
  if (!outside) return null;

  const cut = prefix.lastIndexOf("/");

  return cut < 0
    ? { dir: prefix + "/", base: "" }
    : { dir: prefix.slice(0, cut + 1), base: prefix.slice(cut + 1) };
}

// mentionWalksUp reports whether a segment of the prefix walks above the project.
function mentionWalksUp(prefix) {
  return prefix.split("/").includes("..");
}

// mentionUp is the directory above the one a prefix names, or "" when nothing is
// above it to offer: the top of what was typed has no parent to walk into.
function mentionUp(dir) {
  const trimmed = dir.replace(/\/+$/, "");
  const cut = trimmed.lastIndexOf("/");

  return cut < 0 ? "" : dir.slice(0, cut + 1);
}

// mentionProject reads the project file list, asking the file system again once
// the cached listing has aged out. A reply that lands after a project switch is
// refused: the paths of the project that is gone would be offered in the one that
// arrived.
function mentionProject() {
  const cached = mentionFiles && mentionRoot === projectRoot;
  if (cached && Date.now() - mentionReadAt < MENTION_TTL) return Promise.resolve(mentionFiles);

  const read = projectListing();
  if (!cached) return read;

  // An aged listing answers the keystroke now and the fresh rows take over on the
  // next one: the popup does not wait on a walk of the tree to say what it knows.
  read.catch(() => {});
  return Promise.resolve(mentionFiles);
}

// projectListing is the read in flight, starting one when none runs. The moment it
// is asked is stamped, not the moment it lands, so a listing that keeps failing
// costs the file system one scan per window and not one per keystroke.
function projectListing() {
  if (mentionRead) return mentionRead;

  mentionReadAt = Date.now();
  const asked = projectRoot;
  mentionRead = command("list_files").then((r) => {
    mentionRead = null;
    if (!r.success) throw new Error(r.error.code + ": " + r.error.message);
    if (asked !== projectRoot) throw new Error("the project changed under the listing");

    mentionFiles = mentionCandidates(r.data.files || []);
    mentionRoot = asked;
    return mentionFiles;
  });

  return mentionRead;
}

// mentionDirectory lists one directory of the file system, kept between the
// keystrokes that browse into it and out of it for as long as a listing is fresh.
function mentionDirectory(dir) {
  const key = projectRoot + "\n" + dir;
  const hit = mentionDirs.get(key);
  if (hit && Date.now() - hit.at < MENTION_TTL) return Promise.resolve(hit.files);

  return command("list_files", { path: dir }).then((r) => {
    if (!r.success) throw new Error(r.error.code + ": " + r.error.message);

    const files = r.data.files || [];
    if (mentionDirs.size >= MENTION_DIRS) mentionDirs.clear();
    mentionDirs.set(key, { files: files, at: Date.now() });
    return files;
  });
}

// mentionCandidates is the project file list with the folders of those paths
// added: a folder is known only by the files inside it, and the popup offers both.
function mentionCandidates(files) {
  const dirs = new Set();
  files.forEach((path) => {
    for (let cut = path.indexOf("/"); cut > 0; cut = path.indexOf("/", cut + 1)) {
      dirs.add(path.slice(0, cut + 1));
    }
  });

  return Array.from(dirs).concat(files);
}

// rankMention orders the candidates against the typed prefix: a path that starts
// with it beats one that merely contains it, and a subsequence match ranks last.
// The popup shows a few rows, so the ranking is what a short prefix shows. The
// label is the path with the typed directory taken off, so a row reads as the
// choice it is and not as the path the reader already wrote.
function rankMention(files, prefix, dir) {
  const ranked = [];
  files.forEach((path) => {
    const score = mentionScore(prefix, path);
    if (score) ranked.push({ path: path, score: score });
  });

  ranked.sort((a, b) => (b.score - a.score) || (a.path < b.path ? -1 : a.path > b.path ? 1 : 0));

  return ranked.slice(0, MENTION_ROWS).map((row) => ({
    value: row.path,
    label: mentionLabel(row.path, dir),
    dir: row.path.endsWith("/"),
  }));
}

// mentionLabel is the text of a row: the path with the typed directory taken off,
// which is the part of it the draft does not show yet. A listing that spells its
// paths another way than the typed directory names them - a prefix that walks
// above the project is answered with bare names - keeps the whole path, because
// the draft has written no prefix of it to cut.
function mentionLabel(path, dir) {
  return dir && path.startsWith(dir) ? path.slice(dir.length) : path;
}

// mentionScore is the match rank of a prefix against a path: 3 for a path that
// starts with it, 2 for one that contains it, 1 for a subsequence match, 0 for no
// match at all.
function mentionScore(prefix, path) {
  if (!prefix) return 1;

  const target = path.toLowerCase();
  const needle = prefix.toLowerCase();
  if (target.startsWith(needle)) return 3;
  if (target.includes(needle)) return 2;

  let at = 0;
  for (let i = 0; i < target.length && at < needle.length; i++) {
    if (target[i] === needle[at]) at++;
  }

  return at === needle.length ? 1 : 0;
}

// paintMention draws the rows of the open popup and marks the selected one. The
// popup is a listbox and the draft keeps the focus: the selected row is named by
// aria-activedescendant, so the reader walks it with the caret.
function paintMention() {
  const box = $("mentions");
  box.textContent = "";
  mentionItems.forEach((row, index) => {
    const node = mk("div", "row" + (index === mentionIndex ? " on" : ""));
    node.id = "mention-" + index;
    node.setAttribute("role", "option");
    node.setAttribute("aria-selected", index === mentionIndex ? "true" : "false");
    node.appendChild(icon(row.dir ? "folder" : "file"));
    node.appendChild(document.createTextNode(row.label));
    // The pointer picks a row without leaving the draft: mousedown is what would
    // move the focus away, so the pick takes it and writes the token back.
    node.onmousedown = (e) => {
      e.preventDefault();
      applyMention(row);
    };
    box.appendChild(node);
  });

  box.hidden = false;
  const input = $("input");
  input.setAttribute("aria-expanded", "true");
  input.setAttribute("aria-activedescendant", "mention-" + mentionIndex);
  const on = box.children[mentionIndex];
  if (on) on.scrollIntoView({ block: "nearest" });
}

// closeMention hides the popup and gives the draft back its plain state.
function closeMention() {
  mentionItems = [];
  mentionIndex = 0;
  mentionFrom = mentionTo = -1;

  const box = $("mentions");
  box.textContent = "";
  box.hidden = true;

  const input = $("input");
  input.setAttribute("aria-expanded", "false");
  input.removeAttribute("aria-activedescendant");
}

// applyMention writes a candidate over the token being completed and puts the
// caret behind it, where the user carries on typing. The @ is the mark that names
// the path as a file, so it is written back with the path and not eaten by it. A
// folder reopens the popup on itself, which is how browsing into a directory
// reads: the pick is the place, not the end of the choice.
function applyMention(row) {
  const box = $("input");
  if (mentionFrom < 0) {
    closeMention();
    return;
  }

  const value = MENTION_MARK + row.value;
  box.value = box.value.slice(0, mentionFrom) + value + box.value.slice(mentionTo);
  const caret = mentionFrom + value.length;
  box.setSelectionRange(caret, caret);
  closeMention();
  box.focus();

  if (row.dir) refreshMention();
}

// mentionKey walks the popup: the arrows move the row, enter or tab writes it,
// escape closes it. The answer says whether the key belonged to the popup, so the
// draft keeps its own keys while the popup is shut.
function mentionKey(e) {
  if (!mentionItems.length) return false;

  if (e.key === "ArrowDown" || e.key === "ArrowUp") {
    const step = e.key === "ArrowDown" ? 1 : -1;
    mentionIndex = (mentionIndex + step + mentionItems.length) % mentionItems.length;
    paintMention();
  } else if (e.key === "Enter" || e.key === "Tab") {
    applyMention(mentionItems[mentionIndex]);
  } else if (e.key === "Escape") {
    closeMention();
  } else {
    return false;
  }

  e.preventDefault();
  return true;
}