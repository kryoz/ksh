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
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const node = {
  hidden: true, dataset: {}, title: "", attrs: {}, children: [],
  get textContent() { return this._text || ""; },
  set textContent(v) { this._text = v; if (!v) this.children = []; },
  onclick: null,
  setAttribute(name, value) { this.attrs[name] = value; },
  removeAttribute(name) { delete this.attrs[name]; },
  appendChild(child) { this.children.push(child); return child; }
};
const deferred = [];
let listCalls = 0;
const ctx = {
  assert,
  Date: { now: () => 1000 },
  boardMode: false,
  projectRoot: "/proj/ksh",
  sessionPath: "s1",
  panel: null,
  $: (id) => {
    assert.equal(id, "taskWidget");
    return node;
  },
  mk: (tag, cls) => ({
    tag, className: cls || "", textContent: "", children: [],
    appendChild(child) { this.children.push(child); return child; }
  }),
  TASK_STYLES: ["restrained", "creative"],
  TASK_STYLE_LABEL: { restrained: "constrained", creative: "creative" },
  taskTime: (ms) => "time:" + ms,
  textNode: (s) => ({ tag: "pre", textContent: s }),
  openPanel: (title, build) => {
    ctx.panel = { title, children: [], appendChild(c) { this.children.push(c); return c; } };
    build(ctx.panel);
  },
  command: (name, params) => {
    assert.equal(name, "task_list");
    assert.equal(params.project, "/proj/ksh");
    assert.equal(params.limit, 200);
    listCalls++;
    return new Promise((resolve, reject) => deferred.push({ resolve, reject }));
  },
  document: { createElement: (tag) => ({ tag, textContent: "", children: [], appendChild(c) { this.children.push(c); return c; } }) }
};
vm.createContext(ctx);
vm.runInContext(fs.readFileSync("src/taskwidget.js", "utf8"), ctx);
const run = (src) => vm.runInContext(src, ctx);
const flush = () => new Promise((r) => setImmediate(r));

assert.equal(node.hidden, true);
assert.equal(typeof node.onclick, "function");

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
deferred[0].resolve({ success: true, data: { tasks: [task] } });

(async () => {
  await flush();
  assert.equal(node.hidden, false);
  assert.equal(node.dataset.status, "CODE REVIEW");
  assert.equal(node.children.length, 2);
  assert.equal(node.children[0].children[0].textContent, "#42");
  assert.equal(node.children[0].children[1].textContent, "CODE REVIEW");
  assert.equal(node.children[1].textContent, "long task text");
  assert.match(node.attrs["aria-label"], /Задача #42/);
  assert.match(node.title, /long task text/);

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
  deferred[1].resolve({ success: true, data: { tasks: [task] } });
  await flush();
  assert.equal(node.hidden, false);
  assert.equal(node.children[0].children[0].textContent, "#42");
  // An error clears the card so no stale status stays on the rail.
  ctx.sessionPath = "r1";
  run("refreshTaskWidget()");
  deferred[2].resolve({ success: false, error: { code: "off", message: "off" } });
  await flush();
  assert.equal(node.hidden, true);

  // A paused task shows the pause reason in the modal.
  run('paintTaskWidget({id:"7", status:"PENDING", description:"d", pendingText:"why"})');
  node.onclick();
  assert.equal(ctx.panel.children.length, 3);
  assert.equal(ctx.panel.children[2].children[1].textContent, "why");

  // A stalled poll is retried after the timeout; its late answer is ignored.
  ctx.sessionPath = "s3";
  run("paintTaskWidget(null)");
  const realNow = ctx.Date.now;
  let now = 1000;
  ctx.Date.now = () => now;
  run("refreshTaskWidget()");
  assert.equal(listCalls, 4);
  run("refreshTaskWidget()");
  assert.equal(listCalls, 4);
  now += 16000;
  run("refreshTaskWidget()");
  assert.equal(listCalls, 5);
  deferred[3].resolve({ success: true, data: { tasks: [task] } });
  await flush();
  assert.equal(node.hidden, true);
  deferred[4].resolve({ success: true, data: { tasks: [{ ...task, id: "99", sessionPath: "s3" }] } });
  await flush();
  assert.equal(node.hidden, false);
  assert.equal(node.children[0].children[0].textContent, "#99");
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
