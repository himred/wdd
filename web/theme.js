"use strict";

// Applies the chosen theme before the page is drawn. A skin is a stylesheet
// of its own: the last one used is remembered, so that it is loaded before
// the first paint. Not remembered yet (first visit of this browser), the
// list of the skins is read and the skin comes a moment later.
(function () {
  const root = document.documentElement;
  // the display size of this browser, for people who need larger text; on
  // a narrow screen at most 120 %, beyond the page no longer fits (the
  // phone zooms on its own)
  const narrow = matchMedia("(max-width: 760px)");
  const zoom = () => {
    let z = Number(localStorage.getItem("wdd-zoom"));
    if (!(z >= 90 && z <= 150)) z = 100;
    if (narrow.matches) z = Math.min(z, 120);
    root.style.zoom = z === 100 ? "" : String(z / 100);
    // the viewport units of the style sheet divide by it
    if (z === 100) root.style.removeProperty("--zoom");
    else root.style.setProperty("--zoom", String(z / 100));
  };
  window.wddZoom = zoom;
  zoom();
  narrow.addEventListener("change", zoom);
  addEventListener("storage", (e) => { if (e.key === "wdd-zoom") zoom(); });
  // the theme of this browser (for a while it went with the account)
  const uid = localStorage.getItem("wdd-uid");
  const theme = localStorage.getItem("wdd-theme") || (uid && localStorage.getItem("wdd-theme@" + uid)) || "auto";
  if (theme === "light" || theme === "dark") {
    root.dataset.theme = theme;
    return;
  }
  if (theme === "auto" || !/^[a-z0-9][a-z0-9-]{0,31}$/.test(theme)) return;

  function apply(s, beforePaint) {
    root.dataset.theme = s.scheme === "dark" ? "dark" : "light";
    root.dataset.skin = s.id;
    const l = document.createElement("link");
    l.rel = "stylesheet";
    l.id = "skin-css";
    l.href = "skins/" + encodeURIComponent(s.id) + ".css?v=" + s.version;
    if (beforePaint) l.setAttribute("blocking", "render");
    document.head.append(l);
  }

  let s = null;
  try {
    s = JSON.parse(localStorage.getItem("wdd-skin") || "null");
  } catch (e) {
    s = null;
  }
  if (s && s.id === theme) {
    apply(s, true);
    return;
  }
  fetch("api/skins").then((r) => (r.ok ? r.json() : [])).then((list) => {
    const found = list.find((x) => x.id === theme);
    if (!found || document.getElementById("skin-css")) return;
    localStorage.setItem("wdd-skin", JSON.stringify({ id: found.id, scheme: found.scheme, version: found.version }));
    apply(found, false);
  }).catch(() => {});
})();
