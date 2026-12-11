"use strict";

/* -- History: search the finished jobs, hidden ones included ------------- */

const PAGE = 100;
const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
const form = $("#filters");

const H = {
  me: null,
  users: new Map(), // id -> name
  names: {},        // plugin id -> name
  short: {},        // plugin id -> name of its account
  jobs: [],
  total: 0,
  bytes: 0,
  sort: "date",
  dir: "desc",
  seq: 0,           // drops the answers of superseded searches
};

const FIELDS = ["q", "user", "state", "plugin", "from", "to"];

function params() {
  const p = new URLSearchParams();
  for (const k of FIELDS) {
    const v = form.elements[k].value.trim();
    if (v) p.set(k, v);
  }
  if (H.sort !== "date") p.set("sort", H.sort);
  if (H.dir !== "desc") p.set("dir", H.dir);
  return p;
}

// the filters live in the address, so a search can be bookmarked or reloaded
function readAddress() {
  const p = new URLSearchParams(location.search);
  for (const k of FIELDS) {
    const el = form.elements[k];
    const v = p.get(k) || "";
    if (el.tagName === "SELECT" && v && ![...el.options].some((o) => o.value === v)) {
      el.append(new Option(v, v));
    }
    el.value = v;
  }
  H.sort = ["name", "size"].includes(p.get("sort")) ? p.get("sort") : "date";
  H.dir = p.get("dir") === "asc" ? "asc" : "desc";
}

async function search(more) {
  const seq = ++H.seq;
  const p = params();
  history.replaceState(null, "", p.size ? "?" + p : location.pathname);
  p.set("tz", tz);
  p.set("limit", PAGE);
  p.set("offset", more ? H.jobs.length : 0);
  $("#hist").classList.add("is-loading");
  try {
    const r = await api("GET", "api/history?" + p);
    if (seq !== H.seq) return;
    H.names = r.names || {};
    H.short = r.short || {};
    H.jobs = more ? H.jobs.concat(r.jobs) : r.jobs;
    H.total = r.total;
    H.bytes = r.bytes;
    fillPlugins();
    render();
  } catch (e) {
    if (seq === H.seq) toast(e.message, "bad");
  } finally {
    if (seq === H.seq) $("#hist").classList.remove("is-loading");
  }
}

function fillPlugins() {
  const sel = form.elements.plugin;
  const cur = sel.value;
  const ids = Object.keys(H.names).sort((a, b) => (a === "none") - (b === "none") || H.names[a].localeCompare(H.names[b]));
  const have = [...sel.options].slice(1).map((o) => o.value).join();
  if (have === ids.join()) return;
  sel.length = 1;
  for (const id of ids) sel.append(new Option(H.names[id], id));
  sel.value = cur;
}

/* -- Rows ----------------------------------------------------------------- */

const dateFmt = new Intl.DateTimeFormat(LOCALE, {
  day: "2-digit", month: "2-digit", year: "2-digit", hour: "2-digit", minute: "2-digit",
});

function endOf(j) {
  return new Date(j.finished_at || j.updated_at);
}

function rateOf(j) {
  if (j.state !== "done") return 0;
  if (j.avg_speed > 0) return j.avg_speed;
  if (!j.started_at) return 0;
  const secs = (endOf(j) - new Date(j.started_at)) / 1000;
  return secs >= 1 ? (j.size || j.bytes_done) / secs : 0;
}

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function icon(id) {
  const s = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const u = document.createElementNS("http://www.w3.org/2000/svg", "use");
  u.setAttribute("href", "#" + id);
  s.append(u);
  return s;
}

