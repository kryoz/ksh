// projectRoot is the directory this window works on. It starts from the URL the
// page was opened with, the state carries the name, and the project picker moves
// the window to another directory.
// A relative ?project= would resolve against the server working directory,
// so only an absolute path is taken as the root.
let projectRoot = projectParam.startsWith("/") ? projectParam : "";
// currentModel is the model the agent runs on, kept so a rebuilt list of models
// keeps pointing at it instead of falling back to the first of the catalog.
let currentModel = "";
// currentEffort is the reasoning effort the agent runs on, kept beside
// currentModel so a rebuilt effort list keeps pointing at it.
let currentEffort = "";

// showProject names the project in the header and in the window title: a browser
// keeps one tab per project window, and the title is how they tell each other
// apart. The state of the agent is not part of it: the tab carries that as the
// color of its disc, where a reader looks first. The button keeps its folder mark:
// a control that renamed itself to a bare directory name reads as a label, and the
// picker disappears from sight.
function showProject(name, branch) {
  const button = $("projects");
  button.textContent = "";
  button.appendChild(icon("folder"));
  // The name rides a span so it can clip: as a bare text node it is a flex item
  // that refuses to shrink, and a long directory name pushes the branch out.
  const named = mk("span", "name");
  named.textContent = name || "Project";
  button.appendChild(named);
  if (branch) button.appendChild(branchMark(branch));
  document.title = titleFor(name);
  button.title = [projectRoot ? "project: " + projectRoot : "switch the project directory",
    branch ? "branch: " + branch : ""].filter(Boolean).join("  |  ");
}

// branchMark is the branch the project working tree stands on, read by the state
// poll and painted beside the name: the checkout a window is editing is a fact a
// reader checks before they trust what the header says. The mark of the branch is the
// git branch glyph of the page's own icon set, so it reads beside the folder mark.
function branchMark(branch) {
  const mark = mk("span", "branch");
  mark.appendChild(icon("branch"));
  mark.appendChild(document.createTextNode(branch));

  return mark;
}

// titleFor is the window title: the harness and the project of this window.
function titleFor(name) {
  return name ? "ksh - " + name : "ksh";
}

// TAB_HUE is the disc of a tab: the hue of the run, the hue of the rest, and the
// hue of news a background tab has for its reader - the three colors the sheet
// names for a working agent, an idle one and a warning. The value the sheet carries
// is read at the paint, so a theme repaints the tab the way it repaints the page;
// the literals here are the fallback for a sheet that names none of them.
const TAB_HUE = { work: "#9ece6a", rest: "#8b94a3", news: "#e0af68" };

// unseen is the news a tab keeps for a reader who is not looking: the run ended
// while the window was in the background. unseenOn is the phase of the blink.
let unseen = false;
let unseenOn = false;
// The working indicator carries the same braille frames the terminal client
// spins: a frame every 100ms while the agent works, and no timer while it rests.
const spinFrames = ["\u28fe", "\u28fd", "\u28fb", "\u28e7", "\u28f7", "\u28df", "\u28ef", "\u28bf"];
let spinPhase = 0;
let spinTimer = null;

// spinLine is the line of the working mark. The page builds it and keeps it: the
// transcript is emptied when a session opens, so a node that lived in the markup
// of the stream would be emptied with it and leave the run with no mark at all.
let spinLine = null;

function setSpinning(on) {
  if (on && !spinTimer) {
    spinTimer = setInterval(() => {
      spinPhase = (spinPhase + 1) % spinFrames.length;
      spinMark().textContent = spinFrames[spinPhase];
      rideTail();
    }, 100);
  } else if (!on && spinTimer) {
    clearInterval(spinTimer);
    spinTimer = null;
    spinPhase = 0;
  }
  if (!on) {
    if (spinLine) spinLine.hidden = true;
    return;
  }
  const el = spinMark();
  el.hidden = false;
  el.textContent = spinFrames[spinPhase];
  rideTail();
}

function spinMark() {
  if (!spinLine) {
    spinLine = document.createElement("div");
    spinLine.className = "spinline";
  }
  return spinLine;
}

// rideTail puts the working mark on the last line of the stream: a block that
// landed since the frame it rode there pushes it down, so the mark rides back to
// the end and the run is read where the text is read.
function rideTail() {
  const box = transcript();
  if (box.lastChild !== spinLine) box.appendChild(spinLine);
}

