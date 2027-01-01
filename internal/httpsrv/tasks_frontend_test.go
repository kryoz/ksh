package httpsrv

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestTasksBoardFrontend checks the logic that decides what the board offers and
// where "Войти" lands, plus the syntax of the assembled page script. Node is
// only a JavaScript interpreter here: no test framework or dependency is added.
func TestTasksBoardFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	page, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading the page: %v", err)
	}
	parts := strings.Split(string(page), "<script>\n")
	if len(parts) < 3 {
		t.Fatal("the page does not carry its two script blocks")
	}
	script := strings.SplitN(parts[2], "\n</script>", 2)[0]
	check := exec.Command(node, "--check")
	check.Stdin = strings.NewReader(script)
	if out, err := check.CombinedOutput(); err != nil {
		t.Fatalf("page script syntax: %v\n%s", err, out)
	}

	for _, id := range []string{
		`id="board"`, `id="taskMgrState"`, `id="taskMgrOn"`, `id="taskMgrOff"`,
		`id="taskMgrForceOff"`, `id="taskCreateBtn"`, `id="taskFilterStatus"`,
		`id="taskFilterProject"`, `id="taskList"`, `id="taskPrevBtn"`,
		`id="taskNextBtn"`, `id="taskPageState"`,
		`id="boardNotices"`, `id="boardLog"`, `id="taskHistory"`,
		`id="taskHistoryClose"`, `id="tasksLink"`, `id="boardBack"`,
	} {
		if !strings.Contains(string(page), id) {
			t.Errorf("the page is missing %s", id)
		}
	}
	if !strings.Contains(string(page), `title="Task pipeline" aria-label="Task pipeline">Task pipeline</a>`) {
		t.Error("the header link is not the Task pipeline button")
	}
	if !strings.Contains(string(page), `<button id="boardBack" type="button" class="icon" title="Закрыть доску и вернуться в проект"`) ||
		!strings.Contains(string(page), `$("boardBack").appendChild(icon("close"))`) {
		t.Error("the board close is not an icon-only close button")
	}
	if strings.Contains(string(page), "В клиент проекта") {
		t.Error("the old boardBack text link is still present")
	}
	if !strings.Contains(string(page), `<span class="pipeline-switch">
        <span class="pipeline-label">Pipeline</span>
        <button id="taskMgrOn"`) {
		t.Error("the Pipeline label does not lead the manager switches")
	}
	if !strings.Contains(string(page), `dive.textContent = "Войти"`) {
		t.Error("the board task entry button has the wrong label")
	}
	if !strings.Contains(string(page), `mk("button", "style-toggle")`) {
		t.Error("the task form does not use the style toggle button")
	}
	for _, fragment := range []string{
		`commit.type = "checkbox"`,
		`Делать commit по завершении`,
		`commitOnDone: commit.checked`,
		`advisor.type = "checkbox"`,
		`Включить advisor`,
		`advisor: advisor.checked`,
		`lang.value = (task && task.lang) || "none"`,
		`.task-card[data-status="IN PROGRESS"]`,
		`.task-card[data-status="CODE REVIEW"]`,
		`--task-active-bg`,
		`<strong>История изменений</strong>`,
		`aria-label="История изменений"`,
		`del.dataset.action = "delete"`,
		`command("task_delete", { id: task.id })`,
		`taskAttachmentURL`, `taskReadFiles`, `task-attach-form`, `attach-list`,
		`.task-pipeline`, `.pipeline-step.current`, `.pipeline-label`,
	} {
		if !strings.Contains(string(page), fragment) {
			t.Errorf("the page is missing %s", fragment)
		}
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));

assert.equal(boardURL(), "/?view=tasks&token=tok");
assert.equal(boardURL("/a b"), "/?view=tasks&project=%2Fa%20b&token=tok");
assert.equal(projectURL("/a b"), "/?project=%2Fa%20b&token=tok");
assert.equal(projectURL("/p", "t1", "db#s1"), "/?project=%2Fp&task=t1&session=db%23s1&token=tok");
assert.equal(projectURL("/p", "t1"), "/?project=%2Fp&task=t1&token=tok");
// default project when the board was opened directly.
global.projectParam = "/a b";
global.location = { href: "" };
closeBoard();
assert.equal(global.location.href, "/?project=%2Fa%20b&token=tok");
global.projectParam = "";
closeBoard();
assert.equal(global.location.href, "/?token=tok");

const actions = (status, manager) => taskActions({ status }, manager).map((a) => a.action);
assert.deepEqual(actions("NEW"), ["cancel"]);
assert.deepEqual(actions("NEW", { enabled: true }), ["cancel"]);
assert.deepEqual(actions("NEW", { enabled: false }), ["start", "cancel"]);
assert.deepEqual(actions("IN PROGRESS"), ["pause", "approve", "cancel"]);
assert.deepEqual(actions("CODE REVIEW"), ["pause", "approve", "cancel"]);
assert.deepEqual(actions("PENDING"), ["answer", "cancel"]);
assert.deepEqual(actions("DONE"), []);
assert.deepEqual(actions("CANCELED"), []);

const session = (task) => taskTargetSession(Object.assign(
  { sessionPath: "s1", reviewSessionPath: "r1" }, task));
assert.equal(session({ status: "CODE REVIEW" }), "r1");
assert.equal(session({ status: "PENDING", previousStatus: "CODE REVIEW" }), "r1");
assert.equal(session({ status: "PENDING", previousStatus: "IN PROGRESS" }), "s1");
assert.equal(session({ status: "IN PROGRESS" }), "s1");
assert.equal(session({ status: "PENDING", previousStatus: "CODE REVIEW", reviewSessionPath: "" }), "s1");

const expired = { text: "бронь истекла, ждёт слота", expired: true };
assert.deepEqual(taskReservationLabel({ status: "PENDING", pauseReservationUntil: 0 }, 1000), expired);
assert.deepEqual(taskReservationLabel({ status: "PENDING", pauseReservationUntil: 1000 }, 1000), expired);
assert.deepEqual(taskReservationLabel({ status: "PENDING", pauseReservationUntil: 61000 }, 1000),
  { text: "бронь: 1:00", expired: false });
assert.equal(taskReservationLabel({ status: "NEW", pauseReservationUntil: 61000 }, 1000).text, "");

assert.deepEqual(Object.keys(taskCreateError({ project: "", description: "  ", type: "coding" })).sort(),
  ["description", "project"]);
