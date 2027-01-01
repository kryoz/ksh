package httpsrv

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestSessionChangeFrontend checks that a server-side session rotation replaces
// the transcript before the new turn's deltas land, and that a failed reload
// does not stop the event stream.
func TestSessionChangeFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.boardMode = true;
global.token = "tok";
global.projectRoot = "/p";
global.$ = () => ({ textContent: "" });
global.meta = () => {};
global.refreshState = () => {};
global.pending = { text: "", thinking: "", order: "" };
global.schedule = () => {};
global.frame = 0;
global.window = { addEventListener: () => {} };
global.document = { addEventListener: () => {}, hidden: false };
global.boardURL = () => "/?view=tasks";
global.sessionPath = "db#old";
let release = null;
let failNext = false;
const switches = [];
global.startSession = (note, path) => {
  switches.push({ note, path });
  sessionPath = path;
  if (failNext) {
    failNext = false;
    historyReady = Promise.reject(new Error("network down")).catch((err) => {
      meta("loading the history failed: " + err.message, "error");
    });
    return historyReady;
  }
  historyReady = new Promise((resolve) => { release = resolve; });
  return historyReady;
};
let fakeSource = null;
const streams = [];
global.EventSource = class { constructor() { fakeSource = this; streams.push(this); } close() {} };
vm.runInThisContext(fs.readFileSync("src/events.js", "utf8"));
global.boardMode = false;
listen();
const send = (type, data) => fakeSource.onmessage({ data: JSON.stringify({ type, data }) });
const tick = () => new Promise((r) => setImmediate(r));

(async () => {
send("session_change", { session_path: "db#new" });
send("text_delta", { text: "review answer" });
await tick();
assert.equal(switches.length, 1);
assert.equal(switches[0].path, "db#new");
assert.equal(pending.text, "", "deltas must wait for the history replay");
send("session_change", { session_path: "db#new" });
await tick();
assert.equal(switches.length, 1, "the same session must not reload twice");

release();
await tick();
assert.equal(pending.text, "review answer");

pending.text = "";
failNext = true;
send("session_change", { session_path: "db#again" });
send("text_delta", { text: "after failure" });
await tick();
assert.equal(switches.length, 2);
assert.equal(pending.text, "after failure", "a failed history reload must not stall the stream");

pending.text = "";
let settleRelease = null;
global.atBottom = () => true;
global.refreshChangedBadge = () => {};
global.sealForming = () => {};
global.closeStream = () => {};
global.loadHistory = () => {
  const pendingHistory = new Promise((resolve) => { settleRelease = resolve; });
  historyReady = pendingHistory;
  return pendingHistory;
};
send("agent_settled", {});
send("text_delta", { text: "after settle" });
await tick();
assert.equal(pending.text, "", "the stream must wait for the settled turn's history replay");
settleRelease();
await tick();
assert.equal(pending.text, "after settle");

pending.text = "";
global.loadHistory = () => {
  historyReady = Promise.reject(new Error("offline")).catch((err) => {
    meta("loading the history failed: " + err.message, "error");
  });
  return historyReady;
};
send("agent_settled", {});
send("text_delta", { text: "after failed settle" });
await tick();
assert.equal(pending.text, "after failed settle", "a failed history reload must settle the stream gate");

pending.text = "";
global.startSession = (note, path) => {
  switches.push({ note, path });
  return new Promise(() => {});
};
send("session_change", { session_path: "db#stale" });
listen();
await tick();
assert.equal(switches.length, 2, "a queued event from a closed stream must not switch the session");
send("text_delta", { text: "fresh project" });
await tick();
assert.equal(pending.text, "fresh project");
})();
`

	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("session change frontend: %v\n%s", err, out)
	}
}

// TestAdvisorWaitingFrontend checks that the advisor wait line appears in the
// transcript while a settled task turn is held for the review and hides after.
func TestAdvisorWaitingFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const box = { children: [], lastChild: null,
  appendChild(c) { this.children.push(c); this.lastChild = c; } };
let created = null;
global.projectParam = "";
global.document = { createElement(tag) {
  created = { tag, className: "", hidden: true, textContent: "", setAttribute() {} };
  return created;
} };
global.transcript = () => box;
global.atBottom = () => true;
global.scrollDown = () => {};
global.setInterval = () => 1;
global.clearInterval = () => {};
global.getComputedStyle = () => ({ getPropertyValue: () => "" });
global.$ = () => ({ textContent: "", className: "", hidden: false });
vm.runInThisContext(fs.readFileSync("src/header.js", "utf8"));
assert.equal(typeof setAdvisorWaiting, "function");
setAdvisorWaiting(true);
assert.equal(created.className, "advisor-wait");
assert.equal(created.hidden, false);
assert.match(created.textContent, /advisor: waiting for review/);
assert.equal(box.lastChild, created);
setAdvisorWaiting(false);
assert.equal(created.hidden, true);
setAdvisorWaiting(true);
assert.equal(box.children.length, 1, "the wait line is reused, not rebuilt");
// A history replay clears the transcript, detaching the line: the state
// survives, so restoreAdvisorWaiting puts the same line back at the tail.
box.children = []; box.lastChild = null;
assert.equal(typeof restoreAdvisorWaiting, "function");
restoreAdvisorWaiting();
assert.equal(box.lastChild, created);
assert.equal(created.hidden, false);
setAdvisorWaiting(false);
box.children = []; box.lastChild = null;
restoreAdvisorWaiting();
assert.equal(box.lastChild, null, "no wait line is restored once the wait ended");
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("advisor waiting frontend: %v\n%s", err, out)
	}
}
