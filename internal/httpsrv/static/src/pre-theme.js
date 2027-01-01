/* The theme is read before the sheet paints: a page that paints dark and then
   flips to light shows a flash the user did not ask for. */
(function () {
  try {
    var stored = localStorage.getItem("ksh.theme") || "auto";
    document.documentElement.dataset.theme = stored === "auto"
      ? (window.matchMedia("(prefers-color-scheme: light)").matches ? "light" : "dark")
      : stored;
  } catch (e) {
    document.documentElement.dataset.theme = "dark";
  }
  document.documentElement.classList.toggle("board-view",
    new URLSearchParams(location.search).get("view") === "tasks");
})();
