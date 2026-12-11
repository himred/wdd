"use strict";

// start of the page

/* -- Views ---------------------------------------------------------------- */
// The history, the statistics, the state, the files and the log are views of this
// page, at their own address: the top bar stays, the content changes.

const VIEW = ["history", "stats", "status", "files", "log"].find((v) => location.pathname.endsWith("/" + v)) || "";

if (VIEW) {
  const main = $("#view");
  // a view is a template with its script, or a part of the page already
  // wired by the scripts loaded with it
  const tpl = $("#tpl-" + VIEW) || $("#" + VIEW + "-page");
  if (tpl.content) {
    main.append(tpl.content.cloneNode(true));
    const js = document.createElement("script");
    js.src = tpl.dataset.js;
    document.body.append(js);
  } else {
    main.append(tpl);
    tpl.hidden = false;
  }
  main.hidden = false;
  $("#home").hidden = true;
  document.title = tpl.dataset.title + " - wdd";
  document.body.classList.add("view-" + VIEW);
}
// the pill of the current view is lit; a click on it stays there
for (const a of $$(".topbar [data-view]")) {
  if (a.dataset.view !== VIEW) continue;
  a.classList.add("is-current");
  a.setAttribute("aria-current", "page");
}
$(".topbar").addEventListener("click", (e) => {
  const a = e.target.closest("a[data-view]");
  if (a && a.dataset.view === VIEW) e.preventDefault();
});

/* -- Start ---------------------------------------------------------------- */

// relative times ("3 min ago") stay fresh
setInterval(() => state.jobs.forEach((j) => FINAL.has(j.state) && renderJob(j)), 30000);

$("#logout-btn").addEventListener("click", () => logout());

// the account, read once for the page and its view
const meP = api("GET", "api/me");

// /fake, /fake?n=3: pretend downloads, to see the list and the rate move
if (location.pathname.endsWith("/fake")) {
  const n = Math.min(10, Math.max(1, Number(new URLSearchParams(location.search).get("n")) || 1));
  history.replaceState(null, "", "./");
  // once the list is loaded; the admin has no list on his home
  meP.then((me) => { if (me.role !== "admin") setTimeout(() => fakeDownloads(n), 1200); });
}

meP.then((me) => {
  state.me = me;
  // no destination: no pill waiting for its state
  if (!me.destination_id) renderDests();
  // files sent to the browser: a link from elsewhere would only wait for a
  // page, no token
  $("#token-nav").hidden = !!me.direct;
  // torrents refused by the admin: magnet links and .torrent files ignored
  state.torrents = me.torrents !== false;
  $("#add-file-btn").hidden = !state.torrents;
  document.body.classList.toggle("is-admin", isAdmin());
  renderOnExists();
  $("#me-name").textContent = me.name;
  // the preferences of the account, when the browser had others; the
  // history is read once the events are open
  for (const n of setupAccounts(me)) if (n !== "history") PREF_APPLY[n]();
  renderPrefChoices();
  $("#me-role").textContent = isAdmin() ? t("jobs.admin_role") : "";
  api("GET", "api/version").then((v) => {
    if (v.client_image) clientImage = v.client_image;
    wddVersion = v.version || "";
    // a text of the server, e.g. to tell a test server from the real one
    const msg = $("#server-message");
    msg.textContent = v.message || "";
    msg.hidden = !v.message;
  }).catch(() => {});
  loadAccounts();
  loadFavorites();
  if (!isAdmin()) {
    // the sizes are measured when the page opens, then every 30 minutes
    checkAlerts();
    setInterval(checkAlerts, 30 * 60 * 1000);
    loadQuota();
    setInterval(loadQuota, 5 * 60 * 1000);
  }
  setInterval(loadAccounts, 5 * 60 * 1000);
  setInterval(loadDests, 5 * 60 * 1000);
  if (isAdmin()) {
    state.view = localGet("wdd-view") || "all";
    emptyText = t("app.empty_admin");
    loadUsers();
  }
  if (isAdmin() && !VIEW) {
    // the settings in the page, not in a window: the tasks of the users
    // are in the history
    document.body.classList.add("admin-home");
    $("#home").append(prefsDlg);
    prefsDlg.show();
    // show() puts the focus in it: not wanted for a page
    document.activeElement.blur();
    showSection(prefsSection);
  }
  connect();
}).catch((e) => toast(e.message, "bad"));