assert.deepEqual(taskCreateError({ project: "/x", description: "do", type: "coding" }), {});
assert.match(taskCreateError({ project: "/x", description: "do", type: "bad" }).type, /common/);
assert.match(taskCreateError({ project: "/x", description: "do", style: "wild" }).style, /constrained/);
assert.match(taskCreateError({ project: "/x", description: "do", lang: "bad name" }).lang, /шаблон/);
assert.equal(TASK_STYLE_ICON.restrained, "stone");
assert.equal(TASK_STYLE_ICON.creative, "spark");
assert.equal(taskCommitDefault("coding"), true);
assert.equal(taskCommitDefault("common"), false);
assert.ok(taskCompare({ createdAt: 2000, id: "b" }, { createdAt: 1000, id: "a" }) < 0);
assert.ok(taskCompare({ createdAt: 1000, id: "a" }, { createdAt: 2000, id: "b" }) > 0);
assert.ok(taskCompare({ createdAt: 1000, id: "b" }, { createdAt: 1000, id: "a" }) < 0);
// Id ties follow SQLite BINARY collation, not locale-aware collation.
assert.ok(taskCompare({ createdAt: 1000, id: "A" }, { createdAt: 1000, id: "a" }) > 0);
assert.ok(taskCompare({ createdAt: 1000, id: "a0" }, { createdAt: 1000, id: "9f" }) < 0);
assert.equal(taskProjectName("/Users/me/Projects/ksh/"), "ksh");
assert.equal(taskProjectName("/"), "/");
assert.equal(taskMatchesFilters({ status: "NEW", project: "/a" }, { status: "NEW", project: "" }), true);
assert.equal(taskMatchesFilters({ status: "NEW", project: "/a" }, { status: "", project: "/b" }), false);
assert.equal(taskCanDive({ status: "NEW", sessionPath: "s1" }), false);
assert.equal(taskCanDive({ status: "IN PROGRESS", sessionPath: "s1" }), true);
assert.equal(taskCanDive({ status: "CODE REVIEW", sessionPath: "s1" }), true);
assert.equal(taskCanDive({ status: "PENDING", sessionPath: "s1" }), false);
assert.equal(taskCanDive({ status: "DONE", sessionPath: "s1" }), false);
assert.equal(taskCanDive({ status: "CANCELED", sessionPath: "s1" }), false);
assert.match(taskManagerText({ enabled: true, busySlots: 1, maxWorkers: 2, reservations: 1, locks: ["/a"] }),
  /on \| слоты 1\/2 \| брони 1 \| lock: \/a/);
global.mk = (tag, cls) => {
  const list = new Set(cls ? [cls] : []);
  return { tag, className: cls || "", children: [], dataset: {}, textContent: "",
    classList: { add(c) { list.add(c); }, remove(c) { list.delete(c); }, toggle() {}, contains(c) { return list.has(c); } },
    attrs: {}, setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener() {}, appendChild(c) { this.children.push(c); return c; } };
};
global.icon = (name) => ({ name });
const card = buildTaskCard({ id: "1", status: "NEW", type: "coding", lang: "go",
  style: "creative", project: "/a/b/ksh", createdAt: 1000, updatedAt: 1000, description: "desc" });
assert.equal(card.children[0].className, "task-head");
assert.equal(card.children[1].className, "task-project");
assert.equal(card.children[1].children[0].textContent, "/a/b/ksh");
assert.equal(card.children[0].children[4].className, "task-type");
assert.equal(card.children[0].children[4].textContent, "coding");
assert.equal(card.children[0].children[5].textContent, "go");
assert.equal(card.children[0].children[6].children[1].textContent, "creative");
assert.equal(card.children[0].children[1].className, "task-project-name");
assert.equal(card.children[0].children[1].textContent, "ksh");
assert.equal(card.children[0].children[3].className, "grow");
assert.ok(!card.children[0].children.some((c) => c.className === "task-status"));
assert.equal(card.children[2].className, "task-pipeline");
assert.equal(card.children[3].className, "task-desc");
const facts = card.children.find((c) => c.className === "task-facts");
assert.equal(facts.children.length, 2);
assert.equal(card.classList.contains("draggable"), true);
assert.equal(card.draggable, true);
assert.equal(card.children[0].children[0].className, "task-drag-handle");
assert.equal(card.children[0].children[0].children[0].name, "grip");
assert.equal(card.children[0].children[0].tag, "span");

const done = buildTaskCard({ id: "2", status: "DONE", type: "common", lang: "none",
  style: "restrained", project: "/a/b", createdAt: 1000, updatedAt: 1000, description: "done" });
assert.equal(done.classList.contains("draggable"), false);
assert.equal(!!done.draggable, false);
assert.equal(done.children[0].children[0].className, "task-project-name");
assert.equal(done.children[0].children[0].textContent, "b");
assert.equal(done.children[0].children[1].className, "task-id");
const withModel = buildTaskCard({ id: "3", status: "NEW", type: "coding", lang: "none",
  style: "restrained", project: "/a/b", model: "claude-sonnet-4-5", reasoningEffort: "high",
  createdAt: 1000, updatedAt: 1000, description: "m" });
const modelChip = withModel.children[0].children.find((c) => c.className === "task-model");
assert.ok(modelChip);
assert.equal(modelChip.children[0].textContent, "claude-sonnet-4-5");
assert.equal(modelChip.children[1].textContent, "· high");
const noModel = buildTaskCard({ id: "4", status: "NEW", type: "coding", lang: "none",
  style: "restrained", project: "/a/b", createdAt: 1000, updatedAt: 1000, description: "n" });
assert.ok(!noModel.children[0].children.some((c) => c.className === "task-model"));
assert.ok(taskCompare({ queueRank: 3, createdAt: 1000, id: "a" }, { queueRank: 2, createdAt: 9000, id: "b" }) < 0);
assert.ok(taskCompare({ queueRank: 0, createdAt: 2000, id: "a" }, { queueRank: 0, createdAt: 1000, id: "b" }) < 0);
assert.equal(taskCanDrag({ status: "NEW" }), true);
assert.equal(taskCanDrag({ status: "DONE" }), false);
assert.deepEqual(taskReorderIds(["a", "b", "c", "d"], "d", "b", false), ["a", "d", "b", "c"]);
assert.deepEqual(taskReorderIds(["a", "b", "c"], "a", "b", true), ["b", "a", "c"]);

assert.deepEqual(taskWorkflow({ type: "common", status: "NEW" }),
  ["NEW", "IN PROGRESS", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "coding", status: "DONE" }),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "common", status: "CANCELED" }),
  ["NEW", "IN PROGRESS", "CANCELED"]);
assert.deepEqual(taskWorkflow({ type: "coding", status: "CANCELED" }),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "CANCELED"]);
assert.deepEqual(taskWorkflow({ type: "common", status: "PENDING", previousStatus: "IN PROGRESS" }),
  ["NEW", "IN PROGRESS", "PENDING", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "coding", status: "PENDING", previousStatus: "IN PROGRESS" }),
  ["NEW", "IN PROGRESS", "PENDING", "CODE REVIEW", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "coding", status: "PENDING", previousStatus: "CODE REVIEW" }),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "PENDING", "DONE"]);
