// The draft survives a trip to the board and back: the board is a full page
// load, so the text is kept in sessionStorage under the project root. A new
// tab has its own storage, and a sent draft clears its entry.
let draftRestoredFor = "";
function draftKey() {
  return "ksh.draft:" + (projectRoot || projectParam || "");
}
function saveDraft() {
  try {
    const value = $("input").value;
    if (value) sessionStorage.setItem(draftKey(), value);
    else sessionStorage.removeItem(draftKey());
  } catch (e) { /* storage unavailable: the draft lives only in the field */ }
}
function restoreDraft() {
  const key = draftKey();
  if (draftRestoredFor === key || $("input").value) return;
  draftRestoredFor = key;
  try {
    const value = sessionStorage.getItem(key)
      || (key !== "ksh.draft:" ? sessionStorage.getItem("ksh.draft:") : null);
    if (value) $("input").value = value;
  } catch (e) { /* storage unavailable */ }
}

// submit sends the draft: a slash line becomes a protocol command, anything
// else is a prompt with the attachments the page picked up.
function submit() {
  const text = $("input").value;
  if (!text.trim() && !$("image").files.length) return;
  const draft = text.trim();
  $("input").value = "";
  saveDraft();
  closeMention();

  if (draft.startsWith("/") && slash.some((s) => s.name === commandName(draft))) {
    runSlash(draft);
    return;
  }

  const params = { message: draft };
  attachImages().then((images) => {
    if (images.length) params.images = images;
    imageTags(userBlock(draft), images);
    command("prompt", params).then((r) => {
      if (!r.success) {
        meta(r.error.code + ": " + r.error.message, "error");
        if (r.error.code === "busy") showTaskLockNote("", r.error.message);
      }
    });
  });
}

function attachImages() {
  const files = Array.from($("image").files || []);
  $("image").value = "";
  showAttachCount();
  return Promise.all(files.map((file) => new Promise((resolve) => {
    const reader = new FileReader();
    reader.onload = () => {
      // The data URL carries the type the browser read off the file: the server
      // sniffs the bytes and ships its own, and the page echo shows the picture
      // before the answer arrives.
      const url = String(reader.result);
      const head = url.slice(0, url.indexOf(","));
      resolve({
        filename: file.name,
        mime: (head.split(":")[1] || "").split(";")[0],
        data_b64: url.split(",")[1] || "",
      });
    };
    reader.readAsDataURL(file);
  })));
}

// slashAliases are the accepted short names of table commands: a client answers
// an alias of a command the table knows, it never invents a command of its own.
const slashAliases = { exit: "quit" };

// slashName is the command word of a "/" line, without its arguments.
function slashName(line) {
  const space = line.indexOf(" ");
  return (space < 0 ? line.slice(1) : line.slice(1, space)).replace(/^\//, "");
}

// commandName is the command of the table a "/" line names, its alias resolved.
function commandName(line) {
  const name = slashName(line);
  return slashAliases[name] || name;
}

function runSlash(line) {
  const space = line.indexOf(" ");
  const name = commandName(line);
  const args = space < 0 ? "" : line.slice(space + 1).trim();
  const spec = slash.find((s) => s.name === name);
  if (!spec) { meta("unknown command /" + name + " (try /help)"); return; }

  meta("/" + name + (args ? " " + args : ""));
  // The echo is the reader's own act: it pulls the page to the tail from any height.
  scrollDown();
  const done = (r) => {
    if (!r.success) { meta(r.error.code + ": " + r.error.message, "error"); return; }
    report("/" + name, prettyAnswer(r.data));
  };

  // A streaming command shows its work while it runs: the activity of a child
  // run draws its blocks, the output of /bash arrives as text.
  const stream = (type, params) => {
    const id = "w" + (++seq);
    let box = null;
    cmdLive.set(id, (chunk) => {
      // The first chunk names the voice: a child run opens a block of its own,
      // any other command keeps the bare panel.
      if (!box) {
        const head = type === "research" ? subHead(chunk) : null;
        box = head ? subBox(head.role) : plainPanel();
      }
      if (box.chips) subFeed(box, chunk, true);
      else {
        // The panel follows its own tail and the page its own, and only while
        // the reader stands on them.
        const pin = atEdge(box);
        const stick = atBottom();
        append(box, chunk);
        if (pin) box.scrollTop = box.scrollHeight;
        if (stick) scrollDown();
      }
    });
    command(type, params, id).then((r) => {
      cmdLive.delete(id);
      // A child run started from the draft leaves its share of the window on the
      // header; the run of this window is not the one that filled it.
      if (type === "research") parentCtx();
      done(r);
    });
  };

  switch (name) {
    case "inspector": showInspector(); break;
    case "model": {
      // The same words as the terminal: the id, and --default to store it as the
      // default of the global catalog.
      const words = args.split(/\s+/).filter(Boolean);
      const save = words.includes("--default");
      const id = words.find((w) => w !== "--default") || "";
      if (!id) { meta("usage: /model <id> [--default]", "error"); break; }
      command("set_model", { model: id, save }).then(done);
      break;
    }
    case "models": command("list_models").then(done); break;
    case "effort":
      command("set_effort", { effort: args }).then((r) => { done(r); refreshState(); });
      break;
    case "lang":
      if (!args) { refreshRail(); break; }
      command("set_lang", { language: args }).then(done);
      break;
    case "style":
      if (!args) { refreshRail(); break; }
      command("set_style", { style: args }).then((r) => { done(r); if (r.success) paintStyle(r.data.style); });
      break;
    case "bash": stream("bash", { command: args }); break;
    case "rtk": command("rtk", { action: args }).then(done); break;
    case "doctor": command("doctor", { action: args }).then(done); break;
    case "skills": (args ? command("skills", { name: args }).then(done) : showSkills()); break;
    case "research": stream("research", { goal: args }); break;
    case "remember":
      if (!args) { meta("usage: /remember <type> <key> <title> [--claim ...] [--impact ...]", "error"); break; }
      command("remember", { text: args }).then(done);
      break;
    case "memory": showMemoryReview(); break;
    case "project": (args ? setProject(args) : showProjects()); break;
    case "compact": command("compact").then(done); break;
    case "new": newSession(); break;
    case "resume": resumeSlash(args); break;
    case "delete": deleteSlash(args); break;
    case "delete-all": deleteAllSessions(); break;
    case "abort": command("abort").then(refreshState); break;
    case "usage": command("usage").then(done); break;
    case "advisor": command("advisor", { action: args || "toggle" }).then((r) => { done(r); if (r.success) paintAdvisor(r.data); }); break;
    case "help": report("/help", slash.map((s) => "/" + s.name + (s.args ? " " + s.args : "") + " - " + s.help).join("\n")); break;
    case "quit": meta("close this tab to quit"); break;
    default: meta("/" + name + " is not wired in this client");
  }
}
