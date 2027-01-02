package httpsrv_test

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kryoz/ksh/internal/httpsrv"
)

// TestPageShipsCodeCopy guards the click-to-copy surface of fenced code: both
// the markdown renderer and the plain renderer build it, and every shape of
// fence gets a copy mark instead of a bare pre.
func TestPageShipsCodeCopy(t *testing.T) {
	t.Parallel()

	server, _ := newServer(t, httpsrv.Options{Token: testToken})
	page := page(t, server.URL)

	wants := []string{
		"function mdCodeBlock(",
		"copyText(code, copy)",
		"if (ev.target && ev.target.closest && ev.target.closest(\"button\")) return;",
		"target.appendChild(mdCodeBlock(part.replace(/^[a-z]*\\n/, \"\").replace(/\\n$/, \"\"), \"\"));",
		"return { node: mdCodeBlock(code, open[2]), used: used };",
		".body .code-head {",
		".body .code .copy.ok {",
		".body .code pre { margin: 0; border: none; border-radius: 0; cursor: pointer; }",
	}
	for _, want := range wants {
		if !strings.Contains(page, want) {
			t.Fatalf("the page is missing %q", want)
		}
	}
}

// TestMarkdownCodeCopyFrontend runs the assembled page in a DOM stub, so the
// click path is checked against the real copyText and confirmCopy helpers.
func TestMarkdownCodeCopyFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}

	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const noop = () => {};
const copied = [];
const nodes = new Map();
let selection = "";

function matches(node, sel) {
  const parts = sel.split(".");
  const tag = parts.shift();
  if (tag && String(node.tagName || "").toLowerCase() !== tag.toLowerCase()) return false;
  return parts.every((c) => String(node.className || "").split(" ").includes(c));
}
function el(tag) {
  const node = {
    tagName: String(tag || "div").toUpperCase(),
    children: [],
    parent: null,
    attrs: {},
    dataset: {},
    className: "",
    textContent: "",
    title: "",
    onclick: null,
    style: new Proxy({}, { get: () => noop }),
    classList: {
      add: (c) => { node.className = (node.className + " " + c).trim(); },
      remove: (c) => { node.className = node.className.split(" ").filter((x) => x !== c).join(" "); },
      toggle: noop,
      contains: (c) => String(node.className || "").split(" ").includes(c)
    },
    appendChild(c) { this.children.push(c); c.parent = this; return c; },
    removeChild(c) { this.children = this.children.filter((x) => x !== c); return c; },
    get childNodes() { return this.children; },
    setAttribute(k, v) { this.attrs[k] = String(v); if (k === "class") this.className = String(v); },
    getAttribute(k) { return this.attrs[k] || null; },
    querySelector(sel) {
      for (const child of this.children) {
        if (matches(child, sel)) return child;
        const found = child.querySelector(sel);
        if (found) return found;
      }
      return null;
    },
    querySelectorAll(sel) {
      const out = [];
      if (matches(this, sel)) out.push(this);
      for (const child of this.children) out.push(...child.querySelectorAll(sel));
      return out;
    },
    closest(sel) {
      for (let cur = this; cur; cur = cur.parent) if (matches(cur, sel)) return cur;
      return null;
    },
    contains(other) {
      for (let cur = other; cur; cur = cur.parent) if (cur === this) return true;
      return false;
    },
    get firstChild() { return this.children[0] || null; }
  };
  return new Proxy(node, { get(t, k) { return k in t ? t[k] : noop; }, set(t, k, v) { t[k] = v; return true; } });
}
function click(node, ev) {
  const e = Object.assign({ button: 0, target: node }, ev || {});
  for (let cur = node; cur; cur = cur.parent) if (cur.onclick) cur.onclick(e);
}
global.location = { search: "?token=tok" };
global.setInterval = noop;
global.setTimeout = () => 1;
global.clearTimeout = noop;
global.requestAnimationFrame = () => 1;
global.fetch = () => new Promise(() => {});
global.EventSource = class { close() {} };
global.getComputedStyle = () => ({ getPropertyValue: () => "" });
global.getSelection = () => ({ toString: () => selection });
Object.defineProperty(global.navigator, "clipboard", { configurable: true, value: { writeText: (text) => { copied.push(text); return Promise.resolve(); } } });
global.window = {
  addEventListener: noop,
  matchMedia: () => ({ matches: false, addEventListener: noop }),
  confirm: () => true,
  localStorage: { getItem: () => null, setItem: noop },
  sessionStorage: { getItem: () => null, setItem: noop, removeItem: noop }
};
global.document = {
  documentElement: el(), body: el(), hidden: false,
  addEventListener: noop, createElement: el, createElementNS: (ns, tag) => el(tag),
  createTextNode(t) { const n = el("#text"); n.textContent = String(t); return n; },
  querySelector: el, querySelectorAll: () => [],
  getElementById(id) {
    if (!nodes.has(id)) nodes.set(id, el());
    return nodes.get(id);
  }
};
const page = fs.readFileSync("index.html", "utf8");
const script = page.split("<script>\n")[2].split("\n</script>")[0];
vm.runInThisContext(script);

