"use strict";

// cleanup of the destination and size alerts

/* -- Cleanup of the destination ------------------------------------------- */

const tidyTpl = $("#tidy-tpl");

function tidyRow(r) {
  const el = tidyTpl.content.firstElementChild.cloneNode(true);
  const days = $(".tidy-days input", el);
  const from = $(".tidy-from", el);
  const action = $(".tidy-action", el);
  const folder = $(".tidy-folder", el);
  fillFrom(from, r.from || "");
  days.value = r.days ? String(r.days) : "";
  action.value = r.action || "delete";
  folder.value = r.folder || "";
  const sync = () => { folder.hidden = action.value !== "move"; };
  action.addEventListener("change", () => {
    sync();
    if (!folder.hidden && !folder.value) folder.focus();
  });
  sync();
  $(".tidy-del", el).addEventListener("click", () => {
    el.remove();
    tidyEmpty();
  });
  return el;
}

function tidyEmpty() {
  const n = $("#tidy-rules").children.length;
  $("#tidy-empty").hidden = n > 0;
  // ten rules at most
  $("#tidy-add").hidden = n >= 10;
}

function fillTidy(v) {
  const box = $("#tidy-rules");
  box.replaceChildren(...(v.rules || []).map(tidyRow));
  tidyEmpty();
  $("#tidy-error").hidden = true;
}

async function loadTidy() {
  $("#tidy-result").hidden = true;
  loadTidyFolders();
  try {
    fillTidy(await api("GET", "api/tidy"));
  } catch (e) {
    toast(t("tidy.unavailable", { msg: e.message }), "bad");
  }
}

// the folders of the destination: the choice of the folder a rule takes
// from, and the proposals for the folder it moves to (typing stays
// possible there, for a folder still to come)
let tidyFolders = [];

// fillFrom lists the folders in the choice of a rule or an alert, keeping
// its value, even a folder gone from the destination; top names the top
function fillFrom(sel, value, top) {
  const list = tidyFolders.includes(value) || value === "" ? tidyFolders : tidyFolders.concat(value).sort();
  sel.replaceChildren(...[""].concat(list).map((f) => {
    const o = document.createElement("option");
    o.value = f;
    o.textContent = f || top || t("tidy.top");
    return o;
  }));
  sel.value = value;
}
const ALERT_TOP = t("tidy.alert_top");

async function loadTidyFolders() {
  const id = state.me && state.me.destination_id;
  if (!id) return;
  try {
    tidyFolders = await api("GET", `api/destinations/${id}/folders`);
  } catch (e) {
    return;
  }
  $("#tidy-folders").replaceChildren(...tidyFolders.map((f) => {
    const o = document.createElement("option");
    o.value = f;
    return o;
  }));
  for (const sel of $$("#tidy-rules .tidy-from")) fillFrom(sel, sel.value);
  for (const sel of $$("#alert-rules .alert-folder")) fillFrom(sel, sel.value, ALERT_TOP);
}

// readTidy gives the rules of the form, or null after showing what is wrong
function readTidy() {
  const err = $("#tidy-error");
  err.hidden = true;
  const rules = [];
  for (const [i, el] of [...$("#tidy-rules").children].entries()) {
    const days = Number($(".tidy-days input", el).value.trim());
    const from = $(".tidy-from", el).value;
    const action = $(".tidy-action", el).value;
    const folder = $(".tidy-folder", el).value.trim();
    let bad = "";
    if (!Number.isInteger(days) || days < 1 || days > 3650) bad = t("tidy.err.days");
    else if (action === "move" && !folder) bad = t("tidy.err.folder");
    else if (action === "move" && tidyPath(folder) === "") bad = t("tidy.err.top");
    else if (action === "move" && tidyPath(folder) === tidyPath(from)) bad = t("tidy.err.same");
    if (bad) {
      err.textContent = t("tidy.err.rule", { i: i + 1, why: bad });
      err.hidden = false;
      return null;
    }
    rules.push(action === "move" ? { from, days, action, folder } : { from, days, action });
  }
  const back = tidyLoop(rules);
  if (back !== null) {
    err.textContent = t("tidy.err.loop", { folder: back || "/" });
    err.hidden = false;
    return null;
  }
  return rules;
}