// A pause whose previous stage is missing or stale falls back to just before DONE.
assert.deepEqual(taskWorkflow({ type: "common", status: "PENDING" }),
  ["NEW", "IN PROGRESS", "PENDING", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "coding", status: "PENDING", previousStatus: "DONE" }),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "PENDING", "DONE"]);
assert.deepEqual(taskWorkflow({ type: "constructor", status: "NEW" }),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "DONE"]);

const flow = buildTaskPipeline({ type: "coding", status: "PENDING", previousStatus: "CODE REVIEW" });
const steps = flow.children.filter((c) => c.className.includes("pipeline-step"));
assert.deepEqual(steps.map((s) => s.children[1].textContent),
  ["NEW", "IN PROGRESS", "CODE REVIEW", "PENDING", "DONE"]);
assert.equal(steps[3].className, "pipeline-step current");
assert.equal(steps[3].attrs["aria-current"], "step");
assert.equal(steps[2].className, "pipeline-step passed");
assert.equal(steps[4].className, "pipeline-step");
assert.equal(flow.children.filter((c) => c.className.includes("pipeline-arrow")).length, 4);
const unknown = buildTaskPipeline({ type: "coding", status: "UNKNOWN" });
assert.equal(unknown.children.filter((c) => c.className.includes("current") ||
  c.className.includes("passed")).length, 0);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("board logic: %v\n%s", err, out)
	}
}

// TestTasksBoardPageNavigation checks offset pages, the page indicator and
// the prev/next guards against the server's total count.
func TestTasksBoardPageNavigation(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
const noop = () => {};
const el = () => ({ textContent: "", hidden: false, disabled: false, dataset: {},
  appendChild() {}, querySelector: () => null, replaceWith() {}, setAttribute() {}, addEventListener() {},
  classList: { add: noop, remove: noop, toggle: noop, contains: () => false } });
const nodes = { taskList: el(), taskPrevBtn: el(), taskNextBtn: el(), taskPageState: el(), taskRefreshBtn: el() };
global.$ = (id) => nodes[id] || el();
global.mk = () => el();
global.icon = () => ({});
global.CSS = { escape: (s) => s };
global.document = { querySelectorAll: () => [], querySelector: () => null, createElement: () => el() };
global.meta = noop;
global.loadManagerStatus = noop;
global.scheduleManagerStatus = noop;
const base = { type: "common", lang: "none", style: "restrained", project: "/p",
  queueRank: 0, updatedAt: 1, description: "d" };
const task = (id, createdAt, status = "NEW") =>
  Object.assign({}, base, { id, createdAt, status });
let total = 43;
const PAGE = 20;
const pages = {
  0: { tasks: [task("5", 5000), task("4", 4000)], total: total },
  [PAGE]: { tasks: [task("3", 3000), task("2", 2000, "DONE")], total: total },
  [2 * PAGE]: { tasks: [task("1", 1000)], total: total }
};
const calls = [];
global.command = (name, params) => {
  assert.equal(name, "task_list");
  calls.push(params);
  return Promise.resolve({ success: true, data: pages[params.offset] || { tasks: [], total: total } });
};
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
assert.equal(TASK_PAGE_SIZE, PAGE);
const flush = () => new Promise((r) => setImmediate(r));
(async () => {
  await loadTasks(true);
  assert.deepEqual(taskState.order, ["5", "4"]);
  assert.equal(taskState.total, 43);
  assert.equal(nodes.taskPageState.textContent, "Страница 1 из 3 (43)");
  assert.equal(nodes.taskPrevBtn.hidden, true);
  assert.equal(nodes.taskNextBtn.hidden, false);

  goTaskPage(1);
  await flush();
  assert.equal(taskState.page, 1);
  assert.deepEqual(taskState.order, ["3", "2"]);
  assert.equal(nodes.taskPrevBtn.hidden, false);
  assert.equal(nodes.taskNextBtn.hidden, false);
  assert.equal(nodes.taskPageState.textContent, "Страница 2 из 3 (43)");
  assert.equal(calls[calls.length - 1].offset, TASK_PAGE_SIZE);

  goTaskPage(2);
  await flush();
  assert.deepEqual(taskState.order, ["1"]);
  assert.equal(nodes.taskNextBtn.hidden, true);
  assert.equal(nodes.taskPageState.textContent, "Страница 3 из 3 (43)");

  const before = calls.length;
  goTaskPage(3);
  goTaskPage(-1);
  assert.equal(calls.length, before);
  assert.equal(taskState.page, 2);

  goTaskPage(0);
  await flush();
  assert.equal(taskState.page, 0);
  assert.deepEqual(taskState.order, ["5", "4"]);
  assert.equal(nodes.taskPrevBtn.hidden, true);

  // A snapshot outside the current page reloads the page from the server.
  const beforeReload = calls.length;
  taskState.filters.status = "NEW";
  upsertTask(task("99", 99, "DONE"));
  assert.equal(calls.length, beforeReload);
  taskState.filters.status = "";
  upsertTask(task("0", 500, "NEW"));
  assert.equal(calls.length, beforeReload + 1);
  assert.equal(calls[calls.length - 1].offset, 0);
  await flush();

  // When the current page empties after deletions, jump to the last page.
  goTaskPage(2);
  await flush();
  total = 25;
  pages[2 * PAGE] = { tasks: [], total };
  await loadTasks();
  await flush();
  assert.equal(taskState.page, 1);
  assert.equal(calls[calls.length - 1].offset, TASK_PAGE_SIZE);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("board page navigation: %v\n%s", err, out)
	}
}

// TestTasksBoardBootOrder executes the assembled page script in board mode, so
// calling initBoard before the tasks part's consts are initialized fails here
// instead of in the browser.
func TestTasksBoardBootOrder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
const el = () => new Proxy({
  children: [],
  style: new Proxy({}, { get: () => noop }),
  classList: { add: noop, remove: noop, toggle: noop, contains: () => false },
  dataset: {},
  appendChild(c) { this.children.push(c); return c; },
  get firstChild() { return null; }
}, { get(t, k) { return k in t ? t[k] : noop; }, set(t, k, v) { t[k] = v; return true; } });
let statusSelect = null;
global.location = { search: "?view=tasks&token=tok" };
global.setInterval = noop;
global.fetch = () => new Promise(() => {});
global.EventSource = class { close() {} };
global.getComputedStyle = () => ({ getPropertyValue: () => "" });
global.window = {
  addEventListener: noop,
  matchMedia: () => ({ matches: false, addEventListener: noop }),
  confirm: () => true,
  localStorage: { getItem: () => null, setItem: noop },
  sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop }
};
global.document = {
  documentElement: el(), body: el(), hidden: false,
  addEventListener: noop, createElement: el, createElementNS: el,
  querySelector: el, querySelectorAll: () => [],
  getElementById(id) {
    const node = el();
    if (id === "taskFilterStatus") statusSelect = node;
    return node;
  }
};
const page = fs.readFileSync("index.html", "utf8");
const script = page.split("<script>\n")[2].split("\n</script>")[0];
vm.runInThisContext(script);
assert.deepEqual(statusSelect.children.map((c) => c.value),
  ["", "NEW", "IN PROGRESS", "CODE REVIEW", "PENDING", "DONE", "CANCELED"]);
