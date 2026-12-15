"use strict";

// users, favorites, token, quota, settings window, preferences, password

/* -- Users ---------------------------------------------------------------- */

const userFormDlg = $("#user-form-dlg");
const userTpl = $("#user-tpl");
const GB = 1073741824;
state.users = [];
let userEditing = null;
let usersTimer = 0;

const PASSWORD_RULE = t("settings.password_rule");

const USER_ERRORS = {
  "name already used": t("settings.users.err_name_taken"),
  "name and password are required": t("settings.users.err_required"),
  "unknown destination": t("settings.users.err_no_dest"),
};

function userError(e) {
  const raw = e.raw || e.message;
  if (USER_ERRORS[raw]) return USER_ERRORS[raw];
  if (raw.startsWith("password:")) return t("settings.users.err_password", { rule: PASSWORD_RULE });
  if (raw.startsWith("name:")) return t("settings.users.err_name");
  return e.message;
}

async function loadUsers() {
  try {
    state.users = await api("GET", "api/users");
  } catch (e) {
    return;
  }
  // the admin may have changed his own destination
  const self = state.users.find((u) => state.me && u.id === state.me.id);
  if (self) state.me.destination_id = self.destination_id;
  // the button giving an account to all depends on the users
  renderAccounts();
  renderDests();
  renderViewSelect();
}

/* -- Favorites ------------------------------------------------------------ */

const FAV_ERROR = {
  format: t("settings.fav.err_format"),
  label: t("settings.fav.err_label"),
  url: t("settings.fav.err_url"),
  too_many: t("settings.fav.err_too_many"),
  too_long: t("settings.fav.err_too_long"),
};

// renderFavbar shows the favorites by group: a pill of short names, the
// group under it.
function renderFavbar(groups) {
  const bar = $("#favbar");
  bar.replaceChildren();
  for (const g of groups || []) {
    const box = document.createElement("div");
    box.className = "fav-group";
    const pill = document.createElement("div");
    pill.className = "fav-pill";
    g.links.forEach((l, i) => {
      if (i) {
        const sep = document.createElement("span");
        sep.className = "fav-sep";
        sep.setAttribute("aria-hidden", "true");
        sep.textContent = "\u00b7";
        pill.append(sep);
      }
      const a = document.createElement("a");
      a.href = l.url;
      a.target = "_blank";
      a.rel = "noopener noreferrer";
      a.title = l.url;
      a.textContent = l.name;
      pill.append(a);
    });
    const cap = document.createElement("span");
    cap.className = "fav-cap";
    cap.textContent = g.name;
    box.append(pill, cap);
    bar.append(box);
  }
  bar.hidden = !bar.children.length;
}

function fillFavorites(f) {
  $("#fav-text").value = f.text || "";
  // the admin's favorites are shown to everyone, before the user's
  const shared = $("#fav-shared");
  if (isAdmin()) shared.textContent = t("settings.fav.shared_admin");
  else shared.textContent = f.shared ? t("settings.fav.shared_user") : "";
  shared.hidden = !shared.textContent;
  $("#fav-error").hidden = true;
  renderFavbar(f.groups);
}

async function loadFavorites() {
  try {
    fillFavorites(await api("GET", "api/favorites"));
  } catch (e) {
    toast(t("settings.fav.unavailable", { error: e.message }), "bad");
  }
}

$("#fav-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#fav-save");
  btn.disabled = true;
  try {
    fillFavorites(await api("PUT", "api/favorites", { text: $("#fav-text").value }));
    toast(t("settings.fav.saved"), "ok");
  } catch (err) {
    const why = FAV_ERROR[err.kind] || err.message;
    $("#fav-error").textContent = err.line ? t("settings.fav.line_error", { line: err.line, error: why }) : why;
    $("#fav-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
});

/* -- Token -------------------------------------------------------------- */

// fillToken shows the state of the token of the user; tok is the token
// itself, given once when it is made.
function fillToken(v, tok) {
  const when = v.active && v.created_at
    ? new Date(v.created_at).toLocaleString(LOCALE, { dateStyle: "long", timeStyle: "short" }) : "";
  $("#token-state").textContent = v.active ? t("settings.token.created", { date: when }) : t("settings.token.none");
  $("#token-new").hidden = !tok;
  $("#token-value").textContent = tok || "";
  $("#token-usage").hidden = !v.active;
  $("#token-cmd").textContent = [
    "curl -H 'Authorization: Bearer " + (tok || t("settings.token.placeholder")) + "' \\",
    "  -H 'Content-Type: application/json' \\",
    "  -d '{\"url\": \"https://...\"}' \\",
    "  " + serverURL() + "/api/jobs",
  ].join("\n");
  $("#token-make").hidden = v.active;
  $("#token-delete").hidden = !v.active;
}