// tidyPath writes a folder as the server keeps it: "" for the top
function tidyPath(f) {
  return f.replace(/\\/g, "/").split("/").map((p) => p.trim()).filter(Boolean).join("/");
}

// tidyLoop returns a folder the moves bring files back to, null if none
function tidyLoop(rules) {
  const next = new Map();
  for (const r of rules) {
    if (r.action !== "move") continue;
    const from = tidyPath(r.from);
    next.set(from, (next.get(from) || []).concat(tidyPath(r.folder)));
  }
  const seen = new Map();
  const visit = (f) => {
    seen.set(f, 1);
    for (const n of next.get(f) || []) {
      if (seen.get(n) === 1) return n;
      if (!seen.has(n)) {
        const c = visit(n);
        if (c !== null) return c;
      }
    }
    seen.set(f, 2);
    return null;
  };
  for (const f of next.keys()) {
    if (!seen.has(f)) {
      const c = visit(f);
      if (c !== null) return c;
    }
  }
  return null;
}

async function saveTidy() {
  const rules = readTidy();
  if (!rules) return false;
  try {
    fillTidy(await api("PUT", "api/tidy", { rules }));
    return true;
  } catch (e) {
    $("#tidy-error").textContent = e.message;
    $("#tidy-error").hidden = false;
    return false;
  }
}

$("#tidy-add").addEventListener("click", () => {
  const el = tidyRow({ from: "", days: 30, action: "delete" });
  $("#tidy-rules").append(el);
  tidyEmpty();
  $(".tidy-days input", el).focus();
});

$("#tidy-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#tidy-save");
  btn.disabled = true;
  if (await saveTidy()) toast(t("tidy.saved"), "ok");
  btn.disabled = false;
});

// the rules of the form are saved, then run at once
$("#tidy-run").addEventListener("click", async () => {
  const btn = $("#tidy-run");
  const out = $("#tidy-result");
  btn.disabled = true;
  out.hidden = true;
  try {
    if (!(await saveTidy())) return;
    out.classList.remove("is-bad");
    out.textContent = t("tidy.running");
    out.hidden = false;
    const r = await api("POST", "api/tidy/run");
    const done = [];
    if (r.deleted) done.push(t("tidy.deleted", { n: r.deleted, size: fmtBytes(r.freed) }));
    if (r.moved) done.push(t("tidy.moved", { n: r.moved }));
    let text = done.length ? done.join(", ") + "." : t("tidy.nothing");
    if (r.errors && r.errors.length) {
      text += " " + t("tidy.errors", { n: r.errors.length, list: r.errors.slice(0, 3).join(" ; ") });
      out.classList.add("is-bad");
    }
    out.textContent = text;
  } catch (e) {
    out.textContent = e.message;
    out.classList.add("is-bad");
    out.hidden = false;
  } finally {
    btn.disabled = false;
  }
});

/* -- Size alerts ------------------------------------------------------------ */

const alertTpl = $("#alert-tpl");
let alertView = null;

// alertLine tells a folder over its limit
function alertLine(h) {
  const size = fmtBytes(h.size), limit = fmtBytes(h.limit);
  return h.folder ? t("tidy.alert.line", { folder: h.folder, size, limit }) : t("tidy.alert.line_top", { size, limit });
}