function row(j) {
  const tr = el("tr");
  tr.dataset.state = j.state;
  if (j.hidden) tr.classList.add("is-hidden");

  // when it started; the end in the tip
  const end = endOf(j);
  const start = new Date(j.started_at || j.created_at);
  const td0 = el("td", "hist-date", dateFmt.format(start).replace(",", ""));
  td0.title = t("history.start_end", { start: start.toLocaleString(LOCALE), end: end.toLocaleString(LOCALE) });

  const td1 = el("td", "hist-file");
  td1.append(el("div", "hist-name", j.name || j.host || j.url));
  // a magnet link shows its hash only, its trackers are long
  const magnet = /^magnet:/i.test(j.url);
  const link = el("a", "hist-link", magnet ? j.url.replace(/&.*$/, "") : j.url);
  link.href = magnet ? "#" : j.url;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  td1.append(link);
  if (j.state === "failed") {
    const he = el("div", "hist-error", errorText(j.error_kind || "unknown", j.error_msg, j.retry_at));
    he.title = j.error_msg || "";
    td1.append(he);
  } else if (j.state === "done" && j.dest_path && j.dest_path.replace(/^\/+/, "") !== j.name) {
    // only when it tells more than the name: a folder, or a name already
    // taken at the destination
    td1.append(el("div", "hist-path", j.dest_path));
  }

  const size = j.size || j.bytes_done;
  const td2 = el("td", "hist-num", size ? fmtBytes(size) : "");
  const rate = rateOf(j);
  const td3 = el("td", "hist-num", rate ? fmtSpeed(rate) : "");
  // the time of the transfer under its rate
  if (rate && size) td3.append(el("div", "hist-dur", fmtDuration(size / rate)));
  // the name of the account (RD, DL...), shorter; the service in the tip
  const td4 = el("td", "hist-plugin", j.plugin ? H.short[j.plugin] || H.names[j.plugin] || j.plugin : "");
  if (j.plugin && H.short[j.plugin]) td4.title = H.names[j.plugin] || j.plugin;
  const td5 = el("td", "hist-user", H.users.get(j.user_id) || "");

  const td6 = el("td", "hist-state");
  td6.append(el("span", "job-badge", STATE_LABEL[j.state] || j.state));
  if (j.hidden) {
    const h = el("span", "hist-hidden");
    h.title = t("history.hidden_tip");
    h.append(icon("i-eye-off"), document.createTextNode(t("history.hidden")));
    td6.append(h);
  }

  const td7 = el("td", "hist-act");
  const b = el("button", "btn-icon");
  b.type = "button";
  b.title = j.state === "done" ? t("jobs.redownload") : t("jobs.retry");
  b.setAttribute("aria-label", b.title);
  b.append(icon("i-retry"));
  b.addEventListener("click", () => retry(j, tr));
  td7.append(b);

  tr.append(td0, td1, td2, td3, td4, td5, td6, td7);
  return tr;
}

async function retry(j, tr) {
  if (j.state === "done") {
    const ok = await ask({
      title: t("history.redownload_title"),
      text: redownloadText(j.name || j.url, H.me && H.me.on_exists),
      ok: t("jobs.redownload"),
      safe: true,
    });
    if (!ok) return;
  }
  try {
    await api("POST", "api/jobs/" + j.id + "/retry");
    // a done job stays in the history, a new job downloads it again
    if (j.state === "done") {
      toast(t("history.requeued_new"));
      return;
    }
    toast(t("history.requeued"));
    H.jobs = H.jobs.filter((x) => x.id !== j.id);
    H.total--;
    tr.remove();
    renderSummary();
  } catch (e) {
    // the file is still there and is not replaced: the job stays as it is
    if (e.kind === "exists") toast(EXISTS_TEXT + (j.name || j.url));
    else toast(e.message, "bad");
  }
}

function renderSummary() {
  const parts = [t("history.count", { n: H.total })];
  if (H.bytes) parts.push(t("history.bytes", { size: fmtBytes(H.bytes) }));
  if (H.jobs.length < H.total) parts.push(t("history.shown", { n: H.jobs.length }));
  $("#hist-summary").textContent = parts.join(SEP);
  $("#hist-more").hidden = H.jobs.length >= H.total;
}

function render() {
  const body = $("#hist-rows");
  body.replaceChildren(...H.jobs.map(row));
  $("#hist").hidden = !H.jobs.length;
  $("#hist-empty").hidden = !!H.jobs.length;
  $("#hist").classList.toggle("show-user", form.elements.user.value === "all");
  for (const th of $$("#hist th[data-sort]")) {
    if (th.dataset.sort === H.sort) th.setAttribute("aria-sort", H.dir === "asc" ? "ascending" : "descending");
    else th.removeAttribute("aria-sort");
  }
  renderSummary();
}

/* -- Controls ------------------------------------------------------------- */

let typing = 0;
form.addEventListener("input", (e) => {
  clearTimeout(typing);
  typing = setTimeout(() => search(false), e.target.name === "q" ? 250 : 0);
});
form.addEventListener("submit", (e) => e.preventDefault());
form.addEventListener("reset", () => setTimeout(() => {
  if (H.me && H.me.role === "admin") form.elements.user.value = "all";
  search(false);
}));

for (const th of $$("#hist th[data-sort]")) {
  th.querySelector("button").addEventListener("click", () => {
    const k = th.dataset.sort;
    if (H.sort === k) H.dir = H.dir === "asc" ? "desc" : "asc";
    else { H.sort = k; H.dir = k === "name" ? "asc" : "desc"; }
    search(false);
  });
}

$("#hist-more").addEventListener("click", () => search(true));

addEventListener("storage", (e) => {
  if (e.key === prefKey("theme")) applyThemeAttr();
  if (e.key === prefKey("speed")) render();
});

/* -- Start ---------------------------------------------------------------- */

async function start() {
  H.me = await meP;
  setupAccounts(H.me);
  if (H.me.role === "admin") {
    const users = await api("GET", "api/users").catch(() => []);
    const sel = form.elements.user;
    sel.append(new Option(t("jobs.all_users"), "all"));
    for (const u of users) {
      H.users.set(u.id, u.name);
      if (u.role === "admin") continue;
      sel.append(new Option(u.name, String(u.id)));
    }
    $("#user-box").hidden = false;
  }
  readAddress();
  if (H.me.role === "admin" && !form.elements.user.value) form.elements.user.value = "all";
  search(false);
}

start();
