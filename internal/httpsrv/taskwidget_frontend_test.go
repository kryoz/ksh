package httpsrv

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestTaskWidgetFrontend checks the rail info card: which task it follows, what
// it shows, the stale-response guard and the modal the one click opens.
func TestTaskWidgetFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	page, err := os.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading the page: %v", err)
	}
	text := string(page)
	widget := `id="taskWidget" class="task-widget" type="button" hidden`
	if !strings.Contains(text, widget) {
		t.Error("the page is missing the task widget button")
	}
	at := strings.Index(text, widget)
	if at < 0 {
		t.Fatal("the task widget is not in the page")
	}
	if dock := strings.Index(text, `<aside id="dock">`); dock < 0 || at < dock {
		t.Error("the task widget must live in the right dock")
	}
	if link := strings.Index(text, `id="tasksLink"`); link < 0 || at < link {
		t.Error("the task widget does not follow the tracker link")
	}
	if plan := strings.Index(text, `<div class="dock-plan">`); plan < 0 || at > plan {
		t.Error("the task widget does not lead the plan group")
	}
	if !strings.Contains(text, `-webkit-line-clamp: 2`) {
		t.Error("the task description cannot be truncated")
	}
	if !strings.Contains(text, "#dock .task-widget-head { display: flex; flex-wrap: wrap;") {
		t.Error("the task widget head cannot wrap on a narrow rail")
	}
	if !strings.Contains(text, "flex: 0 0 auto; max-width: 100%; min-width: 0; padding: 0 6px;") {
		t.Error("the status badge cannot be constrained inside the task widget")
	}
	transform := `id="taskTransform" class="icon" title="Transform the current session into a ticket" aria-label="Transform to ticket" hidden`
	if !strings.Contains(text, transform) {
		t.Error("the page is missing the quiet transform to ticket mark")
	}
	if at := strings.Index(text, transform); at < 0 ||
		at < strings.Index(text, `<div class="composer-bar">`) ||
		at < strings.Index(text, `id="skillsBtn"`) || at > strings.Index(text, `id="abort"`) {
		t.Error("the transform mark must sit among the quiet composer marks of the session stream")
	}
	if !strings.Contains(text, `$("taskTransform").prepend(icon("ticket"))`) {
		t.Error("the transform mark has no ticket icon")
	}
	if !strings.Contains(text, "ticket: \"M3 6h18v12H3z") {
		t.Error("the icon set has no ticket glyph")
	}
	if !strings.Contains(text, "#taskTransform svg { opacity: .65; }") {
		t.Error("the transform mark must stay dim until hovered")
	}
	if !strings.Contains(text, "footer button[hidden] { display: none; }") {
		t.Error("the hidden transform mark would still paint in the composer bar")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
const mkNode = () => ({
  tag: "", className: "", textContent: "", children: [], attrs: {}, dataset: {},
  hidden: true, disabled: false, value: "",
  setAttribute(name, value) { this.attrs[name] = value; },
  removeAttribute(name) { delete this.attrs[name]; },
  appendChild(child) { this.children.push(child); return child; }
});
const node = mkNode();
node.onclick = null;
Object.defineProperty(node, "textContent", {
  get() { return this._text || ""; },
  set(v) { this._text = v; if (!v) this.children = []; }
});
const transformNode = mkNode();
transformNode.onclick = null;
const modalNode = { open: false, close() { this.open = false; } };
const nodes = { taskWidget: node, taskTransform: transformNode, modal: modalNode };
const pending = { task_list: [], tasks: [], task_create: [] };
const metas = [];
let listCalls = 0;
const ctx = {
  assert,
  Date: { now: () => 1000 },
  boardMode: false,
  projectRoot: "/proj/ksh",
  sessionPath: "s1",
  panel: null,
  panelOpts: null,
  $: (id) => {
    assert.ok(nodes[id], "unexpected element: " + id);
    return nodes[id];
  },
  mk: (tag, cls) => {
    const el = mkNode();
    el.tag = tag;
    el.className = cls || "";
    el.hidden = false;
    return el;
  },
  TASK_STYLES: ["restrained", "creative"],
  TASK_STYLE_LABEL: { restrained: "constrained", creative: "creative" },
  taskTime: (ms) => "time:" + ms,
  textNode: (s) => ({ tag: "pre", textContent: s }),
  meta: (text) => metas.push(text),
  openPanel: (title, build, opts) => {
    ctx.panel = { title, children: [], appendChild(c) { this.children.push(c); return c; } };
    ctx.panelOpts = opts || {};
    modalNode.open = true;
    build(ctx.panel);
  },
  command: (name, params) => {
    if (name === "task_list") {
      assert.equal(params.project, "/proj/ksh");
      assert.equal(params.limit, 200);
      listCalls++;
    } else if (name === "tasks") {
      assert.equal(params.action, "status");
    } else if (name === "task_create") {
      assert.equal(params.project, "/proj/ksh");
      assert.equal(params.transform, true);
    } else {
      assert.fail("unexpected command: " + name);
    }
    return new Promise((resolve, reject) => pending[name].push({ resolve, reject, params }));
  },
  document: { createElement: (tag) => { const el = mkNode(); el.tag = tag; return el; } }
};
vm.createContext(ctx);
vm.runInContext(fs.readFileSync("src/taskwidget.js", "utf8"), ctx);
const run = (src) => vm.runInContext(src, ctx);
const flush = () => new Promise((r) => setImmediate(r));
const settle = async (list, status) => {
  pending.task_list.shift().resolve(list);
  pending.tasks.shift().resolve(status);
  await flush();
};
const enabled = { success: true, data: { enabled: true } };
const disabled = { success: true, data: { enabled: false } };

assert.equal(node.hidden, true);
assert.equal(transformNode.hidden, true);
assert.equal(typeof node.onclick, "function");
assert.equal(typeof transformNode.onclick, "function");

assert.equal(run('taskWidgetMatches({status:"IN PROGRESS", sessionPath:"s1"})'), true);
assert.equal(run('taskWidgetMatches({status:"CODE REVIEW", reviewSessionPath:"r1"})'), true);
assert.equal(run('taskWidgetMatches({status:"PENDING", previousStatus:"CODE REVIEW", sessionPath:"s1"})'), true);
assert.equal(run('taskWidgetMatches({status:"DONE", sessionPath:"s1"})'), false);
assert.equal(run('taskWidgetMatches({status:"NEW", sessionPath:"s1"})'), false);
assert.equal(run('taskWidgetMatches({status:"CANCELED", sessionPath:"s1"})'), false);
// The live session of the project shows its active task; an exact session match wins.
assert.equal(run('taskWidgetPick([{id:"1",status:"DONE"},{id:"2",status:"IN PROGRESS",sessionPath:"s1"}], "live")').id, "2");
assert.equal(run('taskWidgetPick([{id:"1",status:"IN PROGRESS",sessionPath:"s1"},{id:"2",status:"CODE REVIEW",sessionPath:"s2"}], "s2")').id, "2");
assert.equal(run('taskWidgetPick([{id:"1",status:"NEW"}], "live")'), null);
// The transform entry is offered only while the manager runs and no task is active.
assert.equal(run('taskTransformShown([], {success: true, data: {enabled: true}})'), true);
assert.equal(run('taskTransformShown([], {success: true, data: {enabled: false}})'), false);
assert.equal(run('taskTransformShown([{status: "IN PROGRESS"}], {success: true, data: {enabled: true}})'), false);
assert.equal(run('taskTransformShown([{status: "NEW"}], {success: true, data: {enabled: true}})'), true);
assert.equal(run('taskTransformShown([], {success: false, error: {code: "off", message: "off"}})'), false);
const task = {
  id: "42", status: "CODE REVIEW", type: "coding", project: "/proj/ksh",
  description: "long task text", lang: "go", style: "creative", commitOnDone: true,
  sessionPath: "s1", reviewSessionPath: "r1", createdAt: 1000, updatedAt: 2000
};
run("refreshTaskWidget()");
assert.equal(listCalls, 1);
// A duplicate poll for the same session is skipped while one is in flight.
run("refreshTaskWidget()");
assert.equal(listCalls, 1);

(async () => {
  await settle({ success: true, data: { tasks: [task] } }, enabled);
  assert.equal(node.hidden, false);
  assert.equal(node.dataset.status, "CODE REVIEW");
  assert.equal(node.children.length, 2);
  assert.equal(node.children[0].children[0].textContent, "#42");
  assert.equal(node.children[0].children[1].textContent, "CODE REVIEW");
  assert.equal(node.children[1].textContent, "long task text");
  assert.match(node.attrs["aria-label"], /Задача #42/);
  assert.match(node.title, /long task text/);
  // An active task hides the transform entry: the project has nothing free.
  assert.equal(transformNode.hidden, true);

  node.onclick();
  assert.equal(ctx.panel.title, "Задача #42");
  assert.equal(ctx.panel.children.length, 2);
  assert.equal(ctx.panel.children[0].children[1].textContent, "long task text");
  const facts = ctx.panel.children[1].children[1].children.map((row) => row.children.map((c) => c.textContent));
  assert.ok(facts.some(([k, v]) => k === "статус" && v === "CODE REVIEW"));
  assert.ok(facts.some(([k, v]) => k === "характер" && v === "creative"));
  assert.ok(facts.some(([k, v]) => k === "commit по завершении" && v === "да"));
  assert.ok(facts.some(([k, v]) => k === "сессия ревью" && v === "r1"));

  // The card follows the active task in the live session, not only after entering it.
  ctx.sessionPath = "live";
  run("refreshTaskWidget()");
  assert.equal(listCalls, 2);
  await settle({ success: true, data: { tasks: [task] } }, disabled);
  assert.equal(node.hidden, false);
  assert.equal(node.children[0].children[0].textContent, "#42");
  assert.equal(transformNode.hidden, true);
  // An error clears the card so no stale status stays on the rail.
  ctx.sessionPath = "r1";
  run("refreshTaskWidget()");
  assert.equal(listCalls, 3);
  await settle({ success: false, error: { code: "off", message: "off" } }, enabled);
  assert.equal(node.hidden, true);
  assert.equal(transformNode.hidden, true);

  // With the manager on and no active task the dock offers the transform, and
  // the Ok of the type dialog sends one transform request and refreshes the dock.
  ctx.sessionPath = "s2";
  run("refreshTaskWidget()");
  assert.equal(listCalls, 4);
  await settle({ success: true, data: { tasks: [] } }, enabled);
  assert.equal(node.hidden, true);
  assert.equal(transformNode.hidden, false);
  transformNode.onclick();
  assert.equal(ctx.panel.title, "Transform to ticket");
  assert.equal(ctx.panelOpts.form, true);
  const form = ctx.panel.children[0];
  assert.equal(form.className, "task-form");
  const type = form.children[0].children[0];
  assert.equal(type.value, "coding");
  assert.deepEqual(type.children.map((o) => o.value), ["coding", "common"]);
  type.value = "common";
  form.onsubmit({ preventDefault: noop });
  assert.equal(pending.task_create.length, 1);
  assert.equal(pending.task_create[0].params.type, "common");
  pending.task_create.shift().resolve({ success: true, data: { id: "55", status: "IN PROGRESS" } });
  await flush();
  assert.equal(modalNode.open, false);
  assert.match(metas.join(" "), /задача создана: #55/);
  assert.equal(listCalls, 5);
  await settle({ success: true, data: { tasks: [{ id: "55", status: "IN PROGRESS", sessionPath: "s2", description: "work" }] } }, enabled);
  assert.equal(node.hidden, false);
  assert.equal(node.children[0].children[0].textContent, "#55");
  assert.equal(transformNode.hidden, true);

  // A failed transform keeps the dialog open with the command error and lets
  // the user leave it with Cancel.
  ctx.sessionPath = "s4";
  run("refreshTaskWidget()");
  assert.equal(listCalls, 6);
  await settle({ success: true, data: { tasks: [] } }, enabled);
  transformNode.onclick();
  const failing = ctx.panel.children[0];
  failing.onsubmit({ preventDefault: noop });
  pending.task_create.shift().resolve({ success: false, error: { code: "task_create_failed", message: "the task manager is disabled" } });
  await flush();
  assert.equal(failing.children[1].hidden, false);
  assert.match(failing.children[1].textContent, /task_create_failed: the task manager is disabled/);
  assert.equal(modalNode.open, true);
  failing.children[2].children[1].onclick();
  assert.equal(modalNode.open, false);

  // A paused task shows the pause reason in the modal.
  run('paintTaskWidget({id:"7", status:"PENDING", description:"d", pendingText:"why"})');
  node.onclick();
  assert.equal(ctx.panel.children.length, 3);
  assert.equal(ctx.panel.children[2].children[1].textContent, "why");

  // A stalled poll is retried after the timeout; its late answer is ignored.
  ctx.sessionPath = "s3";
  run("paintTaskWidget(null)");
  run("paintTaskTransform(false)");
  const realNow = ctx.Date.now;
  let now = 1000;
  ctx.Date.now = () => now;
  run("refreshTaskWidget()");
  assert.equal(listCalls, 7);
  run("refreshTaskWidget()");
  assert.equal(listCalls, 7);
  now += 16000;
  run("refreshTaskWidget()");
  assert.equal(listCalls, 8);
  pending.task_list.shift().resolve({ success: true, data: { tasks: [task] } });
  pending.tasks.shift().resolve(enabled);
  await flush();
  assert.equal(node.hidden, true);
  assert.equal(transformNode.hidden, true);
  pending.task_list.shift().resolve({ success: true, data: { tasks: [{ ...task, id: "99", sessionPath: "s3" }] } });
  pending.tasks.shift().resolve(enabled);
  await flush();
  assert.equal(node.hidden, false);
  assert.equal(node.children[0].children[0].textContent, "#99");
  assert.equal(transformNode.hidden, true);
  ctx.Date.now = realNow;
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task widget logic: %v\n%s", err, out)
	}
}

// TestRefreshStateLearnsProjectRoot checks that a window opened at bare "/"
// learns the root from get_state, so the rail widget can address task_list.
func TestRefreshStateLearnsProjectRoot(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
const src = fs.readFileSync("src/header.js", "utf8");

async function boot(root) {
  const ctx = {
    noop, projectParam: root,
    sessionGen: 0,
    running: false,
    currentModel: "",
    restoreDraft: noop,
    $: () => ({}),
    command: (name) => {
      assert.equal(name, "get_state");
      return Promise.resolve({ success: true, data: { project: "ksh", project_root: "/p", session_path: "s1" } });
    },
    startSession: noop, setSpinning: noop, refreshTaskWidget: noop
  };
  vm.createContext(ctx);
  vm.runInContext("let sessionPath = '';\n" + src, ctx);
  vm.runInContext("paintFavicon = noop; showProject = noop;", ctx);
  vm.runInContext("refreshState()", ctx);
  await new Promise((r) => setImmediate(r));
  return {
    root: vm.runInContext("projectRoot", ctx),
    path: vm.runInContext("sessionPath", ctx)
  };
}

(async () => {
  const bare = await boot("");
  assert.equal(bare.root, "/p");
  assert.equal(bare.path, "s1");
  assert.equal((await boot("/keep")).root, "/keep");
})().catch((e) => { console.error(e); process.exit(1); });
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("project root from state: %v\n%s", err, out)
	}
}

// TestProjectBootWithTaskWidget executes the assembled page in project mode, so
// the widget's boot call cannot be left below a part that uses it at load time.
func TestProjectBootWithTaskWidget(t *testing.T) {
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
  appendChild(c) { this.children.push(c); return c; },
  get firstChild() { return null; }
}, { get(t, k) { return k in t ? t[k] : noop; }, set(t, k, v) { t[k] = v; return true; } });
global.location = { search: "?token=tok&project=/p" };
global.setInterval = noop;
global.fetch = () => new Promise(() => {});
global.EventSource = class { close() {} };
global.getComputedStyle = () => ({ getPropertyValue: () => "" });
global.window = {
  addEventListener: noop,
  matchMedia: () => ({ matches: false, addEventListener: noop }),
  localStorage: { getItem: () => null, setItem: noop },
  sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop }
};
global.document = {
  documentElement: el(), body: el(), hidden: false,
  addEventListener: noop, createElement: el, createElementNS: el,
  querySelector: el, querySelectorAll: () => [],
  getElementById: () => el()
};
const page = fs.readFileSync("index.html", "utf8");
const script = page.split("<script>\n")[2].split("\n</script>")[0];
vm.runInThisContext(script);
assert.equal(typeof initTaskWidget, "function");
assert.equal(typeof refreshTaskWidget, "function");
`
	cmd := exec.Command(node)
	cmd.Dir = filepath.Join("static")
	cmd.Stdin = strings.NewReader(logic)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("project boot order: %v\n%s", err, out)
	}
}
