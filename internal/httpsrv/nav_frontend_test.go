package httpsrv

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestBackspaceNavGuard checks that a Backspace outside a text field cannot
// trigger browser back-navigation and returns focus to the draft instead.
func TestBackspaceNavGuard(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
global.boardMode = true;
let focused = 0;
const nodes = {
  input: { focus() { focused++; } },
  modal: { open: false },
  tasksLink: {}
};
global.$ = (id) => nodes[id];
global.projectRoot = "";
global.boardURL = () => "/?view=tasks";
global.window = { addEventListener: () => {} };
let keydown = null;
global.document = {
  addEventListener: (type, fn) => { if (type === "keydown") keydown = fn; },
  hidden: false
};
vm.runInThisContext(fs.readFileSync("src/events.js", "utf8"));
assert.ok(keydown, "the Backspace guard must be registered");
global.boardMode = false;

function press(target, extra) {
  const ev = Object.assign({ key: "Backspace", target, defaultPrevented: false,
    preventDefault() { this.defaultPrevented = true; } }, extra || {});
  keydown(ev);
  return ev.defaultPrevented;
}

assert.equal(press({ tagName: "BODY" }), true, "a body keypress must not navigate back");
assert.equal(focused, 1, "the draft must take focus back");
assert.equal(press({ tagName: "BUTTON" }), true);
assert.equal(focused, 2, "a button focus must return to the draft");
assert.equal(press({ tagName: "SELECT" }), true);
assert.equal(focused, 3, "a select focus must return to the draft");
assert.equal(press({ tagName: "INPUT", type: "checkbox" }), true);
assert.equal(focused, 4, "a checkbox focus must return to the draft");

assert.equal(press({ tagName: "TEXTAREA" }), false, "the draft must keep Backspace");
assert.equal(press({ tagName: "INPUT", type: "search" }), false, "a search field must keep Backspace");
assert.equal(press({ tagName: "DIV", isContentEditable: true }), false, "an editable field must keep Backspace");
assert.equal(focused, 4, "editable fields must not steal focus");

assert.equal(press({ tagName: "BODY" }, { altKey: true }), false, "modified shortcuts must pass through");
assert.equal(press({ tagName: "BODY" }, { key: "Delete" }), false, "other keys must pass through");

nodes.modal.open = true;
assert.equal(press({ tagName: "BUTTON" }), true, "a modal must not lose its focus to the draft");
assert.equal(focused, 4);
nodes.modal.open = false;

global.boardMode = true;
assert.equal(press({ tagName: "BODY" }), true, "the board must also block back-navigation");
assert.equal(focused, 4, "the board must not focus the hidden draft");
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("backspace navigation guard: %v\n%s", err, out)
	}
}
