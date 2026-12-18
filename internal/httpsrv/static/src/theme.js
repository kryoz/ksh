// THEME is the sheet the page paints: auto follows the system, dark and light are
// the two sheets the page owns. The setting is kept, the resolved sheet is a data
// attribute the stylesheet reads, so a theme stays a list of variables.
const THEME_ORDER = ["auto", "dark", "light"];
const THEME_MARK = { auto: "auto", dark: "moon", light: "sun" };
let theme = read("ksh.theme") || "auto";
if (THEME_ORDER.indexOf(theme) < 0) theme = "auto";

function systemTheme() {
  return window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark";
}

function applyTheme() {
  document.documentElement.dataset.theme = theme === "auto" ? systemTheme() : theme;
  const mark = $("theme");
  mark.textContent = "";
  mark.appendChild(icon(THEME_MARK[theme]));
  mark.title = "theme: " + theme + " (click to change)";
  // The tab disc takes its hue from the sheet, so a theme change repaints it too.
  paintFavicon();
  keep("ksh.theme", theme);
}

function cycleTheme() {
  theme = THEME_ORDER[(THEME_ORDER.indexOf(theme) + 1) % THEME_ORDER.length];
  applyTheme();
}

// A system that flips its own scheme moves a page left on auto.
window.matchMedia("(prefers-color-scheme: light)").addEventListener("change", () => {
  if (theme === "auto") applyTheme();
});
