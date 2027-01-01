// forming is the set of calls the model is writing: a chip opens on the first
// fragment of arguments and breathes until the call starts. A chip is keyed by the
// call id, and by the tool name while the id has not arrived, so the fragments of
// one call grow one chip and never two.
const forming = new Map();
const growPending = new Map();
let growFrame = 0;

// growTool opens the chip of a call the model is writing, or grows the open one.
// The face is drawn at once on the first fragment, then redrawn once per frame:
// fragments arrive faster than a reader can use them, and a browser stops calling
// the frame clock in a hidden tab, so the first fragment must not wait for it.
function growTool(data) {
  const key = formingKey(data.id, data.name);
  let made = forming.get(key);
  if (!made && data.name) {
    // The id of a streamed call can arrive after its first fragment. The chip
    // opened under the tool name is that same call, so it moves under the id.
    const nameKey = formingKey("", data.name);
    made = forming.get(nameKey);
    if (made) forming.delete(nameKey);
  }

  const fresh = !made;
  if (fresh) {
    closeStream();
    made = toolChip(data.id, data.name, data.args || "");
    made.form(data.name, data.args || "", data.bytes);
  }
  forming.set(key, made);
  if (fresh) return;

  growPending.set(made, { name: data.name, args: data.args || "", bytes: data.bytes });
  if (!growFrame) growFrame = requestAnimationFrame(flushGrow);
}

function flushGrow() {
  growFrame = 0;
  // The batch leaves the registry before it is drawn: a chip that throws on a bad
  // payload must not poison every frame after it.
  const batch = new Map(growPending);
  growPending.clear();
  batch.forEach((state, made) => made.form(state.name, state.args, state.bytes));
}

// takeForming hands the chip of a forming call to the run that settled it, and
// stops the breathing.
function takeForming(id, name) {
  const key = forming.has(formingKey(id, name)) ? formingKey(id, name) : formingKey("", name);
  const made = forming.get(key);
  if (!made) return null;
  forming.delete(key);
  growPending.delete(made);
  return made;
}

// sealForming ends every chip that is still forming: the model has stopped
// writing, so a call whose arguments never settled was cut short, not run. A
// lost tool_start must not leave a chip breathing for the rest of the run.
function sealForming() {
  forming.forEach((made) => made.cancel());
  dropForming();
}

// sealRunning ends the calls that started and never answered: the run is over, so
// a chip that is still running was cut short, not left running.
function sealRunning() {
  cards.forEach((made) => made.cancel());
  cards.clear();
}

// A call that runs long breathes: one ticker watches the open chips, so a slow
// bash command reads as work in progress. Child chips breathe on the same clock;
// the bound is patience, not a timeout.
const slowRunMs = 5000;

function tickSlow() {
  const now = Date.now();
  cards.forEach((made) => made.slow(made.runningSince() > 0 && now - made.runningSince() >= slowRunMs));
  transcript().querySelectorAll(".sub").forEach((box) => {
    if (!box.running) return;
    box.running.forEach((made) => made.slow(now - made.runningSince() >= slowRunMs));
  });
}

// dropForming forgets the forming chips of a transcript that is being replaced.
function dropForming() {
  forming.clear();
  growPending.clear();
}

function formingKey(id, name) {
  return id ? "i:" + id : "n:" + (name || "");
}
