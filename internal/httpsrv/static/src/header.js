// projectRoot is the directory behind the project name in the header: the state
// carries the name, the switch and the project_change event carry the path.
let projectRoot = "";
// currentModel is the model the agent runs on, kept so a rebuilt list of models
// keeps pointing at it instead of falling back to the first of the catalog.
let currentModel = "";

// showProject names the project in the header. The button keeps its folder mark:
// a control that renamed itself to a bare directory name reads as a label, and
// the picker disappears from sight. The status line carries the name too, and the
// tooltip of the button carries the whole path.
function showProject(name) {
  const button = $("projects");
  button.textContent = "";
  button.appendChild(icon("folder"));
  button.appendChild(document.createTextNode(name || "Project"));
  button.title = projectRoot ? "project: " + projectRoot : "switch the project directory";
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
    $("runstate").className = "dot" + (s.running ? " on" : "");
    showProject(s.project);
    $("status").textContent = [
      s.project,
      s.running ? "running" : "idle",
      s.steer ? "steer " + s.steer : "",
      s.follow_up ? "queue " + s.follow_up : "",
      s.usage ? "tok " + (s.usage.prompt_tokens || 0) + "/" + (s.usage.completion_tokens || 0) : "",
      s.session_path ? s.session_path.split("/").pop() : "",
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