`
	cmd := exec.Command(node)
	cmd.Dir = filepath.Join("static")
	cmd.Stdin = strings.NewReader(logic)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("board boot order: %v\n%s", err, out)
	}
}

// TestLeaveGuardAllowsBoardSwitch checks that moving to the tracker during a
// running turn does not ask the browser's leave question, while leaving the
// window still does.
func TestLeaveGuardAllowsBoardSwitch(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const src = fs.readFileSync("src/events.js", "utf8");
const noop = () => {};

function boot() {
  const listeners = {};
  const tasksLink = { href: "" };
  const location = { href: "http://localhost/?token=tok" };
  vm.runInNewContext("let running = true; let projectRoot = \"/p\";\n" + src, {
    token: "tok", boardMode: false, newWindowParam: false, location,
    boardURL: (from) => "/?view=tasks" + (from ? "&project=" + encodeURIComponent(from) : "") + "&token=tok",
    EventSource: class { close() {} },
    window: { addEventListener: (name, fn) => { listeners[name] = fn; } },
    document: { addEventListener: noop },
    $: () => tasksLink,
    loadHistory: () => Promise.resolve(),
    loadCommands: noop, refreshState: noop, refreshCtx: noop,
    refreshMemoryBadge: noop, refreshChangedBadge: noop,
    listen: noop, enterTaskTarget: noop, tickSlow: noop, setInterval: noop, saveDraft: noop
  });
  return {
    tasksLink, location,
    leave() {
      const e = { defaultPrevented: false, returnValue: "", preventDefault() { this.defaultPrevented = true; } };
      listeners.beforeunload(e);
      return e.defaultPrevented;
    }
  };
}

const click = (mods) => Object.assign({
  button: 0, defaultPrevented: false,
  preventDefault() { this.defaultPrevented = true; }
}, mods);

let g = boot();
assert.equal(g.leave(), true);
g.tasksLink.onclick(click());
assert.equal(g.location.href, "/?view=tasks&project=%2Fp&token=tok");
assert.equal(g.leave(), false);

g = boot();
g.tasksLink.onclick(click({ ctrlKey: true }));
assert.equal(g.leave(), true);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("leave guard: %v\n%s", err, out)
	}
}

// TestTasksBoardHistoryColumn checks that the task event log renders in the
// right-hand column and that a slow task_get cannot overwrite a newer choice.
func TestTasksBoardHistoryColumn(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
const deferred = [];
const nodes = {
  taskHistory: { hidden: true, textContent: "", children: [], appendChild(c) { this.children.push(c); } },
  taskHistoryClose: { hidden: true }
};
global.$ = (id) => nodes[id];
global.mk = (tag, cls) => ({ tag, className: cls || "", textContent: "", children: [], appendChild(c) { this.children.push(c); } });
global.command = (name, params) => {
  assert.equal(name, "task_get");
  return new Promise((resolve, reject) => deferred.push({ id: params.id, resolve, reject }));
};
global.document = { querySelectorAll: () => [] };
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));

(async () => {
  showTaskHistory("a");
  assert.equal(taskState.historyTask, "a");
  assert.equal(nodes.taskHistory.hidden, false);
  assert.equal(nodes.taskHistoryClose.hidden, false);
  assert.equal(nodes.taskHistory.textContent, "загрузка...");
  assert.equal(deferred.length, 1);

  showTaskHistory("b");
  assert.equal(deferred.length, 2);
  deferred[0].resolve({ success: true, data: { events: [{ at: 1, fromStatus: "NEW", toStatus: "IN PROGRESS", actor: "manager" }] } });
  await flush();
  assert.equal(nodes.taskHistory.textContent, "загрузка...");

  deferred[1].resolve({ success: true, data: { events: [] } });
  await flush();
  assert.equal(nodes.taskHistory.children[0].className, "hist-head");
  assert.match(nodes.taskHistory.children[0].textContent, /#b/);
  assert.equal(nodes.taskHistory.children[1].textContent, "сессий пока нет");
  assert.equal(nodes.taskHistory.children[2].textContent, "переходов пока нет");

  closeTaskHistory();
  assert.equal(taskState.historyTask, "");
  assert.equal(nodes.taskHistory.hidden, true);
  assert.equal(nodes.taskHistory.textContent, "");
  assert.equal(nodes.taskHistoryClose.hidden, true);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("history column: %v\n%s", err, out)
	}
}

// TestTasksBoardHistorySessions checks that the history column links the
// task's sessions and that a click opens the chosen one, not the live one.
func TestTasksBoardHistorySessions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
const opened = [];
global.window = { open(url, target) { opened.push([url, target]); return {}; } };
global.location = { href: "" };
const nodes = {
  taskHistory: { hidden: true, textContent: "", children: [], appendChild(c) { this.children.push(c); } },
  taskHistoryClose: { hidden: true }
};
global.$ = (id) => nodes[id];
global.mk = (tag, cls) => ({ tag, className: cls || "", textContent: "", title: "", children: [],
  appendChild(c) { this.children.push(c); return c; } });
global.command = (name, params) => {
  assert.equal(name, "task_get");
  return Promise.resolve({ success: true, data: {
    task: { id: "b", project: "/p", sessionPath: "db#main1", reviewSessionPath: "db#rev1" },
    events: [{ at: 1, fromStatus: "NEW", toStatus: "IN PROGRESS", actor: "manager" }]
  } });
};
global.document = { querySelectorAll: () => [] };
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));
assert.deepEqual(taskSessions({ sessionPath: "s1" }).map((s) => s.kind), ["main"]);
assert.deepEqual(taskSessions({ sessionPath: "s1", reviewSessionPath: "s1" }).map((s) => s.kind), ["main"]);
assert.deepEqual(taskSessions({}).length, 0);
assert.equal(sessionShortName("db#abc"), "abc");
assert.equal(sessionShortName("plain"), "plain");
(async () => {
  showTaskHistory("b");
  await flush();
  const section = nodes.taskHistory.children.find((c) => c.className === "hist-sessions");
  assert.ok(section);
  assert.equal(section.children[0].textContent, "Сессии");
  const buttons = section.children.filter((c) => c.className === "hist-session");
  assert.deepEqual(buttons.map((b) => b.textContent),
    ["основная · main1", "код-ревью · rev1"]);
  assert.equal(buttons[1].title, "db#rev1");
  buttons[1].onclick();
  assert.deepEqual(opened, [["/?project=%2Fp&task=b&session=db%23rev1&token=tok", "_blank"]]);
  assert.equal(global.location.href, "");
  buttons[0].onclick();
  assert.deepEqual(opened[1], ["/?project=%2Fp&task=b&session=db%23main1&token=tok", "_blank"]);
  // A blocked popup falls back to this tab.
  global.window.open = () => null;
  buttons[0].onclick();
  assert.equal(global.location.href, "/?project=%2Fp&task=b&session=db%23main1&token=tok");
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("history sessions: %v\n%s", err, out)
	}
}

// TestModalOutsideBoard guards the top-level placement of the dialog: a modal
// inside the hidden board opens with zero size and makes the whole page inert.
func TestModalOutsideBoard(t *testing.T) {
	body, err := os.ReadFile("static/src/body.html")
	if err != nil {
		t.Fatalf("reading body: %v", err)
	}
	tags := regexp.MustCompile(`<(/?)(section|dialog)\b[^>]*>`).FindAllStringSubmatch(string(body), -1)
	var stack []string
	for _, m := range tags {
		name := m[2]
		if m[1] == "/" {
			if len(stack) == 0 || stack[len(stack)-1] != name {
				t.Fatalf("unbalanced </%s>", name)
			}
			stack = stack[:len(stack)-1]
			continue
		}
		if name == "dialog" && len(stack) > 0 {
			t.Fatalf("dialog is nested inside %v", stack)
		}
		stack = append(stack, name)
	}
	if len(stack) > 0 {
		t.Fatalf("unclosed tags: %v", stack)
	}
}

// TestTasksBoardStartButtonFollowsManagerMode checks that a NEW card shows
// "Запустить" only while automatic mode is off, and repaints when the mode flips.
func TestTasksBoardStartButtonFollowsManagerMode(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
let listPaints = 0;
global.$ = (id) => {
  if (id === "taskList") listPaints++;
  return {
    textContent: "", disabled: false, hidden: false,
    classList: { toggle() {} }, setAttribute() {}, appendChild() {}
  };
};
global.mk = (tag, cls) => ({ tag, className: cls || "", children: [], dataset: {},
  textContent: "", classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
  setAttribute() {}, addEventListener() {}, appendChild(c) { this.children.push(c); return c; } });
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
global.icon = (name) => ({ name });
const cardActions = () => buildTaskCard({ id: "1", status: "NEW", type: "coding", lang: "none",
  style: "restrained", project: "/a/b", createdAt: 1, updatedAt: 1, description: "desc" })
  .children.find((c) => c.className === "task-actions")
  .children.map((btn) => btn.dataset.action).filter(Boolean);

taskState.manager = { enabled: true };
assert.deepEqual(cardActions(), ["cancel", "edit", "history", "delete"]);

let before = listPaints;
paintManager({ enabled: false, busySlots: 0, maxWorkers: 2, reservations: 0, locks: [] });
assert.equal(listPaints, before + 1);
assert.deepEqual(cardActions(), ["start", "cancel", "edit", "history", "delete"]);

before = listPaints;
paintManager({ enabled: false, busySlots: 1, maxWorkers: 2, reservations: 0, locks: [] });
assert.equal(listPaints, before);

before = listPaints;
paintManager({ enabled: true, busySlots: 0, maxWorkers: 2, reservations: 0, locks: [] });
assert.equal(listPaints, before + 1);
assert.deepEqual(cardActions(), ["cancel", "edit", "history", "delete"]);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("start button follows manager mode: %v\n%s", err, out)
	}
}

// TestTasksBoardDragReorder exercises the grip handle, the drop target and the
// keyboard path of one NEW reorder against the task_reorder command.
func TestTasksBoardDragReorder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
(async () => {
global.token = "tok";
global.boardMode = false;
global.CSS = { escape: (s) => s };
global.meta = () => {};
global.$ = (id) => global.document.getElementById(id);
const calls = [];
global.mk = (tag, cls) => {
  const classes = new Set(cls ? cls.split(/\s+/) : []);
  return {
    tag, className: cls || "", children: [], dataset: {}, textContent: "", attrs: {},
    classList: {
      add(c) { classes.add(c); }, remove(c) { classes.delete(c); },
      toggle(c, on) { if (on === undefined) on = !classes.has(c); on ? classes.add(c) : classes.delete(c); },
      contains(c) { return classes.has(c); }
    },
    setAttribute(k, v) { this.attrs[k] = v; },
    addEventListener(k, fn) { this["on" + k] = fn; },
    appendChild(c) { this.children.push(c); return c; },
    querySelector(sel) {
      const want = sel.replace(/^\./, "");
      for (const ch of this.children) {
        if (ch.className && ch.className.split(/\s+/).includes(want)) return ch;
        const deep = ch.querySelector && ch.querySelector(sel);
        if (deep) return deep;
      }
      return null;
    },
    getBoundingClientRect() { return { top: 0, height: 100 }; }
  };
};
global.icon = (name) => ({ name });
global.document = {
  querySelectorAll: () => [], querySelector: () => null,
  getElementById: () => ({ textContent: "", hidden: false, appendChild() {}, querySelector: () => null })
};
global.command = (name, params) => {
  calls.push({ name, params: JSON.parse(JSON.stringify(params)) });
  const ids = params.ids;
  return Promise.resolve({ success: true, data: {
    tasks: ids.map((id, i) => Object.assign({}, taskState.byId.get(id), { queueRank: ids.length - i, updatedAt: 2 }))
  } });
};
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));

const base = { type: "coding", lang: "none", style: "restrained", project: "/p", updatedAt: 1, description: "d" };
for (const [id, createdAt, status] of [["a", 3000, "NEW"], ["b", 2000, "NEW"], ["c", 1000, "NEW"], ["d", 500, "DONE"]]) {
  taskState.byId.set(id, Object.assign({ id, createdAt, status, queueRank: 0 }, base));
}
taskState.order = ["a", "b", "c", "d"];
const cards = {};
for (const id of taskState.order) cards[id] = buildTaskCard(taskState.byId.get(id));

// A drag never starts from a control that carries the pointer cursor.
let refused = false;
cards.a.ondragstart({ preventDefault() { refused = true; }, dataTransfer: {},
  target: { closest: (sel) => (sel.includes("button") ? {} : null) } });
assert.equal(refused, true);

// Anywhere else the grab cursor shows the card is grabbed without a handle.
const handle = cards.c.querySelector(".task-drag-handle");
assert.ok(handle);
cards.c.ondragstart({ preventDefault() { throw new Error("dragstart refused"); },
  target: { closest: () => null }, dataTransfer: { setData() {} } });
assert.equal(taskState.dragId, "c");
// Stream updates during a drag wait for dragend instead of destroying the source card.
paintTaskList();
assert.equal(taskState.repaintPending, true);
cards.a.ondragover({ preventDefault() {}, clientY: 10, dataTransfer: {} });
assert.equal(cards.a.classList.contains("drop-before"), true);
cards.a.ondrop({ preventDefault() {} });
await flush();
assert.equal(calls.length, 1);
assert.equal(calls[0].name, "task_reorder");
assert.deepEqual(calls[0].params.ids, ["c", "a", "b"]);
assert.deepEqual(taskState.order, ["c", "a", "b", "d"]);
assert.equal(taskState.byId.get("c").queueRank, 3);
assert.equal(taskState.repaintPending, false);

// A second drop from another card region sends the updated order.
cards.c.ondragstart({ preventDefault() { throw new Error("dragstart refused"); },
  target: { closest: () => null }, dataTransfer: { setData() {} } });
cards.b.ondragover({ preventDefault() {}, clientY: 90, dataTransfer: {} });
assert.equal(cards.b.classList.contains("drop-after"), true);
cards.b.ondrop({ preventDefault() {} });
await flush();
assert.equal(calls.length, 2);
assert.deepEqual(calls[1].params.ids, ["a", "b", "c"]);
assert.deepEqual(taskState.order, ["a", "b", "c", "d"]);

// A status update arriving while the reorder command is in flight is not overwritten.
global.command = () => {
  taskState.byId.set("b", Object.assign({}, taskState.byId.get("b"), { status: "DONE", updatedAt: 2 }));
  return Promise.resolve({ success: true, data: { tasks: [
    Object.assign({}, taskState.byId.get("b"), { status: "NEW", updatedAt: 2 })
  ] } });
};
await runTaskReorder(["b"]);
assert.equal(taskState.byId.get("b").status, "DONE");
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("drag reorder: %v\n%s", err, out)
	}
}

// TestTasksBoardFormAdvisorAndTemplate exercises the create and edit form: the
// prompt template defaults to none, the advisor checkbox reflects the task and
// both choices reach the command payload.
func TestTasksBoardFormAdvisorAndTemplate(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
global.boardMode = false;
const calls = [];
const nodes = {
  modal: { close: noop, classList: { toggle: noop } },
  taskProjectList: { children: [], appendChild(c) { this.children.push(c); } }
};
const stub = () => new Proxy({
  children: [],
  classList: { add: noop, remove: noop, toggle: noop, contains: () => false },
  dataset: {},
  appendChild(c) { this.children.push(c); return c; }
}, { get(t, k) { return k in t ? t[k] : noop; }, set(t, k, v) { t[k] = v; return true; } });
global.$ = (id) => nodes[id] || stub();
global.icon = (name) => ({ name });
global.mk = (tag, cls) => {
  const el = {
    tag, className: cls || "", children: [], options: [], dataset: {}, textContent: "",
    classList: { add: noop, remove: noop, toggle: noop },
    setAttribute: noop, addEventListener: noop, appendChild(c) {
      this.children.push(c);
      if (tag === "select") this.options.push(c);
      return c;
    },
    focus: noop,
    remove(i) { this.options.splice(i, 1); }
  };
  return el;
};
global.document = {
  createElement: (tag) => global.mk(tag),
  createTextNode: (text) => ({ textContent: text })
};
global.openPanel = (title, build) => {
  nodes.body = global.mk("div", "modal-body");
  build(nodes.body);
};
global.command = (name, params) => {
  calls.push({ name, params });
  if (name === "get_settings") return Promise.resolve({ success: true, data: { languages: ["go"], efforts: ["low", "high"] } });
  if (name === "list_models") return Promise.resolve({ success: true, data: [{ id: "demo" }, { id: "strong" }] });
  if (name === "list_projects") return Promise.resolve({ success: true, data: { recent: [] } });
  if (name === "task_list") return Promise.resolve({ success: true, data: { tasks: [], nextCursor: "" } });
  if (name === "tasks") return Promise.resolve({ success: true, data: { enabled: true, maxWorkers: 2, busySlots: 0, reservations: 0, locks: [] } });
  return Promise.resolve({ success: true, data: { id: "new" } });
};
global.meta = noop;
global.upsertTask = noop;
global.loadTasks = noop;
global.loadManagerStatus = noop;
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));

function formControls() {
  const form = nodes.body.children[0];
  const byName = {};
  for (const child of form.children) {
    for (const node of child.children) {
      if (node.name) byName[node.name] = node;
    }
  }
  const checks = form.children.filter((c) => c.className === "task-check").map((c) => c.children[0]);
  return { form, byName, commit: checks[0], advisor: checks[1] };
}

(async () => {
  await openTaskForm();
  let f = formControls();
  assert.equal(f.byName.lang.value, "none");
  assert.equal(f.commit.checked, true);
  assert.equal(f.advisor.checked, false);
  f.byName.project.value = "/x";
  f.byName.description.value = "do";
  f.advisor.checked = true;
  f.byName.model.value = "strong";
  f.byName.reasoningEffort.value = "high";
  f.form.onsubmit({ preventDefault: noop });
  await flush();
  const created = calls.find((c) => c.name === "task_create");
  assert.ok(created, "task_create was not sent");
  assert.equal(created.params.lang, "none");
  assert.equal(created.params.advisor, true);
  assert.equal(created.params.model, "strong");
  assert.equal(created.params.reasoningEffort, "high");
  assert.deepEqual(created.params.attachments, []);

  calls.length = 0;
  await openTaskForm({ id: "1", project: "/x", description: "edit", type: "common",
    lang: "go", style: "creative", commitOnDone: false, advisor: true,
    model: "strong", reasoningEffort: "high",
    attachments: [{ id: "a1", name: "spec.txt", mime: "text/plain", size: 12, createdAt: 1 }] });
  f = formControls();
  assert.equal(f.byName.lang.value, "go");
  assert.equal(f.commit.checked, false);
  assert.equal(f.advisor.checked, true);
  f.advisor.checked = false;
  f.form.onsubmit({ preventDefault: noop });
  await flush();
  const edited = calls.find((c) => c.name === "task_edit");
  assert.ok(edited, "task_edit was not sent");
  assert.equal(edited.params.lang, "go");
  assert.equal(edited.params.advisor, false);
  assert.equal(edited.params.model, "strong");
  assert.equal(edited.params.reasoningEffort, "high");
  assert.deepEqual(edited.params.attachments, [{ id: "a1", name: "spec.txt", mime: "text/plain", size: 12, createdAt: 1 }]);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task form: %v\n%s", err, out)
	}
}

// TestTasksBoardFormFieldOrder checks that files follow the description and
// that model and reasoning effort sit at the end of the create/edit form.
func TestTasksBoardFormFieldOrder(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
global.boardMode = false;
const nodes = {
  modal: { close: noop, classList: { toggle: noop } },
  taskProjectList: { children: [], appendChild(c) { this.children.push(c); } }
};
const stub = () => new Proxy({
  children: [],
  classList: { add: noop, remove: noop, toggle: noop, contains: () => false },
  dataset: {},
  appendChild(c) { this.children.push(c); return c; }
}, { get(t, k) { return k in t ? t[k] : noop; }, set(t, k, v) { t[k] = v; return true; } });
global.$ = (id) => nodes[id] || stub();
global.icon = (name) => ({ name });
global.mk = (tag, cls) => {
  const el = {
    tag, className: cls || "", children: [], options: [], dataset: {}, textContent: "",
    classList: { add: noop, remove: noop, toggle: noop },
    setAttribute: noop, addEventListener: noop, appendChild(c) {
      this.children.push(c);
      if (tag === "select") this.options.push(c);
      return c;
    },
    focus: noop,
    remove(i) { this.options.splice(i, 1); }
  };
  return el;
};
global.document = {
  createElement: (tag) => global.mk(tag),
  createTextNode: (text) => ({ textContent: text })
};
global.openPanel = (title, build) => {
  nodes.body = global.mk("div", "modal-body");
  build(nodes.body);
};
global.command = (name, params) => {
  if (name === "get_settings") return Promise.resolve({ success: true, data: { languages: [], efforts: [] } });
  if (name === "list_models") return Promise.resolve({ success: true, data: [] });
  if (name === "list_projects") return Promise.resolve({ success: true, data: { recent: [] } });
  return Promise.resolve({ success: true, data: { id: "new" } });
};
global.meta = noop;
global.upsertTask = noop;
global.loadTasks = noop;
global.loadManagerStatus = noop;
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
(async () => {
  await openTaskForm();
  const form = nodes.body.children[0];
  const kinds = form.children.map((child) => {
    if (child.className === "task-attach-form") return "files";
    if (child.className === "task-check") return "checkbox";
    if (child.children && child.children[0] && child.children[0].name) return child.children[0].name;
    return child.className || "other";
  });
  assert.deepEqual(kinds, ["project", "description", "files", "type", "lang", "style",
    "checkbox", "checkbox", "model", "reasoningEffort", "form-error", "form-actions"]);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task form field order: %v\n%s", err, out)
	}
}

// TestTasksBoardDeleteFlow checks the delete confirmation, the task_delete
// command and the stream event that removes a card from another window.
func TestTasksBoardDeleteFlow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.boardMode = false;
const noop = () => {};
const el = (tag, cls) => ({
  tag, className: cls || "", children: [], dataset: {}, textContent: "",
  hidden: false, disabled: false,
  close: noop,
  classList: { add: noop, remove: noop, toggle: noop, contains: () => false },
  setAttribute: noop, addEventListener: noop, appendChild(c) { this.children.push(c); return c; },
  querySelector: () => null, focus: noop, replaceWith: noop
});
const nodes = { modal: el() };
global.$ = (id) => nodes[id] || el();
global.mk = (tag, cls) => el(tag, cls);
global.icon = () => ({});
global.CSS = { escape: (s) => s };
global.document = { querySelectorAll: () => [], querySelector: () => null, createElement: el };
global.openPanel = (title, build) => {
  nodes.title = title;
  nodes.body = el("div");
  build(nodes.body);
};
const calls = [];
global.command = (name, params) => {
  calls.push({ name, params });
  if (name === "task_list") return Promise.resolve({ success: true, data: { tasks: [], total: 0 } });
  if (name === "tasks") return Promise.resolve({ success: true, data: { enabled: true } });
  return Promise.resolve({ success: true, data: { deleted: true } });
};
global.meta = noop;
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));
const base = { type: "coding", lang: "none", style: "restrained", project: "/p",
  createdAt: 1, updatedAt: 1, description: "d" };
const deleteButton = (status) => {
  const card = buildTaskCard(Object.assign({}, base, { id: "a1", status }));
  const actions = card.children.find((c) => c.className === "task-actions");
  return actions.children.find((c) => c.dataset.action === "delete");
};

(async () => {
  const del = deleteButton("IN PROGRESS");
  assert.ok(del);
  del.onclick();
  assert.equal(nodes.title, "Удалить — #a1");
  let form = nodes.body.children[0];
  assert.match(form.children[0].textContent, /активный ход остановлен/);
  form.onsubmit({ preventDefault: noop });
  await flush();
  let deleted = calls.find((c) => c.name === "task_delete");
  assert.deepEqual(deleted.params, { id: "a1" });

  deleteButton("NEW").onclick();
  form = nodes.body.children[0];
  assert.match(form.children[0].textContent, /без возможности восстановления/);
  assert.doesNotMatch(form.children[0].textContent, /активный ход остановлен/);
  calls.length = 0;
  form.onsubmit({ preventDefault: noop });
  await flush();
  assert.equal(calls.filter((c) => c.name === "task_delete").length, 1);

  taskState.historyTask = "a1";
  boardApply({ type: "task_delete", data: { id: "a1", project: "/p" } });
  assert.equal(taskState.historyTask, "");
  assert.equal(calls.find((c) => c.name === "task_list").params.offset, 0);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("board delete flow: %v\n%s", err, out)
	}
}

// TestTasksBoardAttachmentsFrontend checks download links on cards and the
// base64 payload the create form sends for picked files.
func TestTasksBoardAttachmentsFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
global.token = "tok";
global.boardMode = false;
const el = (tag, cls) => ({
  tag, className: cls || "", children: [], dataset: {}, handlers: {}, textContent: "",
  hidden: false, disabled: false, close: noop,
  classList: { add: noop, remove: noop, toggle: noop },
  setAttribute: noop, addEventListener(name, fn) { (this.handlers[name] ||= []).push(fn); },
  appendChild(c) { this.children.push(c); return c; },
  querySelector: () => null, focus: noop
});
const nodes = { modal: el("dialog") };
global.$ = (id) => nodes[id] || el();
global.mk = (tag, cls) => el(tag, cls);
global.icon = () => ({});
global.FileReader = class {
  readAsDataURL(file) {
    this.result = "data:" + file.type + ";base64," + Buffer.from(file.body).toString("base64");
    this.onload();
  }
};
global.document = {
  createElement: el, querySelectorAll: () => [], querySelector: () => null,
  createTextNode: (text) => ({ textContent: text })
};
global.CSS = { escape: (s) => s };
global.openPanel = (title, build) => {
  nodes.title = title;
  nodes.body = el("div");
  build(nodes.body);
};
const calls = [];
global.command = (name, params) => {
  calls.push({ name, params });
  if (name === "get_settings") return Promise.resolve({ success: true, data: { languages: [] } });
  if (name === "list_projects") return Promise.resolve({ success: true, data: { recent: [] } });
  return Promise.resolve({ success: true, data: { id: "new" } });
};
global.meta = noop;
global.upsertTask = noop;
global.loadTasks = noop;
global.loadManagerStatus = noop;
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
const flush = () => new Promise((r) => setImmediate(r));

(async () => {
  const card = buildTaskCard({
    id: "t1", status: "NEW", type: "coding", project: "/p", description: "d",
    attachments: [{ id: "a1", name: "notes.txt", mime: "text/plain", size: 2048 }]
  });
  const links = card.children.filter((c) => c.className === "task-attachments");
  assert.equal(links.length, 1);
  const link = links[0].children[0];
  assert.equal(link.href, "/task-attachment?id=a1&token=tok");
  assert.equal(link.download, "notes.txt");

  await openTaskForm();
  const form = nodes.body.children[0];
  const section = form.children.find((c) => c.className === "task-attach-form");
  const input = section.children.find((c) => c.name === "files");
  input.files = [{ name: "spec.txt", type: "text/plain", size: 3, body: "abc" }];
  const byName = {};
  for (const child of form.children) {
    for (const node of child.children) if (node.name) byName[node.name] = node;
  }
  byName.project.value = "/x";
  byName.description.value = "do";
  form.onsubmit({ preventDefault: noop });
  await flush();
  const created = calls.find((c) => c.name === "task_create");
  assert.deepEqual(created.params.attachments, [{ name: "spec.txt", mime: "text/plain", size: 3, data_b64: "YWJj" }]);

  const openWithFiles = async (files, fireChange) => {
    calls.length = 0;
    await openTaskForm();
    const form = nodes.body.children[0];
    const section = form.children.find((c) => c.className === "task-attach-form");
    const input = section.children.find((c) => c.name === "files");
    const err = section.children.find((c) => c.className === "field-error");
    const byName = {};
    for (const child of form.children) {
      for (const node of child.children) if (node.name) byName[node.name] = node;
    }
    byName.project.value = "/x";
    byName.description.value = "do";
    input.files = files;
    if (fireChange) input.handlers.change[0]();
    form.onsubmit({ preventDefault: noop });
    await flush();
    return { err, created: calls.find((c) => c.name === "task_create") };
  };
  const item = (name, size) => ({ name, type: "application/octet-stream", size, body: "x" });
  const big = await openWithFiles([item("big.bin", 9 * 1024 * 1024), item("ok.bin", 2)], false);
  assert.match(big.err.textContent, /больше 8 MB/);
  assert.equal(big.created, undefined);
  const many = await openWithFiles(Array.from({ length: 11 }, (_, i) => item("f" + i + ".bin", 1)), true);
  assert.match(many.err.textContent, /не более 10/);
  assert.equal(many.created, undefined);
  const heavy = await openWithFiles([item("a.bin", 6 * 1024 * 1024), item("b.bin", 6 * 1024 * 1024),
    item("c.bin", 6 * 1024 * 1024)], false);
  assert.match(heavy.err.textContent, /больше 16 MB/);
  assert.equal(heavy.created, undefined);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task attachments frontend: %v\n%s", err, out)
	}
}

// TestTasksBoardProjectSuggestions checks that the project datalist offers the
// browsed directories alongside the recents, and keeps one option per path.
func TestTasksBoardProjectSuggestions(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.boardMode = false;
const list = { children: [], appendChild(c) { this.children.push(c); } };
global.$ = (id) => {
  assert.equal(id, "taskProjectList");
  return list;
};
global.document = { createElement: (tag) => ({ tag, value: "" }) };
let reply = null;
global.command = (name, params) => {
  assert.equal(name, "list_projects");
  assert.deepEqual(params, {});
  return Promise.resolve(reply);
};
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));

(async () => {
  reply = { success: true, data: {
    recent: [{ path: "/p/alpha" }, { path: "/p/beta" }],
    dirs: [{ path: "/p/alpha" }, { path: "/p/gamma" }, { path: "/p/delta" }, { path: "/p/a\"b" }]
  }};
  suggestProject("/p/task");
  suggestProject("/p/a\"b");
  await loadProjectSuggestions();
  await loadProjectSuggestions();
  assert.deepEqual(list.children.map((o) => o.value),
    ["/p/task", "/p/a\"b", "/p/alpha", "/p/beta", "/p/gamma", "/p/delta"]);
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("project suggestions: %v\n%s", err, out)
	}
}

// TestEffortSelectFollowsRunningModel checks that paintEffortSelect marks the
// running effort (from get_state or model_change) instead of the rail's
// initial get_settings value, so a task's effort shows while it runs.
func TestEffortSelectFollowsRunningModel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.projectParam = "";
const effortSelect = { value: "low" };
global.$ = (id) => id === "effortSelect" ? effortSelect : null;
vm.runInThisContext(fs.readFileSync("src/header.js", "utf8"));
vm.runInThisContext("currentEffort = 'high'; paintEffortSelect();");
assert.equal(effortSelect.value, "high");
vm.runInThisContext("currentEffort = ''; paintEffortSelect();");
assert.equal(effortSelect.value, "");
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("effort select paint: %v\n%s", err, out)
	}
}

// TestDiveIntoTaskOpensNewWindow checks that Войти opens the live session in
// a new window, choosing the review session on CODE REVIEW.
func TestDiveIntoTaskOpensNewWindow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.token = "tok";
global.boardMode = false;
const opened = [];
global.window = { open(url, target) { opened.push([url, target]); return {}; } };
global.location = { href: "" };
vm.runInThisContext(fs.readFileSync("src/tasks.js", "utf8"));
diveIntoTask({ id: "t1", project: "/p", status: "IN PROGRESS", sessionPath: "db#main", reviewSessionPath: "db#rev" });
assert.deepEqual(opened, [["/?project=%2Fp&task=t1&session=db%23main&token=tok", "_blank"]]);
assert.equal(global.location.href, "");
diveIntoTask({ id: "t1", project: "/p", status: "CODE REVIEW", sessionPath: "db#main", reviewSessionPath: "db#rev" });
assert.deepEqual(opened[1], ["/?project=%2Fp&task=t1&session=db%23rev&token=tok", "_blank"]);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("dive into task: %v\n%s", err, out)
	}
}

// TestDraftSurvivesBoardTrip checks the composer draft is kept per project
// in sessionStorage and restored on return from the board.
func TestDraftSurvivesBoardTrip(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const store = new Map();
global.sessionStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: (k) => store.delete(k),
};
const input = { value: "" };
global.$ = (id) => id === "input" ? input : { value: "" };
global.projectParam = "/p";
let projectRoot = "/p";
vm.runInThisContext(fs.readFileSync("src/input.js", "utf8"));
input.value = "half typed";
saveDraft();
assert.equal(store.get("ksh.draft:/p"), "half typed");
input.value = "";
restoreDraft();
assert.equal(input.value, "half typed");
// A different project does not inherit the draft.
projectRoot = "/other";
input.value = "";
restoreDraft();
assert.equal(input.value, "");
// Clearing the field clears the stored draft.
input.value = "x";
saveDraft();
input.value = "";
saveDraft();
assert.equal(store.has("ksh.draft:/other"), false);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("draft: %v\n%s", err, out)
	}
}