async function loadToken() {
  try {
    fillToken(await api("GET", "api/token"));
  } catch (e) {
    toast(t("settings.token.unavailable", { error: e.message }), "bad");
  }
}

// copyText copies the text of el; done says so
async function copyText(el, done) {
  try {
    await navigator.clipboard.writeText(el.textContent);
    toast(done, "ok");
  } catch (e) {
    getSelection().selectAllChildren(el);
  }
}

$("#token-make").addEventListener("click", async () => {
  const btn = $("#token-make");
  btn.disabled = true;
  try {
    const v = await api("POST", "api/token");
    fillToken(v, v.token);
  } catch (e) {
    toast(e.message, "bad");
  } finally {
    btn.disabled = false;
  }
});

$("#token-delete").addEventListener("click", async () => {
  const ok = await ask({
    title: t("settings.token.delete_title"),
    text: t("settings.token.delete_text"),
    ok: t("common.delete"),
  });
  if (!ok) return;
  try {
    await api("DELETE", "api/token");
    fillToken({ active: false });
    toast(t("settings.token.deleted"), "ok");
  } catch (e) {
    toast(e.message, "bad");
  }
});

$("#token-copy").addEventListener("click", () => copyText($("#token-value"), t("settings.token.copied")));
$("#token-cmd-copy").addEventListener("click", () => copyText($("#token-cmd"), t("settings.token.cmd_copied")));

/* -- Quota of the user ------------------------------------------------------ */
// What the user may still download: the quotas set by the admin, with the
// files being downloaded counted at once. A chip at the top shows the
// fullest one; the settings show them all.

let quotaTimer = 0;

async function loadQuota() {
  if (!state.me || isAdmin()) return;
  try {
    state.quota = await api("GET", "api/me/quota");
  } catch (e) {
    return;
  }
  renderQuota();
}

function loadQuotaSoon(ms = 1500) {
  clearTimeout(quotaTimer);
  quotaTimer = setTimeout(loadQuota, ms);
}

function quotaLines() {
  const q = state.quota;
  if (!q) return [];
  let live = 0;
  for (const j of state.jobs.values()) {
    if (ACTIVE.has(j.state) && j.user_id === state.me.id) live += j.bytes_done || 0;
  }
  const out = [];
  if (q.quota_day > 0) out.push({ label: t("settings.quota.today"), period: "day", used: q.usage_day + live, quota: q.quota_day, reset: resetText(q.reset_day) });
  if (q.quota_month > 0) out.push({ label: t("settings.quota.month"), period: "month", used: q.usage_month + live, quota: q.quota_month, reset: resetText(q.reset_month) });
  for (const l of out) {
    l.ratio = l.used / l.quota;
    l.level = l.ratio >= 1 ? "bad" : l.ratio >= 0.8 ? "warn" : "ok";
    l.text = fmtBytes(Math.min(l.used, l.quota), true) + " / " + fmtBytes(l.quota, true);
  }
  return out;
}

// fmtGo: a size in Go, a decimal under 10 Go
const nfGo = new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 1 });
function fmtGo(n) {
  const g = n / GB;
  return (g < 10 ? nfGo : nf0).format(g);
}

