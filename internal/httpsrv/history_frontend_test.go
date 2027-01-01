package httpsrv

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// TestHistoryPagingFrontend pins the open load: a history up to
// INITIAL_WINDOW loads whole, so its first user request is on screen; a
// longer history loads its tail in HISTORY_WINDOW chunks. A failed tail ask
// retries once instead of falling back to the head, which would lose the line.
func TestHistoryPagingFrontend(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not on PATH")
	}
	logic := `
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const src = fs.readFileSync("src/state.js", "utf8") + "\n" + fs.readFileSync("src/history.js", "utf8");
const harness = [
  "const realMeta = meta; global.meta = () => {};",
  "const replayed = [];",
  "global.replay = (messages, offset) => { replayed.push({ count: messages.length, offset: offset || 0 }); };",
  "function pageFor(offset, total, limit) { const count = Math.min(limit, total - offset); return { success: true, data: { total: total, offset: offset, messages: Array.from({ length: Math.max(0, count) }) } }; }",
  "async function run(total, tailFailures, rejectFirst) { replayed.length = 0; let tailAttempts = 0; global.command = (type, params) => { if (params.offset === 0) return Promise.resolve(pageFor(0, total, params.limit)); tailAttempts++; if (rejectFirst && tailAttempts === 1) return Promise.reject(new Error('network down')); if (tailAttempts <= tailFailures) return Promise.resolve({ success: false, error: { code: 'x', message: 'boom' } }); return Promise.resolve(pageFor(params.offset, total, params.limit)); }; await loadHistoryPage(); return { replayed: replayed.slice(), tailAttempts: tailAttempts }; }",
  "const initialPromise = (async () => { assert.equal(HISTORY_WINDOW, 50, 'page chunk stays small'); assert.equal(INITIAL_WINDOW, 200, 'histories up to 200 load whole, first request included'); assert.equal(MAX_LOAD_ALL_PAGES, 10, 'load all earlier is capped at 500 messages per press'); let r = await run(171, 0); assert.equal(r.replayed.length, 1); assert.equal(r.replayed[0].offset, 0, 'a 171-message session loads whole, first user request on screen'); assert.equal(r.replayed[0].count, 171); assert.equal(r.tailAttempts, 0); r = await run(30, 0); assert.equal(r.replayed.length, 1); assert.equal(r.replayed[0].offset, 0); assert.equal(r.tailAttempts, 0); r = await run(250, 1); assert.equal(r.tailAttempts, 2, 'a failed tail ask retries once'); assert.equal(r.replayed[0].offset, 200, 'tail of a 250-message session starts at 250-50'); assert.equal(r.replayed[0].count, 50); r = await run(250, 2); assert.equal(r.tailAttempts, 2, 'two failures give up on the tail'); assert.equal(r.replayed[0].offset, 0, 'after two failures the head is shown'); r = await run(250, 0, true); assert.equal(r.tailAttempts, 2, 'a rejected tail ask retries once'); assert.equal(r.replayed[0].offset, 200); assert.equal(typeof loadAllEarlier, 'function', 'load all earlier reaches the first message in one press'); })();",
  "const loadAllPromise = (async () => { await initialPromise; const fakeBox = { scrollHeight: 1000, scrollTop: 999, insertBefore: () => {} }; global.transcript = () => fakeBox; global.breakStrip = () => {}; global.drawMessages = () => {}; global.showMore = () => {}; global.document = { createElement: () => ({}) }; let calls = 0; global.command = (type, params) => { calls++; return Promise.resolve(pageFor(params.offset, 1000, params.limit)); }; historyTop = 250; loadingMore = false; await loadAllEarlier(); assert.equal(calls, 5, 'a 250-message top walks up in five 50-message pages'); assert.equal(historyTop, 0); assert.equal(fakeBox.scrollTop, 0, 'load all lands on the first message'); assert.equal(loadingMore, false); calls = 0; historyTop = 1000; await loadAllEarlier(); assert.equal(calls, MAX_LOAD_ALL_PAGES, 'one press stops at the page cap'); assert.equal(historyTop, 1000 - MAX_LOAD_ALL_PAGES * HISTORY_WINDOW); assert.equal(loadingMore, false); global.command = () => Promise.resolve({ success: false, error: { code: 'x', message: 'boom' } }); historyTop = 200; loadingMore = false; await loadAllEarlier(); assert.equal(historyTop, 200, 'a failed ask keeps the window'); assert.equal(loadingMore, false); })();",
  "(async () => { await loadAllPromise; global.boardMode = false; const makeNode = () => { const n = { className: '', textContent: '' }; n.classList = { contains: (c) => n.className.split(' ').includes(c) }; return n; }; global.document = { createElement: makeNode }; const box = { childNodes: [], scrollHeight: 1000, scrollTop: 999, clientHeight: 100, appendChild(n) { this.childNodes.push(n); }, removeChild(n) { const i = this.childNodes.indexOf(n); if (i >= 0) this.childNodes.splice(i, 1); } }; global.transcript = () => box; global.breakStrip = () => {}; const more = makeNode(); more.className = 'block meta'; moreRow = more; box.childNodes.push(more); for (let i = 0; i < 50; i++) { const m = makeNode(); m.className = 'block user'; box.childNodes.push(m); } for (let i = 0; i < 40; i++) { const m = makeNode(); m.className = 'block meta'; box.childNodes.push(m); } realMeta('note'); assert.ok(box.childNodes.includes(more), 'meta trim keeps the load-more line'); assert.equal(box.childNodes.filter((n) => n.className === 'block user').length, 50, 'meta trim keeps the history blocks'); assert.equal(box.childNodes.filter((n) => n.classList.contains('meta')).length, 40, 'meta trim bounds only the notes'); })();",
].join("\n");
vm.runInThisContext(src + harness);
`
	cmd := exec.Command(node, "-e", logic)
	cmd.Dir = filepath.Join("static")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("history paging frontend: %v\n%s", err, out)
	}
}