// advisorWaitLine is the wait of a settled task turn on the advisor review: the
// main agent is already idle, so the spinner of the run is gone and the task
// would read as finished while the status change is still held. It is built
// once; the state survives a history replay, which clears the transcript and
// detaches the line, so replay() puts it back through restoreAdvisorWaiting.
let advisorWaitLine = null;
let advisorWaiting = false;
function setAdvisorWaiting(on) {
  advisorWaiting = !!on;
  if (!on) {
    if (advisorWaitLine) advisorWaitLine.hidden = true;
    return;
  }
  showWaitLine();
}
function showWaitLine() {
  if (!advisorWaitLine) {
    advisorWaitLine = document.createElement("div");
    advisorWaitLine.className = "advisor-wait";
    advisorWaitLine.setAttribute("role", "status");
    advisorWaitLine.textContent = "advisor: waiting for review before the status change...";
  }
  advisorWaitLine.hidden = false;
  const box = transcript();
  if (box.lastChild !== advisorWaitLine) box.appendChild(advisorWaitLine);
  if (atBottom()) scrollDown();
}
function restoreAdvisorWaiting() {
  if (advisorWaiting && advisorWaitLine) showWaitLine();
}
let unseenTimer = null;

// paintFavicon puts the state of the agent on the disc of the tab. The mark is an
// inline SVG behind a data URL: the page ships no image file and fetches none, so
// the browser is handed the picture the page is painted with.
function paintFavicon() {
  const vars = getComputedStyle(document.documentElement);
  const news = unseen && unseenOn;
  const want = running ? "work" : (news ? "news" : "rest");
  const hue = vars.getPropertyValue(running ? "--ok" : (news ? "--warn" : "--dim")).trim()
    || TAB_HUE[want];
  $("favicon").href = "data:image/svg+xml," + encodeURIComponent(
    "<svg xmlns='http://www.w3.org/2000/svg' viewBox='0 0 16 16'>"
    + "<circle cx='8' cy='8' r='7' fill='" + hue + "'/></svg>");
}

// markUnseen is the call a finished run makes on a background tab: the disc
// alternates between the hue of the news and the plain one, so the tab moves in the
// shelf and the reader comes back to the answer. The title is left alone: a
// blinking title is a title nobody can read, and the disc is where a reader looks
// first. The blink rides a page timer, and a browser throttles the timers of a
// hidden page, so the steady mark is the part that always lands and the blink is
// what a recently hidden tab adds on top.
function markUnseen() {
  if (unseen) return;
  unseen = true;
  unseenOn = true;
  unseenTimer = setInterval(() => {
    unseenOn = !unseenOn;
    paintFavicon();
  }, 1000);
  paintFavicon();
}

// clearUnseen is the reader coming back to the tab: the blink stops and the disc
// takes the state of the agent back.
function clearUnseen() {
  if (!unseen) return;
  unseen = false;
  unseenOn = false;
  clearInterval(unseenTimer);
  unseenTimer = null;
  paintFavicon();
}

function refreshState() {
  const gen = sessionGen;
  command("get_state").then((r) => {
    if (!r.success) return;
    const s = r.data;
    // A window opened without ?project= still needs the root to address its commands.
    // s.project is only the directory name for display; the full root is project_root.
    if (!projectRoot && s.project_root) projectRoot = s.project_root;
    restoreDraft();
    const path = s.session_path || "";
    if (gen === sessionGen && path) {
      if (sessionPath && path !== sessionPath) {
        startSession("session: " + path, path);
        return;
      }
      sessionPath = path;
    }
    running = !!s.running;
    // The model of the state read is the model the agent runs on: the model
    // pick of the readout is marked from it.
    currentModel = s.model || currentModel;
    paintModelSelect();
    currentEffort = s.effort || "";
    paintEffortSelect();
    setSpinning(s.running);
    // The composer carries one run mark: send while the agent rests, stop while
    // it works, so the button on the screen is the action the state allows.
    $("send").hidden = s.running;
    $("abort").hidden = !s.running;
    $("runstate").className = "dot" + (s.running ? " on" : "");
    showProject(s.project, s.branch);
    paintFavicon();
    $("status").textContent = [
      s.running ? "running" : "idle",
      s.steer ? "steer " + s.steer : "",
      s.follow_up ? "queue " + s.follow_up : "",
      s.usage ? "tok " + (s.usage.prompt_tokens || 0) + "/" + (s.usage.completion_tokens || 0) : "",
    ].filter(Boolean).join("  |  ");
    refreshTaskWidget();
  });
}

// paintModelSelect marks the model the agent runs on in the model pick of the
// readout: the select is built by refreshRail, so a read that lands before it
// leaves the pick of the last building alone.
function paintModelSelect() {
  const select = $("modelSelect");
  if (select && currentModel) {
    select.value = currentModel;
    select.title = currentModel;
  }
}

// paintEffortSelect marks the reasoning effort the agent runs on in the effort
// pick of the readout, the way paintModelSelect marks the model: a task that
// sets its own effort on start reaches the open window through model_change
// and the state poll, not through a rail rebuild.
function paintEffortSelect() {
  const select = $("effortSelect");
  if (select) select.value = currentEffort;
}

function loadCommands() {
  command("get_commands").then((r) => {
    if (r.success) slash = r.data.slash || [];
  });
}