function renderQuota() {
  const q = state.quota;
  if (!q) return;
  const lines = quotaLines();

  // the chip: the fullest quota
  const chip = $("#quota-chip");
  const top = lines.slice().sort((a, b) => b.ratio - a.ratio)[0];
  chip.hidden = !top;
  if (top) {
    chip.className = "quota-chip is-" + top.level;
    // short, to leave room in the bar: used / quota in Go ("2/50G"), the
    // details in the tip
    $("#quota-chip-text").textContent = fmtGo(Math.min(top.used, top.quota)) + "/" + fmtGo(top.quota) + "G";
    $("#quota-chip-bar").value = Math.min(1, top.ratio);
    chip.setAttribute("aria-label", top.period === "day"
      ? t("settings.quota.chip_day", { value: top.text })
      : t("settings.quota.chip_month", { value: top.text }));
    chip.title = lines.map((l) => (l.ratio >= 1
      ? t("settings.quota.tip_out", { label: l.label, value: l.text, reset: l.reset })
      : t("settings.quota.tip", { label: l.label, value: l.text }))).join("\n");
  }

  // the settings: every quota, and the other limits
  const list = $("#quota-list");
  list.replaceChildren();
  for (const l of lines) {
    const row = document.createElement("div");
    row.className = "quota-line is-" + l.level;
    const head = document.createElement("div");
    head.className = "quota-head";
    const name = document.createElement("span");
    name.textContent = l.label;
    const val = document.createElement("span");
    val.className = "quota-val";
    val.textContent = l.text;
    head.append(name, val);
    const bar = document.createElement("progress");
    bar.className = "quota-bar";
    bar.max = 1;
    bar.value = Math.min(1, l.ratio);
    row.append(head, bar);
    if (l.ratio >= 1) {
      const s = document.createElement("small");
      s.textContent = t("settings.quota.exhausted", { reset: l.reset });
      row.append(s);
    }
    list.append(row);
  }
  const other = [];
  if (!lines.length) other.push(t("settings.quota.no_volume"));
  if (q.rate_limit > 0) other.push(t("settings.quota.max_rate", { rate: fmtSpeed(q.rate_limit) }));
  other.push(q.max_jobs > 1 ? t("settings.quota.max_jobs", { n: q.max_jobs }) : t("settings.quota.one_job"));
  $("#quota-help").textContent = t("settings.quota.help", { limits: other.join(" ") });
}

// the files being downloaded count at once
setInterval(() => { if (state.quota && [...state.jobs.values()].some((j) => ACTIVE.has(j.state))) renderQuota(); }, 3000);

/* -- Retention of the traces (admin) -------------------------------------- */

const KEEP = { history_days: "#keep-history", log_days: "#keep-log" };

// a value set elsewhere than in the list still shows, as days
function setKeep(sel, days) {
  const v = String(days || 0);
  if (![...sel.options].some((o) => o.value === v)) sel.append(new Option(t("settings.keep.days", { n: Number(v) }), v));
  sel.value = v;
}

async function loadRetention() {
  $("#keep-error").hidden = true;
  try {
    const c = await api("GET", "api/retention");
    for (const k in KEEP) setKeep($(KEEP[k]), c[k]);
    $("#keep-nightly").checked = c.nightly;
    if (c.next_purge) {
      let h = new Date(c.next_purge * 1000).toLocaleTimeString(LOCALE, { hour: "numeric", minute: "2-digit" });
      // French writes the hour 3 h or 3 h 30
      if (I18N.lang === "fr") h = h.replace(":00", "\u00a0h").replace(":", "\u00a0h\u00a0");
      $("#keep-nightly-help").textContent = t("settings.keep.nightly_help", { time: h });
    }
  } catch (e) {
    $("#keep-error").textContent = e.message;
    $("#keep-error").hidden = false;
  }
}

