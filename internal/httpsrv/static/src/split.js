// SPLIT is the set of draggable rails. Each names the property it writes, the
// key that keeps its size, and the bounds of the drag: the left rail leaves the
// transcript and the todo rail a column to read, the todo rail leaves the
// transcript a column to read, the input box leaves the transcript on screen.
// sign is the direction the rail grows: the left rail grows to the right, the
// others grow away from the pane they push, so their drag delta is inverted.
const SPLIT = {
  rail: {
    prop: "--rail", key: "ksh.rail-width", def: 240, min: 180, axis: "x", sign: 1,
    max: () => Math.max(180, window.innerWidth - 620),
  },
  dock: {
    prop: "--dock", key: "ksh.dock", def: 260, min: 240, axis: "x", sign: -1,
    max: () => Math.max(240, window.innerWidth - 380),
  },
  foot: {
    prop: "--input-h", key: "ksh.input", def: 65, min: 44, axis: "y", sign: -1,
    max: () => Math.max(44, Math.round(window.innerHeight * 0.7)),
  },
};

// sizes is the live size of every rail, kept in step with the property it writes.
const sizes = {};

// keep and read carry a rail size across reloads: a browser that refuses
// localStorage gets the default rails and no error on the screen.
function keep(key, value) {
  try {
    localStorage.setItem(key, value);
  } catch (e) { /* nothing to keep the size in */ }
}

function read(key) {
  try {
    return localStorage.getItem(key);
  } catch (e) {
    return null;
  }
}

function clampSize(name, px) {
  const cfg = SPLIT[name];
  return Math.round(Math.min(cfg.max(), Math.max(cfg.min, px)));
}

function setSize(name, px) {
  const cfg = SPLIT[name];
  const size = clampSize(name, px);
  sizes[name] = size;
  document.documentElement.style.setProperty(cfg.prop, size + "px");
  keep(cfg.key, String(size));
  return size;
}

function storedSize(name) {
  const raw = Number(read(SPLIT[name].key));
  return setSize(name, Number.isFinite(raw) && raw > 0 ? raw : SPLIT[name].def);
}

// splitter wires one rail: the pointer drags it, the arrows nudge it, a
// double-click gives the default back. The sign of the rail carries the
// direction it grows, so the drag and the arrows read the same way.
function splitter(id, name) {
  const el = $(id);
  const cfg = SPLIT[name];
  const dir = cfg.axis === "x"
    ? (cfg.sign > 0 ? { ArrowRight: 1, ArrowLeft: -1 } : { ArrowLeft: 1, ArrowRight: -1 })
    : (cfg.sign > 0 ? { ArrowDown: 1, ArrowUp: -1 } : { ArrowUp: 1, ArrowDown: -1 });
  let grab = 0;
  let base = 0;

  const at = (e) => (cfg.axis === "x" ? e.clientX : e.clientY);
  const held = () => el.classList.contains("drag");

  el.addEventListener("pointerdown", (e) => {
    e.preventDefault();
    el.setPointerCapture(e.pointerId);
    el.classList.add("drag");
    document.body.classList.add("resizing", cfg.axis === "x" ? "v" : "h");
    grab = at(e);
    base = sizes[name];
  });
  el.addEventListener("pointermove", (e) => {
    if (!held()) return;
    el.setAttribute("aria-valuenow", setSize(name, base + cfg.sign * (at(e) - grab)));
  });
  const release = (e) => {
    if (!held()) return;
    el.classList.remove("drag");
    document.body.classList.remove("resizing", "v", "h");
    el.releasePointerCapture(e.pointerId);
  };
  el.addEventListener("pointerup", release);
  el.addEventListener("pointercancel", release);
  el.addEventListener("dblclick", () => setSize(name, cfg.def));
  el.addEventListener("keydown", (e) => {
    if (e.key === "Home") {
      e.preventDefault();
      setSize(name, cfg.def);
    } else if (e.key in dir) {
      e.preventDefault();
      setSize(name, sizes[name] + dir[e.key] * (e.shiftKey ? 64 : 12));
      el.setAttribute("aria-valuenow", sizes[name]);
    }
  });

  el.setAttribute("aria-valuemin", cfg.min);
  el.setAttribute("aria-valuemax", cfg.max());
  el.setAttribute("aria-valuenow", storedSize(name));
}

// syncScrollbarGutter measures the total gutter reserved by the transcript
// and hands it to the footer as --sbw, so the composer stays centered on the
// same axis as the transcript blocks. The gutter is reserved by
// scrollbar-gutter: stable both-edges whether or not a scrollbar is showing,
// so the difference is twice the scrollbar width of this browser, zero on an
// overlay scrollbar, and never a hardcoded guess.
function syncScrollbarGutter() {
  const el = transcript();
  const width = el.offsetWidth - el.clientWidth;
  if (width >= 0) document.documentElement.style.setProperty("--sbw", width + "px");
}
syncScrollbarGutter();

// A window can shrink under a stored rail, so a resize pulls every rail back inside.
window.addEventListener("resize", () => {
  Object.keys(SPLIT).forEach((name) => setSize(name, sizes[name]));
  syncScrollbarGutter();
});
