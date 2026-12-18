// projectRoot is the directory this window works on. It starts from the URL the
// page was opened with, the state carries the name, and the project picker moves
// the window to another directory.
let projectRoot = projectParam;
// currentModel is the model the agent runs on, kept so a rebuilt list of models
// keeps pointing at it instead of falling back to the first of the catalog.
let currentModel = "";

// showProject names the project in the header and in the window title: a browser
// keeps one tab per project window, and the title is how they tell each other
// apart. The state of the agent is not part of it: the tab carries that as the
// color of its disc, where a reader looks first. The button keeps its folder mark:
// a control that renamed itself to a bare directory name reads as a label, and the
// picker disappears from sight.
function showProject(name) {
  const button = $("projects");
  button.textContent = "";
  button.appendChild(icon("folder"));
  button.appendChild(document.createTextNode(name || "Project"));
  document.title = titleFor(name);
  button.title = projectRoot ? "project: " + projectRoot : "switch the project directory";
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

function setSpinning(on) {
  const el = $("spin");
  if (on && !spinTimer) {
    spinTimer = setInterval(() => {
      spinPhase = (spinPhase + 1) % spinFrames.length;
      el.textContent = spinFrames[spinPhase];
    }, 100);
  } else if (!on && spinTimer) {
    clearInterval(spinTimer);
    spinTimer = null;
    spinPhase = 0;
  }
  el.hidden = !on;
  if (on) el.textContent = spinFrames[spinPhase];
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
  command("get_state").then((r) => {
    if (!r.success) return;
    const s = r.data;
    running = !!s.running;
    // The select follows the running model: the list is built once, and the state
    // read is what keeps the mark on the model the agent actually uses.
    currentModel = s.model || currentModel;
    if (currentModel) $("models").value = currentModel;
    setSpinning(s.running);
    $("runstate").className = "dot" + (s.running ? " on" : "");
    showProject(s.project);
    paintFavicon();
    // The name of the project and the session file live in the button and in the
    // title, so the status line carries only the state of the run.
    $("status").textContent = [
      s.running ? "running" : "idle",
      s.steer ? "steer " + s.steer : "",
      s.follow_up ? "queue " + s.follow_up : "",
      s.usage ? "tok " + (s.usage.prompt_tokens || 0) + "/" + (s.usage.completion_tokens || 0) : "",
    ].filter(Boolean).join("  |  ");
  });
}

function loadModels() {
  command("list_models").then((r) => {
    if (!r.success) return;
    const select = $("models");
    select.textContent = "";
    (r.data || []).forEach((m) => {
      const option = document.createElement("option");
      option.value = m.id;
      option.textContent = m.id;
      select.appendChild(option);
    });
    // The select shows the model the agent runs on, not the first of the list:
    // a rebuilt list without this reads as a switch that never happened.
    if (currentModel) select.value = currentModel;
  });
}

function loadCommands() {
  command("get_commands").then((r) => {
    if (r.success) slash = r.data.slash || [];
  });
}