// remove now what exceeds the saved durations, after a confirmation that
// gives what goes
$("#keep-clean").addEventListener("click", async () => {
  $("#keep-error").hidden = true;
  const btn = $("#keep-clean");
  btn.disabled = true;
  try {
    const p = await api("GET", "api/retention/preview");
    const hist = p.history ? t("settings.keep.history_count", { n: p.history }) : "";
    const log = p.log ? t("settings.keep.log_count", { n: p.log }) : "";
    if (!hist && !log) {
      toast(t("settings.keep.nothing"), "ok");
      return;
    }
    const what = hist && log ? t("settings.keep.both", { history: hist, log }) : hist || log;
    const ok = await ask({
      title: t("settings.keep.confirm_title"),
      text: p.history + p.log > 1 ? t("settings.keep.confirm_many", { what }) : t("settings.keep.confirm_one", { what }),
      ok: t("settings.keep.erase"),
    });
    if (!ok) return;
    const r = await api("POST", "api/retention/clean", { at: p.at });
    const gone = r.history + r.log;
    toast(t("settings.keep.erased", { n: gone }), "ok");
  } catch (e) {
    $("#keep-error").textContent = e.message;
    $("#keep-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
});

for (const sel of [...Object.values(KEEP), "#keep-nightly"]) {
  $(sel).addEventListener("change", async () => {
    $("#keep-error").hidden = true;
    const body = { nightly: $("#keep-nightly").checked };
    for (const x in KEEP) body[x] = Number($(KEEP[x]).value);
    try {
      await api("PUT", "api/retention", body);
      toast(sel === "#keep-nightly" ? (body.nightly ? t("settings.keep.auto_on") : t("settings.keep.auto_off")) :
        t("settings.keep.saved"), "ok");
    } catch (e) {
      $("#keep-error").textContent = e.message;
      $("#keep-error").hidden = false;
    }
  });
}

/* -- Settings window ------------------------------------------------------ */

const prefsDlg = $("#prefs-dlg");
let prefsSection = localGet("wdd-prefs") || "";

function showSection(name) {
  const pane = $(`.prefs-pane[data-pane="${name}"]`);
  // the admin, who downloads nothing, starts with the users; his General
  // section keeps only the password and the units
  if (!pane || (pane.classList.contains("admin-only") && !isAdmin()) ||
      (pane.classList.contains("user-only") && isAdmin()) ||
      ((name === "tidy" || name === "alerts") && $("#tidy-nav").hidden) ||
      (name === "token" && $("#token-nav").hidden)) name = isAdmin() ? "users" : "general";
  prefsSection = name;
  localStorage.setItem(local("wdd-prefs"), name);
  for (const b of $$(".prefs-nav [data-section]")) {
    b.setAttribute("aria-current", b.dataset.section === name ? "page" : "false");
  }
  for (const p of $$(".prefs-pane")) p.hidden = p.dataset.pane !== name;
  if (name === "accounts") {
    pluginList = [];
    renderAccounts();
    loadUserAgent();
  } else if (name === "dests") {
    renderDests();
    loadDests(true);
  } else if (name === "users") {
    renderUsers();
    loadUsers();
  } else if (name === "rename") {
    loadRename();
  } else if (name === "torrents") {
    loadTorrents();
  } else if (name === "traces") {
    loadRetention();
  } else if (name === "favorites") {
    loadFavorites();
  } else if (name === "token") {
    loadToken();
  } else if (name === "tidy") {
    loadTidy();
  } else if (name === "alerts") {
    loadAlerts();
  }
}

function openPrefs(section) {
  showSection(section || prefsSection);
  // the settings are the home page of the admin
  if (isAdmin()) {
    prefsDlg.scrollIntoView({ block: "start" });
  } else if (!prefsDlg.open) prefsDlg.showModal();
  $(`.prefs-nav [data-section="${prefsSection}"]`).focus({ focusVisible: false });
}

for (const b of $$(".prefs-nav [data-section]")) {
  b.addEventListener("click", () => showSection(b.dataset.section));
}
$("#prefs-btn").addEventListener("click", () => openPrefs());

/* -- Preferences ---------------------------------------------------------- */

// applyBar sets the size of the progress bars (small: under the name,
// large: the background of the row)
function applyBar() {
  document.documentElement.dataset.bar = pref("bar");
}

function applyTheme() {
  applyThemeAttr();
  drawRate();
  // a skin draws once its stylesheet is there: the graph reads its colors
  const link = $("#skin-css");
  if (link && !link.sheet) link.addEventListener("load", drawRate, { once: true });
}

// renderSkins adds the skins of the server to the theme choice, after auto,
// light and dark; the miniature comes from the header of the skin.
function renderSkins() {
  const grid = $('[data-pref="theme"]');
  for (const b of $$(".theme-card.is-skin", grid)) b.remove();
  for (const s of skins || []) {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "theme-card is-skin";
    b.setAttribute("role", "radio");
    b.dataset.value = s.id;
    const mini = document.createElement("span");
    mini.className = "theme-mini";
    for (const k of ["bar", "page", "card", "accent"]) {
      if (s.preview && s.preview[k]) mini.style.setProperty("--m-" + k, s.preview[k]);
    }
    const name = document.createElement("span");
    name.className = "theme-name";
    name.textContent = s.name;
    b.append(mini, name);
    grid.append(b);
  }
  renderPrefChoices();
}
skinsLoaded.push(renderSkins, drawRate);

const PREF_APPLY = {
  theme: applyTheme,
  speed: () => { renderRate(); state.jobs.forEach((j) => renderJob(j)); renderUsers(); },
  bar: applyBar,
  history: loadJobs,
  tracking: () => { if (state.filter === "groups") loadGroups(); },
  zoom: () => { applyZoom(); drawRate(); },
};

function renderPrefChoices() {
  for (const b of $$("[data-pref] [data-value]")) {
    const name = b.closest("[data-pref]").dataset.pref;
    b.setAttribute("aria-checked", String(pref(name) === b.dataset.value));
  }
}

// one listener per group: the skins are added once their list is read
for (const g of $$("[data-pref]")) {
  g.addEventListener("click", (e) => {
    const b = e.target.closest("[data-value]");
    if (!b || !g.contains(b)) return;
    const name = g.dataset.pref;
    setPref(name, b.dataset.value);
    renderPrefChoices();
    PREF_APPLY[name]();
  });
}
applyTheme();
applyBar();
renderRate();
renderPrefChoices();

/* -- Display size (this browser) ---- */

const zoomRange = $("#zoom-range");

function renderZoom() {
  zoomRange.value = pref("zoom");
  $("#zoom-value").textContent = t("settings.zoom.value", { value: zoomRange.value });
}

// the value follows the slider; the page changes once it is let go, so
// that the slider does not move under the pointer
zoomRange.addEventListener("input", () => { $("#zoom-value").textContent = t("settings.zoom.value", { value: zoomRange.value }); });
zoomRange.addEventListener("change", () => {
  setPref("zoom", zoomRange.value);
  PREF_APPLY.zoom();
});
$("#zoom-reset").addEventListener("click", () => {
  setPref("zoom", "100");
  renderZoom();
  PREF_APPLY.zoom();
});
window.addEventListener("storage", (e) => { if (e.key === "wdd-zoom") { renderZoom(); drawRate(); } });
renderZoom();

/* -- File already at the destination (saved on the server) ---------------- */

function renderOnExists() {
  const mode = (state.me && state.me.on_exists) || "refuse";
  for (const b of $$("#on-exists [data-value]")) b.setAttribute("aria-checked", String(b.dataset.value === mode));
  $("#on-exists-help").textContent = ON_EXISTS_HELP[mode] || "";
}

for (const b of $$("#on-exists [data-value]")) {
  b.addEventListener("click", async () => {
    if (!state.me || state.me.on_exists === b.dataset.value) return;
    const before = state.me.on_exists;
    state.me.on_exists = b.dataset.value;
    renderOnExists();
    try {
      Object.assign(state.me, await api("PATCH", "api/me", { on_exists: b.dataset.value }));
    } catch (e) {
      state.me.on_exists = before;
      renderOnExists();
      toast(e.message, "bad");
    }
  });
}
matchMedia("(prefers-color-scheme: dark)").addEventListener("change", drawRate);

/* -- Password of the logged-in user ---- */

const PW_ERRORS = {
  "wrong current password": t("settings.pw.err_wrong"),
  "same password": t("settings.pw.err_same"),
};

function closePasswordForm() {
  const f = $("#pw-form");
  f.hidden = true;
  f.reset();
  $("#pw-error").hidden = true;
  $("#pw-open").hidden = false;
}

function passwordError(msg) {
  const err = $("#pw-error");
  err.textContent = msg;
  err.hidden = false;
}

$("#pw-open").addEventListener("click", () => {
  $("#pw-rule").textContent = PASSWORD_RULE;
  $("#pw-user").value = state.me ? state.me.name : "";
  $("#pw-form").hidden = false;
  $("#pw-open").hidden = true;
  $("#pw-current").focus();
});

$("#pw-cancel").addEventListener("click", closePasswordForm);

$("#pw-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const current = $("#pw-current").value;
  const password = $("#pw-new").value;
  $("#pw-error").hidden = true;
  if (password !== $("#pw-again").value) {
    passwordError(t("settings.pw.err_mismatch"));
    $("#pw-again").focus();
    return;
  }
  const btn = $("#pw-submit");
  btn.disabled = true;
  try {
    await api("PUT", "api/me/password", { current, password });
    closePasswordForm();
    toast(t("settings.pw.changed"), "ok");
  } catch (e) {
    const raw = e.raw || e.message;
    passwordError(PW_ERRORS[raw] || (raw.startsWith("password:") ? t("settings.pw.err_rule") : e.message));
  } finally {
    btn.disabled = false;
  }
});