(async () => {
  const fence = String.fromCharCode(96).repeat(3);
  const root = el("div");
  mdRender(root, "intro\n\n" + fence + "go\nfmt.Println(1)\n" + fence + "\n\n"
    + fence + "\nplain line\n" + fence + "\n\n" + fence + "sh\necho hi");
  const blocks = root.children.filter((c) => c.className === "code");
  assert.equal(blocks.length, 3);
  for (const block of blocks) {
    assert.equal(block.querySelector("pre").textContent.length > 0, true);
    assert.ok(block.querySelector("button.copy"));
    assert.equal(block.querySelector(".code-head").children.length > 0, true);
  }
  assert.equal(blocks[0].querySelector(".lang").textContent, "go");
  assert.equal(blocks[1].querySelector(".lang"), null);
  assert.equal(blocks[2].querySelector(".lang").textContent, "sh");
  assert.equal(blocks[0].querySelector("pre").textContent, "fmt.Println(1)");
  assert.equal(blocks[1].querySelector("pre").textContent, "plain line");
  assert.equal(blocks[2].querySelector("pre").textContent, "echo hi");

  // A click on the code body copies the fragment and confirms on the mark.
  click(blocks[0].querySelector("pre"));
  await Promise.resolve();
  assert.deepEqual(copied, ["fmt.Println(1)"]);
  const mark = blocks[0].querySelector("button.copy");
  assert.equal(mark.classList.contains("ok"), true);
  assert.equal(mark.querySelector("path").getAttribute("d"), ICONS.check);

  // The copy button itself copies once, even for a fence without a language.
  click(blocks[1].querySelector("button.copy"));
  await Promise.resolve();
  assert.deepEqual(copied, ["fmt.Println(1)", "plain line"]);

  // A selected slice and a non-primary button leave the clipboard alone.
  selection = "plain";
  click(blocks[1].querySelector("pre"));
  await Promise.resolve();
  assert.equal(copied.length, 2);
  selection = "";
  click(blocks[2].querySelector("pre"), { button: 2 });
  await Promise.resolve();
  assert.equal(copied.length, 2);

  // An unclosed fence copies what arrived so far.
  click(blocks[2].querySelector("pre"));
  await Promise.resolve();
  assert.equal(copied[2], "echo hi");

  // Plain-text blocks (prompts and notes) use the same copy surface.
  const plain = el("div");
  render(plain, fence + "js\nlet x = 1;\n" + fence);
  const rendered = plain.children.filter((c) => c.className === "code");
  assert.equal(rendered.length, 1);
  assert.ok(rendered[0].querySelector("button.copy"));
  click(rendered[0].querySelector("pre"));
  await Promise.resolve();
  assert.equal(copied[3], "let x = 1;");
})();
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("code copy frontend: %v\n%s", err, out)
	}
}