// showAlerts fills the red box of the page and the state in the settings
function showAlerts(v) {
  alertView = v;
  const hits = (v && v.hits) || [];
  const list = $("#alert-list");
  list.replaceChildren(...hits.map((h) => {
    const li = document.createElement("li");
    const b = document.createElement("button");
    b.type = "button";
    b.className = "alert-sort";
    b.textContent = t("tidy.alert.sort");
    b.title = t("tidy.alert.sort_title");
    b.addEventListener("click", () => {
      location.href = "files" + (h.folder ? "?path=" + encodeURIComponent(h.folder) : "");
    });
    li.append(alertLine(h) + " ", b);
    return li;
  }));
  $("#alert-box").hidden = !hits.length;

  const st = $("#alert-state");
  st.replaceChildren();
  if (!v || !v.checked_at && !(v.errors || []).length) {
    st.hidden = true;
    return;
  }
  const head = document.createElement("div");
  const when = v.checked_at ? t("tidy.alert.checked", { time: fmtClock(v.checked_at) }) : t("tidy.alert.unchecked");
  head.textContent = hits.length ? t("tidy.alert.head_hits", { when })
    : (v.alerts || []).length ? t("tidy.alert.head_ok", { when }) : when + ".";
  st.append(head);
  if (hits.length || (v.errors || []).length) {
    const ul = document.createElement("ul");
    for (const h of hits) {
      const li = document.createElement("li");
      li.className = "is-bad";
      li.textContent = alertLine(h);
      ul.append(li);
    }
    for (const e of v.errors || []) {
      const li = document.createElement("li");
      li.textContent = t("tidy.alert.measure_failed", { msg: e });
      ul.append(li);
    }
    st.append(ul);
  }
  st.hidden = false;
}

async function checkAlerts() {
  try {
    showAlerts(await api("POST", "api/alerts/check"));
  } catch (e) {
    // no destination to measure, or the server away: the box stays as it is
  }
}

function alertRow(a) {
  const el = alertTpl.content.firstElementChild.cloneNode(true);
  fillFrom($(".alert-folder", el), a.folder || "", ALERT_TOP);
  $(".alert-limit input", el).value = a.limit ? new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 3, useGrouping: false }).format(a.limit / GB) : "";
  $(".tidy-del", el).addEventListener("click", () => {
    el.remove();
    alertsEmpty();
  });
  return el;
}

function alertsEmpty() {
  const n = $("#alert-rules").children.length;
  $("#alerts-empty").hidden = n > 0;
  $("#alert-add").hidden = n >= 10;
}

function fillAlerts(v) {
  $("#alert-rules").replaceChildren(...(v.alerts || []).map(alertRow));
  alertsEmpty();
  $("#alerts-error").hidden = true;
  showAlerts(v);
}

async function loadAlerts() {
  loadTidyFolders();
  try {
    fillAlerts(await api("GET", "api/alerts"));
  } catch (e) {
    toast(t("tidy.alert.unavailable", { msg: e.message }), "bad");
  }
}

// readAlerts gives the alerts of the form, or null after showing what is
// wrong
function readAlerts() {
  const err = $("#alerts-error");
  err.hidden = true;
  const out = [];
  for (const [i, el] of [...$("#alert-rules").children].entries()) {
    const folder = $(".alert-folder", el).value || "/";
    const gb = parseFloat($(".alert-limit input", el).value.trim().replace(",", "."));
    if (!(gb > 0) || gb > 1000000) {
      err.textContent = t("tidy.alert.err_size", { i: i + 1 });
      err.hidden = false;
      return null;
    }
    out.push({ folder, limit: Math.round(gb * GB) });
  }
  return out;
}

$("#alert-add").addEventListener("click", () => {
  const el = alertRow({});
  $("#alert-rules").append(el);
  alertsEmpty();
  $(".alert-limit input", el).focus();
});

async function saveAlerts(btn) {
  const alerts = readAlerts();
  if (!alerts) return false;
  btn.disabled = true;
  try {
    fillAlerts(await api("PUT", "api/alerts", { alerts }));
    return true;
  } catch (e) {
    $("#alerts-error").textContent = e.message;
    $("#alerts-error").hidden = false;
    return false;
  } finally {
    btn.disabled = false;
  }
}

$("#alerts-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  if (await saveAlerts($("#alerts-save"))) toast(t("tidy.alert.saved"), "ok");
});

// the alerts of the form are saved, which measures them at once
$("#alerts-check").addEventListener("click", () => saveAlerts($("#alerts-check")));

$("#alert-open").addEventListener("click", () => openPrefs("alerts"));
