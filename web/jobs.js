"use strict";

// the list of the downloads: rows, actions, adding links, tabs, rate graph,
// live events, direct downloads, the jobs of the users (admin)

const FILTERS = {
  all: () => true,
  active: (j) => ACTIVE.has(j.state),
  queued: (j) => j.state === "queued" || j.state === "paused",
  done: (j) => j.state === "done" || j.state === "canceled",
  failed: (j) => j.state === "failed",
};


const state = {
  jobs: new Map(),   // id -> job
  rows: new Map(),   // id -> element
  filter: "all",
  plugins: {},       // plugin id -> display name
  lastProgress: 0,
  totalSpeed: 0,
  rate: new Array(90).fill(0),
  view: "",          // admin: "" own jobs, "all", or a user id
  torrents: true,    // the admin accepts torrents
  trash: new Map(),  // id -> job taken off the list (tab "Masquees")
  trashRows: new Map(),
  groups: null,      // id -> last number of each tracked title (tab "Suivi"), once read
  tiles: new Map(),  // id -> tile of a tracked title, in the tab "Suivi"
  pick: "",          // the search made with the mouse, letter by letter
};

function isAdmin() {
  return !!state.me && state.me.role === "admin";
}

/* -- Job rows ------------------------------------------------------------- */

const tpl = $("#job-tpl");
const list = $("#jobs");

// rowFor: the row of a job; a job taken off the list has its own row, in
// the tab of the removed jobs
function rowFor(job) {
  const rows = job.trash ? state.trashRows : state.rows;
  let el = rows.get(job.id);
  if (!el) {
    el = tpl.content.firstElementChild.cloneNode(true);
    el.dataset.id = job.id;
    $(".job-get", el).addEventListener("click", () => fetchDirect(job.id, true));
    $(".job-retry", el).addEventListener("click", () => retryJob(job.id));
    $(".job-pause", el).addEventListener("click", () => pauseJob(job.id, true));
    $(".job-resume", el).addEventListener("click", () => pauseJob(job.id, false));
    $(".job-cancel", el).addEventListener("click", () => cancelJob(job.id));
    $(".job-remove", el).addEventListener("click", () => removeJob(job.id));
    $(".job-restore", el).addEventListener("click", () => restoreJob(job.id));
    rows.set(job.id, el);
  }
  return el;
}

// magnetName is the name a magnet link gives (dn), or its hash.
function magnetName(url) {
  const m = /^magnet:\?(.*)$/i.exec(url || "");
  if (!m) return "";
  const q = new URLSearchParams(m[1]);
  const hash = (q.get("xt") || "").replace(/^urn:btih:/i, "");
  return q.get("dn") || "Torrent " + hash.slice(0, 12);
}

function renderJob(job) {
  const el = rowFor(job);
  // a torrent being downloaded by the debrid service waits in the queue
  // between two looks: not an error
  const tor = !FINAL.has(job.state) && job.state !== "paused" && job.host === "torrent" ? job.torrent || { status: "metadata", progress: 0 } : null;
  const retrying = job.state === "queued" && !!job.error_kind && job.error_kind !== "torrent";
  const size = tor ? tor.size || job.size || 0 : job.size || 0;
  const done = tor ? Math.round(size * tor.progress / 100) : job.bytes_done || 0;
  const showProgress = tor ? tor.status !== "select" && tor.status !== "metadata"
    : ACTIVE.has(job.state) || ((job.state === "queued" || job.state === "paused") && done > 0 && size > 0);

  el.dataset.state = job.state;
  el.classList.toggle("is-retrying", retrying);
  el.classList.toggle("has-progress", showProgress);
  el.classList.toggle("has-error", !!job.error_kind && (job.state === "failed" || retrying));
  el.classList.toggle("is-torrent", !!tor);
  el.classList.toggle("can-retry", FINAL.has(job.state));
  const retry = $(".job-retry", el);
  const again = job.state === "done";
  retry.title = again ? t("jobs.redownload") : t("jobs.retry");
  retry.setAttribute("aria-label", retry.title);
  el.classList.toggle("can-get", job.state === "browser" && isMine(job));
  el.classList.toggle("can-cancel", !FINAL.has(job.state));
  // a pause keeps the partial file; not while the page receives the file, nor
  // while it is being completed
  el.classList.toggle("can-pause", (job.state === "queued" || job.state === "unrestricting" || job.state === "transferring") && job.id > 0);
  el.classList.toggle("can-resume", job.state === "paused");
  el.classList.toggle("can-remove", FINAL.has(job.state));
  // taken off the list: shown faded, it can only come back
  el.classList.toggle("is-ghost", !!job.trash);
  el.classList.toggle("can-restore", !!job.trash);
  if (job.trash) el.classList.remove("can-get", "can-retry", "can-cancel", "can-remove", "can-pause", "can-resume");

  $(".job-icon use", el).setAttribute("href", "#" + (tor ? "i-magnet" : retrying ? "i-retry" : STATE_ICON[job.state] || "i-clock"));
  const name = $(".job-name", el);
  name.textContent = job.name || magnetName(job.url) || job.url;
  name.title = job.url;

  let badge = STATE_LABEL[job.state] || job.state;
  if (tor) badge = TORRENT_LABEL[tor.status] || tor.status;
  if (retrying && job.retry_at) badge = t("jobs.badge.retry_at", { time: fmtClock(job.retry_at) });
  if (retrying && job.error_kind === "offline") badge = t("jobs.badge.wait_dest");
  if (retrying && job.error_kind === "browser") badge = t("jobs.badge.wait_browser");
  if (retrying && job.error_kind === "account_busy") {
    // the services waited for, by name when the user sees them
    const names = (job.error_msg || "").split(", ").map((id) => state.plugins[id]).filter(Boolean);
    badge = names.length ? t("jobs.badge.wait_services", { names: names.join(", ") }) : t("jobs.badge.wait_debrid");
  }
  $(".job-badge", el).textContent = badge;
  // what the client does with the archive: an extra tag
  const unpack = $(".job-unpack", el);
  const un = job.state === "done" && !job.trash ? job.unpack || "" : "";
  unpack.hidden = !un;
  unpack.dataset.unpack = un;
  unpack.textContent = un ? UNPACK_LABEL[un] || un : "";
  unpack.title = un === "failed" ? (job.unpack_error === "password protected" ? t("files.unpack.password") : job.unpack_error || "") : "";

  // the original link, before unrestriction, last of the line: its address
  // in the tooltip. A magnet link shows its hash only, its trackers are long.
  const link = $(".job-link", el);
  link.href = /^https?:\/\//.test(job.url) ? job.url : "#";
  link.title = job.host === "torrent" ? job.url.replace(/&.*$/, "") : job.url;

  // the date first
  const meta = [];
  if (FINAL.has(job.state) && job.finished_at) meta.push(fmtWhen(job.finished_at));
  if (state.view === "all" && state.me && job.user_id !== state.me.id) meta.push(userName(job.user_id));
  if (size) meta.push(fmtBytes(size));
  if (job.plugin) meta.push(state.plugins[job.plugin] || job.plugin);
  if (job.state === "done") {
    if (job.started_at && job.finished_at) {
      const secs = (new Date(job.finished_at) - new Date(job.started_at)) / 1000;
      if (secs >= 1) {
        meta.push(t("jobs.took", { time: fmtDuration(secs) }));
        // rate measured during the transfer; without it, from the times of
        // the job, whole seconds, too coarse under a few seconds
        if (job.avg_speed > 0) meta.push(fmtSpeed(job.avg_speed));
        else if (size > 0 && secs >= 3) meta.push(fmtSpeed(size / secs));
      }
    }
  } else if (!FINAL.has(job.state) && job.attempts > 1 && !tor) {
    meta.push(t("jobs.attempt", { num: job.attempts }));
  }
  const info = meta.filter(Boolean).join(SEP);
  $(".job-info", el).textContent = info;
  $(".job-sep", el).textContent = info ? SEP : "";

  if (showProgress) {
    const bar = $(".job-bar", el);
    const ratio = size > 0 ? Math.min(1, done / size) : 0;
    if (size > 0) bar.value = ratio; else bar.removeAttribute("value");
    // large bar: the background of the row fills up
    el.style.setProperty("--fill", ratio);
    el.classList.toggle("has-ratio", size > 0);
    const stats = [];
    if (tor) {
      // progress of the debrid service, its speed and its sources
      bar.value = tor.progress / 100;
      el.style.setProperty("--fill", tor.progress / 100);
      el.classList.add("has-ratio");
      stats.push(t("jobs.percent", { pct: nf0.format(Math.floor(tor.progress)) }));
      if (tor.speed > 0) stats.push(fmtSpeed(tor.speed));
      if (tor.seeders > 0) stats.push(t("jobs.sources", { n: tor.seeders }));
    } else {
      if (size > 0) stats.push(t("jobs.percent", { pct: nf0.format(Math.floor(ratio * 100)) }));
      stats.push(fmtBytes(done));
      if (ACTIVE.has(job.state) && job.speed > 0) {
        stats.push(fmtSpeed(job.speed));
        if (size > done) stats.push(fmtDuration((size - done) / job.speed));
      }
    }
    $(".job-stats", el).textContent = stats.join(SEP);
  }

  if (job.error_kind && !tor) {
    $(".job-error", el).textContent = errorText(job.error_kind, job.error_msg, job.retry_at);
    $(".job-error", el).title = job.error_msg || "";
  } else {
    $(".job-error", el).textContent = "";
    $(".job-error", el).title = "";
  }
}

/* -- Tracking tiles -------------------------------------------------------- */
// The tab "Suivi" shows a tile per tracked title: the title, its last number below.

const NUMBER_RE = /(^|[^a-z0-9])s(\d{1,4})(?:e|ep)(\d{1,5})(?=[^0-9]|$)/i;

// trackOf splits a name into its title and its number (S02E05)
function trackOf(job) {
  const base = (job.name || "").replace(/^.*\//, "");
  const m = NUMBER_RE.exec(base);
  if (!m) return { title: base, number: "" };
  const title = base.slice(0, m.index + m[1].length).replace(/[._\-\[\]()]+/g, " ").replace(/\s+/g, " ").trim();
  const pad = (n) => String(Number(n)).padStart(2, "0");
  return { title: title || base, number: "S" + pad(m[2]) + "E" + pad(m[3]) };
}

function renderTile(job) {
  let el = state.tiles.get(job.id);
  if (!el) {
    el = document.createElement("div");
    el.className = "tile";
    el.dataset.id = job.id;
    for (const c of ["tile-title", "tile-ep", "tile-meta"]) {
      const d = document.createElement("div");
      d.className = c;
      el.append(d);
    }
    state.tiles.set(job.id, el);
  }
  const s = trackOf(job);
  const group = state.groups && state.groups.get(job.id) || {};
  el.dataset.state = job.state;
  $(".tile-title", el).textContent = s.title;
  $(".tile-ep", el).textContent = s.number;
  const size = job.size || 0;
  const active = !FINAL.has(job.state);
  const ratio = active && size > 0 ? Math.min(1, (job.bytes_done || 0) / size) : 0;
  el.style.setProperty("--fill", ratio);
  el.classList.toggle("has-ratio", ratio > 0);
  // the date of the last download of the title, the order of the tiles
  const when = group.tracked_at || job.finished_at;
  $(".tile-meta", el).textContent = job.state === "done" && when ? fmtWhen(when)
    : active && ratio > 0 ? t("jobs.percent", { pct: nf0.format(Math.floor(ratio * 100)) })
    : STATE_LABEL[job.state] || job.state;

  // the last downloads of the other numbers, in the tooltip
  const recent = group.recent || [];
  el.title = recent.length ? [t("jobs.tile_recent")].concat(recent.map((f) => trackOf(f).number + "  "
    + (f.state === "done" && f.finished_at ? fmtWhen(f.finished_at) : STATE_LABEL[f.state] || f.state))).join("\n") : "";
  return el;
}

// display order: running, then queue (oldest first), then history (newest first)
function rank(j) {
  if (ACTIVE.has(j.state)) return 0;
  if (j.state === "queued" || j.state === "paused") return 1;
  return 2;
}

function sortJobs(a, b) {
  const ra = rank(a), rb = rank(b);
  if (ra !== rb) return ra - rb;
  if (ra === 2) return (b.finished_at || "").localeCompare(a.finished_at || "") || b.id - a.id;
  return a.id - b.id;
}

// the text of the empty list, as the page has it (the admin changes it)
let emptyText = $("#empty-text").innerHTML;

function renderList() {
  let jobs = [...state.jobs.values()].sort(sortJobs);
  // the home page shows only the last finished jobs, the hidden ones counted:
  // drop the older ones
  const keep = Number(pref("history"));
  let finished = 0;
  jobs = jobs.filter((j) => {
    if (rank(j) < 2 || ++finished <= keep) return true;
    state.jobs.delete(j.id);
    state.rows.delete(j.id);
    return false;
  }).filter((j) => !j.hidden);
  const trash = state.filter === "hidden";
  const groups = state.filter === "groups";
  // a tracked title: its last number, live when the page has it, the titles in
  // the order of their last download, as the server gives them
  const visible = trash ? [...state.trash.values()]
    : groups ? [...(state.groups || new Map()).values()].map((j) => state.jobs.get(j.id) || j)
    : jobs.filter(FILTERS[state.filter]);
  list.classList.toggle("is-groups", groups);
  const shown = lettersFilter(visible);
  const wanted = shown.map((j) => groups ? renderTile(j) : rowFor(j));

  // keep existing nodes in place when possible (no flicker)
  wanted.forEach((el, i) => {
    if (list.children[i] !== el) list.insertBefore(el, list.children[i] || null);
  });
  while (list.children.length > wanted.length) list.lastElementChild.remove();

  for (const [key, fn] of Object.entries(FILTERS)) {
    const n = jobs.filter(fn).length;
    const c = $(`[data-count="${key}"]`);
    c.textContent = key === "all" || n === 0 ? "" : n;
  }
  $('[data-count="hidden"]').textContent = trash && state.trash.size ? state.trash.size : "";
  $('[data-count="groups"]').textContent = state.groups && state.groups.size ? state.groups.size : "";
  // the groups not read yet: nothing to say before
  $("#empty").hidden = shown.length > 0 || (groups && !state.groups);
  const picked = visible.length > 0;
  $("#empty-title").textContent = picked ? t("jobs.empty.pick_title") : trash ? t("jobs.empty.trash_title") : groups ? t("jobs.empty.groups_title") : t("jobs.empty.title");
  if (picked) $("#empty-text").textContent = t("jobs.empty.pick_text");
  else if (trash) $("#empty-text").textContent = t("jobs.empty.trash_text");
  else if (groups) $("#empty-text").textContent = t("jobs.empty.groups_text");
  else $("#empty-text").innerHTML = emptyText;
  const clearable = (state.filter === "done" || state.filter === "failed") && shown.length > 0 && !state.pick;
  $("#clear-btn").hidden = !clearable;
}

/* -- Search with the mouse ------------------------------------------------- */
// The letters clicked one after the other find the downloads with a word
// starting so; only the letters that still find one can be clicked.

const LETTER_KEYS = "abcdefghijklmnopqrstuvwxyz0123456789 ";

// lettersText: the name of a job in lower case, without accents, its words
// apart by one space
function lettersText(job) {
  return (job.name || magnetName(job.url) || job.url || "").toLowerCase().normalize("NFD")
    .replace(/[\u0300-\u036f]/g, "").replace(/[^a-z0-9]+/g, " ").trim();
}

// lettersFilter keeps the jobs the search finds and offers the next letters
function lettersFilter(jobs) {
  const q = state.pick;
  const next = new Set();
  const out = jobs.filter((j) => {
    const s = " " + lettersText(j) + " ";
    let i = s.indexOf(" " + q);
    if (i < 0) return false;
    for (; i >= 0; i = s.indexOf(" " + q, i + 1)) {
      const c = s[i + 1 + q.length];
      // a space only before another word
      if (c !== " " || i + 2 + q.length < s.length) next.add(c);
    }
    return true;
  });
  renderLetters(next);
  return out;
}

function renderLetters(next) {
  const box = $("#pick");
  if (box.hidden) return;
  const keys = $("#pick-keys");
  if (!keys.children.length) {
    for (const k of LETTER_KEYS) {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "pick-key" + (k === " " ? " is-space" : "");
      b.dataset.key = k;
      b.textContent = k === " " ? t("ui.pick.space") : k.toUpperCase();
      keys.append(b);
    }
  }
  // a space at the end of the search, or two in a row, finds nothing new
  const q = state.pick;
  for (const b of keys.children) {
    const k = b.dataset.key;
    b.disabled = !next.has(k) || (k === " " && (q === "" || q.endsWith(" ")));
  }
  const query = $("#pick-query");
  query.textContent = q ? q.toUpperCase() : t("ui.pick.hint");
  query.classList.toggle("is-empty", !q);
  $("#pick-back").disabled = !q;
  $("#pick-clear").disabled = !q;
}

function setLetters(q) {
  state.pick = q;
  renderList();
}

$("#pick-btn").addEventListener("click", () => {
  const box = $("#pick");
  box.hidden = !box.hidden;
  $("#pick-btn").setAttribute("aria-expanded", String(!box.hidden));
  $("#pick-btn").classList.toggle("is-on", !box.hidden);
  // closed, the search goes with it
  if (box.hidden) state.pick = "";
  renderList();
});
$("#pick-keys").addEventListener("click", (e) => {
  const b = e.target.closest(".pick-key");
  if (b && !b.disabled) setLetters(state.pick + b.dataset.key);
});
$("#pick-back").addEventListener("click", () => setLetters(state.pick.slice(0, -1)));
$("#pick-clear").addEventListener("click", () => setLetters(""));

function upsert(job) {
  const prev = state.jobs.get(job.id);
  job.hidden = !!job.hidden;
  // the state of a torrent is sent only while the service downloads it
  if (prev && !job.torrent) delete prev.torrent;
  state.jobs.set(job.id, prev ? Object.assign(prev, job) : job);
  renderJob(state.jobs.get(job.id));
}

async function loadJobs() {
  try {
    const q = viewQuery();
    const jobs = await api("GET", "api/jobs?history=" + pref("history") + (q ? "&" + q : ""));
    const ids = new Set(jobs.map((j) => j.id));
    for (const id of [...state.jobs.keys()]) {
      if (!ids.has(id)) { state.jobs.delete(id); state.rows.delete(id); }
    }
    jobs.forEach((j) => { state.jobs.set(j.id, j); renderJob(j); });
    renderList();
  } catch (e) {
    toast(t("jobs.list_error", { error: e.message }), "bad");
  }
}

/* -- Actions -------------------------------------------------------------- */

async function retryJob(id) {
  const job = state.jobs.get(id);
  if (job && job.state === "done") {
    const ok = await ask({
      title: t("jobs.redownload_title"),
      text: redownloadText(job.name || job.url, state.me && state.me.on_exists),
      ok: t("jobs.redownload"),
      safe: true,
    });
    if (!ok) return;
  }
  try {
    upsert(await api("POST", `api/jobs/${id}/retry`));
    renderList();
  } catch (e) {
    // the file is still there and is not replaced: the job stays as it is
    if (e.kind === "exists") toast(EXISTS_TEXT + (job ? job.name || job.url : ""));
    else if (e.kind === "in_progress") toast(t("jobs.already_running", { name: job ? job.name || job.url : "" }), "bad");
    else toast(e.message, "bad");
  }
}

async function cancelJob(id) {
  const job = state.jobs.get(id);
  const ok = await ask({
    title: t("jobs.cancel.title"),
    text: (job && (job.name || job.url)) + "\n" + t("jobs.cancel.text"),
    ok: t("jobs.cancel.ok"),
    cancel: t("jobs.cancel.keep"),
  });
  if (!ok) return;
  try {
    upsert(await api("DELETE", `api/jobs/${id}`));
    renderList();
  } catch (e) {
    toast(e.message, "bad");
  }
}

// pauseJob pauses a job (on) or resumes it
async function pauseJob(id, on) {
  try {
    upsert(await api("POST", `api/jobs/${id}/${on ? "pause" : "resume"}`));
    renderList();
  } catch (e) {
    toast(e.message, "bad");
  }
}

async function removeJob(id) {
  try {
    await api("DELETE", `api/jobs/${id}`);
    dropJob(id);
  } catch (e) {
    toast(e.message, "bad");
  }
}

function dropJob(id) {
  // a hidden finished job still counts in the history kept on the page
  const job = state.jobs.get(id);
  if (job && FINAL.has(job.state)) job.hidden = true;
  else state.jobs.delete(id);
  const el = state.rows.get(id);
  if (el) el.remove();
  state.rows.delete(id);
  renderList();
}

// loadGroups reads the last number of each tracked title, for their tab
let groupsTimer = 0;
async function loadGroups() {
  clearTimeout(groupsTimer);
  try {
    const q = viewQuery();
    // from the downloads of the weeks the user wants
    const jobs = await api("GET", "api/jobs?groups=1&weeks=" + pref("tracking") + (q ? "&" + q : ""));
    state.groups = new Map(jobs.map((j) => [j.id, j]));
    state.groups.forEach((j) => { if (!state.jobs.has(j.id)) renderJob(j); });
  } catch (e) {
    toast(t("jobs.list_error", { error: e.message }), "bad");
  }
  renderList();
}

function loadGroupsSoon() {
  clearTimeout(groupsTimer);
  groupsTimer = setTimeout(loadGroups, 1000);
}

// loadTrash reads the jobs taken off the list, for their tab
async function loadTrash() {
  try {
    const q = viewQuery();
    const jobs = await api("GET", "api/jobs?hidden=1" + (q ? "&" + q : ""));
    state.trash = new Map(jobs.map((j) => [j.id, Object.assign(j, { trash: true })]));
    for (const id of [...state.trashRows.keys()]) if (!state.trash.has(id)) state.trashRows.delete(id);
    state.trash.forEach((j) => renderJob(j));
  } catch (e) {
    toast(t("jobs.list_error", { error: e.message }), "bad");
  }
  renderList();
}

async function restoreJob(id) {
  try {
    const job = await api("POST", `api/jobs/${id}/unhide`);
    state.trash.delete(id);
    const el = state.trashRows.get(id);
    if (el) el.remove();
    state.trashRows.delete(id);
    // back in the list, unless older than the history the page keeps
    const prev = state.jobs.get(id);
    if (prev) prev.hidden = false;
    else upsert(job);
    renderList();
    toast(t("jobs.restored"), "ok");
  } catch (e) {
    toast(e.message, "bad");
  }
}

async function clearVisible() {
  const jobs = [...state.jobs.values()].filter(FILTERS[state.filter]).filter((j) => FINAL.has(j.state) && !j.hidden);
  if (!jobs.length) return;
  const ok = await ask({
    title: t("jobs.clear.title"),
    text: t("jobs.clear.text", { n: jobs.length }),
    ok: t("jobs.clear.ok"),
  });
  if (!ok) return;
  for (const j of jobs) {
    try { await api("DELETE", `api/jobs/${j.id}`); dropJob(j.id); } catch (e) { /* next */ }
  }
}

/* -- Add links ------------------------------------------------------------ */

const LINK_RE = /(?:https?:\/\/|magnet:\?)[^\s<>"'`]+/gi;

function findLinks(text) {
  const out = [];
  for (const m of text.match(LINK_RE) || []) {
    const l = m.replace(/[),.;]+$/, "");
    if (!state.torrents && /^magnet:/i.test(l)) continue;
    if (!out.includes(l)) out.push(l);
  }
  return out;
}

const addDlg = $("#add-dlg");
const addText = $("#add-links");
// .torrent files to send: {name, data (base64)}
let addTorrents = [];
const TORRENT_MAX = 4 << 20;

function updateAddHint() {
  const n = findLinks(addText.value).length;
  const nt = addTorrents.length;
  const parts = [];
  if (n) parts.push(t("jobs.add.links", { n }));
  if (nt) parts.push(t("jobs.add.torrents", { n: nt }));
  $("#add-hint").textContent = parts.length ? parts.join(", ") : t("jobs.add.no_links");
  $("#add-submit").disabled = n + nt === 0;
  const box = $("#add-files");
  box.replaceChildren(...addTorrents.map((f, i) => {
    const li = document.createElement("li");
    const label = document.createElement("span");
    label.textContent = f.name;
    const x = document.createElement("button");
    x.type = "button";
    x.className = "btn-icon";
    x.title = t("jobs.add.remove");
    x.setAttribute("aria-label", t("jobs.add.remove_name", { name: f.name }));
    x.innerHTML = '<svg><use href="#i-x"/></svg>';
    x.addEventListener("click", () => { addTorrents.splice(i, 1); updateAddHint(); });
    li.append(label, x);
    return li;
  }));
  box.hidden = !nt;
}

function openAdd(text) {
  addText.value = text || "";
  addTorrents = [];
  updateAddHint();
  addDlg.showModal();
  addText.focus();
}

function toBase64(buf) {
  const b = new Uint8Array(buf);
  let s = "";
  for (let i = 0; i < b.length; i += 0x8000) s += String.fromCharCode.apply(null, b.subarray(i, i + 0x8000));
  return btoa(s);
}

// addTorrentFiles reads the .torrent files chosen or dropped.
async function addTorrentFiles(files) {
  for (const f of files) {
    if (!/\.torrent$/i.test(f.name) && f.type !== "application/x-bittorrent") {
      toast(t("jobs.add.not_torrent", { name: f.name }), "bad");
      continue;
    }
    if (f.size > TORRENT_MAX) {
      toast(t("jobs.add.too_big", { name: f.name }), "bad");
      continue;
    }
    if (addTorrents.some((x) => x.name === f.name && x.size === f.size)) continue;
    addTorrents.push({ name: f.name, size: f.size, data: toBase64(await f.arrayBuffer()) });
  }
  updateAddHint();
}

async function submitAdd() {
  const links = findLinks(addText.value);
  if (!links.length && !addTorrents.length) return;
  $("#add-submit").disabled = true;
  try {
    const torrents = addTorrents.map((x) => ({ name: x.name, data: x.data }));
    const res = await api("POST", "api/jobs", { urls: links, torrents });
    // new jobs are the admin's own: show them if another user's list is open
    if (state.view && state.view !== "all") setView("");
    else { res.jobs.forEach(upsert); renderList(); }
    addTorrents = [];
    addDlg.close();
    const n = res.jobs.length;
    if (n) toast(t("jobs.added", { n }), "ok");
    const active = res.active || [];
    if (active.length === 1) toast(t("jobs.already_running", { name: active[0] }), "bad");
    else if (active.length) toast(t("jobs.add.already_running_n", { n: active.length }), "bad");
    if (res.invalid.length) toast(t("jobs.add.ignored", { n: res.invalid.length }), "bad");
  } catch (e) {
    toast(e.message, "bad");
  } finally {
    updateAddHint();
  }
}

$("#add-file-btn").addEventListener("click", () => $("#add-file").click());
$("#add-file").addEventListener("change", async (e) => {
  await addTorrentFiles([...e.target.files]);
  e.target.value = "";
});

// .torrent files dropped anywhere in the page open the dialog
function draggedFiles(e) {
  return e.dataTransfer && [...e.dataTransfer.types].includes("Files") && !isAdmin() && state.torrents;
}
document.addEventListener("dragover", (e) => {
  if (!draggedFiles(e)) return;
  e.preventDefault();
  e.dataTransfer.dropEffect = "copy";
});
document.addEventListener("drop", async (e) => {
  if (!draggedFiles(e)) return;
  e.preventDefault();
  if (!addDlg.open) openAdd("");
  await addTorrentFiles([...e.dataTransfer.files]);
});

addText.addEventListener("input", updateAddHint);
addText.addEventListener("keydown", (e) => {
  if (e.key === "Enter" && (e.ctrlKey || e.metaKey)) { e.preventDefault(); submitAdd(); }
});
$("#add-form").addEventListener("submit", (e) => { e.preventDefault(); submitAdd(); });
$("#add-btn").addEventListener("click", () => openAdd(""));

// links pasted anywhere in the page open the dialog
document.addEventListener("paste", (e) => {
  if (e.target.closest("textarea, input") || addDlg.open || isAdmin()) return;
  const text = e.clipboardData.getData("text");
  if (findLinks(text).length) {
    e.preventDefault();
    openAdd(text);
  }
});

/* -- Tabs ----------------------------------------------------------------- */

// without a scrollbar, the wheel scrolls the tabs that overflow
$("#tabs").addEventListener("wheel", (e) => {
  const bar = e.currentTarget;
  if (bar.scrollWidth <= bar.clientWidth || Math.abs(e.deltaX) > Math.abs(e.deltaY)) return;
  e.preventDefault();
  bar.scrollLeft += e.deltaY;
}, { passive: false });

$("#tabs").addEventListener("click", (e) => {
  const tab = e.target.closest(".tab");
  if (!tab) return;
  state.filter = tab.dataset.filter;
  $$(".tab").forEach((x) => x.classList.toggle("is-active", x === tab));
  renderList();
  if (state.filter === "hidden") loadTrash();
  if (state.filter === "groups") loadGroups();
});

$("#clear-btn").addEventListener("click", clearVisible);

/* -- Rate graph ----------------------------------------------------------- */

const canvas = $("#rate-graph");

function drawRate() {
  // sharp at any zoom of the page
  const dpr = (window.devicePixelRatio || 1) * pageZoom();
  const w = canvas.clientWidth, h = canvas.clientHeight;
  if (!w || !h) return;
  if (canvas.width !== w * dpr) { canvas.width = w * dpr; canvas.height = h * dpr; }
  const ctx = canvas.getContext("2d");
  ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
  ctx.clearRect(0, 0, w, h);

  // read on the canvas: a theme may give the top bar its own colors
  const css = getComputedStyle(canvas);
  const color = css.getPropertyValue("--progress-down").trim() || "#2563eb";
  const track = css.getPropertyValue("--progress-track").trim() || "#ddd";
  const pts = state.rate;
  const max = Math.max(...pts, 1);
  const step = w / (pts.length - 1);
  const y = (v) => h - 2 - (v / max) * (h - 6);

  ctx.strokeStyle = track;
  ctx.lineWidth = 1;
  ctx.beginPath();
  ctx.moveTo(0, h - 1.5);
  ctx.lineTo(w, h - 1.5);
  ctx.stroke();

  ctx.beginPath();
  pts.forEach((v, i) => (i ? ctx.lineTo(i * step, y(v)) : ctx.moveTo(0, y(v))));
  ctx.lineTo(w, h);
  ctx.lineTo(0, h);
  ctx.closePath();
  const grad = ctx.createLinearGradient(0, 0, 0, h);
  grad.addColorStop(0, color + "55");
  grad.addColorStop(1, color + "05");
  ctx.fillStyle = color.startsWith("#") && color.length === 7 ? grad : color;
  ctx.globalAlpha = color.startsWith("#") && color.length === 7 ? 1 : 0.15;
  ctx.fill();
  ctx.globalAlpha = 1;

  ctx.beginPath();
  pts.forEach((v, i) => (i ? ctx.lineTo(i * step, y(v)) : ctx.moveTo(0, y(v))));
  ctx.strokeStyle = color;
  ctx.lineWidth = 1.6;
  ctx.lineJoin = "round";
  ctx.stroke();
}

// the top bar keeps one unit, so that the figure does not jump
function renderRate() {
  const bits = pref("speed") === "bits";
  const v = bits ? state.totalSpeed * 8 / 1048576 : state.totalSpeed / 1048576;
  $("#rate-value").textContent = v >= 100 ? nf0.format(v) : nf1.format(v);
  $("#rate-unit").textContent = bits ? "Mbit/s" : t("jobs.mb_s");
}

function tickRate() {
  if (Date.now() - state.lastProgress > 2500) state.totalSpeed = 0;
  state.rate.push(state.totalSpeed);
  state.rate.shift();
  renderRate();
  drawRate();
}

setInterval(tickRate, 1000);
window.addEventListener("resize", drawRate);

/* -- Live events ---------------------------------------------------------- */

let es = null;
let linkTimer = 0;

function connect() {
  const q = viewQuery();
  es = new EventSource("events" + (q ? "?" + q : ""));
  const flag = $("#link-state");
  es.onopen = () => {
    clearTimeout(linkTimer);
    flag.hidden = true;
    loadJobs();
    if (state.filter === "groups") loadGroupsSoon();
    // the opening of the page: the state the server already has will do
    loadDestsSoon(0, true);
  };
  es.onerror = () => {
    // a short cut (restart of the server) is not worth a message
    clearTimeout(linkTimer);
    linkTimer = setTimeout(() => { flag.hidden = es.readyState === EventSource.OPEN; }, 4000);
    // the stream is refused once the session has ended
    api("GET", "api/me").catch(() => {});
  };
  es.addEventListener("job", (e) => {
    const job = JSON.parse(e.data);
    upsert(job);
    // finished, or back in the queue (no page took it in time): a new frame
    // next time
    if (FINAL.has(job.state) || job.state === "queued") dropDirect(job.id, job.state === "queued");
    renderList();
    // a finished file changes the free space
    if (job.state === "done") loadDestsSoon(2000);
    if (FINAL.has(job.state) && !isAdmin()) loadQuotaSoon();
    // a new number, or one that ends, may change the groups
    if (state.filter === "groups" && (FINAL.has(job.state) || !state.groups || !state.groups.has(job.id))) loadGroupsSoon();
  });
  es.addEventListener("destinations", () => loadDestsSoon());
  es.addEventListener("alerts", (e) => showAlerts(JSON.parse(e.data)));
  es.addEventListener("accounts", () => loadAccountsSoon());
  es.addEventListener("users", () => {
    // a user may have been allowed to see his accounts, or no longer
    if (isAdmin()) loadUsersSoon();
    else {
      loadAccountsSoon();
      // the admin may have changed the limits
      loadQuotaSoon();
    }
  });
  es.addEventListener("removed", (e) => {
    dropJob(JSON.parse(e.data).id);
  });
  es.addEventListener("progress", (e) => {
    const live = JSON.parse(e.data);
    let total = 0;
    for (const [id, l] of Object.entries(live)) {
      total += l.speed || 0;
      const job = state.jobs.get(Number(id));
      if (!job) continue;
      job.state = l.state;
      if (l.state === "browser") fetchDirect(job.id, false);
      job.bytes_done = l.bytes_done;
      job.speed = l.speed;
      if (l.size > 0) job.size = l.size;
      renderJob(job);
    }
    state.totalSpeed = total + fakeSpeed();
    state.lastProgress = Date.now();
  });
}

/* -- Pretend download ----------------------------------------------------- */
// The address /fake shows a pretend download of 5 seconds, in this page
// only: the list, the rate and its graph move as for a real one. Nothing
// goes to the server; the next reload of the list drops it.

const fake = { speeds: new Map() };
const fakeSpeed = () => [...fake.speeds.values()].reduce((a, b) => a + b, 0);

// fakeDownload runs pretend download n at a rate in bytes per second
function fakeDownload(n, rate) {
  const dur = 5000, t0 = Date.now(), size = Math.round(rate * dur / 1000);
  const now = () => new Date().toISOString();
  const name = n ? "demo-" + n + ".mkv" : "demo.mkv";
  const job = {
    id: -(t0 * 100 + n), user_id: state.me ? state.me.id : 0, url: "https://example.com/" + name, host: "example.com",
    name, state: "transferring", size, bytes_done: 0, attempts: 1,
    created_at: now(), updated_at: now(), started_at: now(),
  };
  let last = 0;
  const step = () => {
    const k = Math.min(1, (Date.now() - t0) / dur);
    // a little unsteady, as a real transfer
    const done = Math.round(size * (k - Math.sin(k * Math.PI * (3 + n)) * 0.02 * (1 - k)));
    const speed = k < 1 ? Math.max(0, (done - last) * 4) : 0;
    last = done;
    fake.speeds.set(job.id, speed);
    Object.assign(job, { bytes_done: k < 1 ? done : size, speed, updated_at: now() });
    if (k >= 1) {
      Object.assign(job, { state: "done", finished_at: now(), avg_speed: Math.round(rate) });
      fake.speeds.delete(job.id);
      clearInterval(timer);
    }
    upsert(Object.assign({}, job));
    renderList();
    state.totalSpeed = fakeSpeed();
    state.lastProgress = Date.now();
  };
  const timer = setInterval(step, 250);
  step();
}

// fakeDownloads starts count pretend downloads at once, each at its own rate
function fakeDownloads(count) {
  const mb = 1048576;
  for (let i = 0; i < count; i++) {
    // from about 15 to 120 MB/s, spread out
    const rate = (15 + 105 * (count > 1 ? i / (count - 1) : 0.75) * (0.85 + Math.random() * 0.3)) * mb;
    fakeDownload(count > 1 ? i + 1 : 0, rate);
  }
}

/* -- Direct Download ------------------------------------------------------ */
// A job of a user whose destination is Direct Download waits, once its link
// is ready, for his page to ask for the file: the page starts the download
// at once, in a hidden frame (an error answer stays invisible there). The
// button of the row starts it again by hand, if the browser blocked it.

const directFrames = new Map(); // job id -> frame

function isMine(job) {
  return !!state.me && job.user_id === state.me.id && !isAdmin();
}

function fetchDirect(id, byHand) {
  const job = state.jobs.get(id);
  if (!job || !isMine(job)) return;
  if (directFrames.has(id) && !byHand) return;
  const url = `api/jobs/${id}/stream`;
  if (byHand) {
    const a = document.createElement("a");
    a.href = url;
    a.download = "";
    document.body.append(a);
    a.click();
    a.remove();
    return;
  }
  const f = document.createElement("iframe");
  f.hidden = true;
  f.src = url;
  document.body.append(f);
  directFrames.set(id, f);
}

// the frame of a finished job goes, a little later: the download is the
// browser's by then
function dropDirect(id, now) {
  const f = directFrames.get(id);
  if (!f) return;
  directFrames.delete(id);
  if (now) f.remove();
  else setTimeout(() => f.remove(), 60000);
}

/* -- Whose jobs (admin) ---------------------------------------------------- */

const viewSel = $("#view-user");

function viewQuery() {
  return state.view ? "user=" + state.view : "";
}

function userName(id) {
  const u = state.users.find((x) => x.id === id);
  return u ? u.name : t("jobs.user_n", { id });
}

function setView(v) {
  v = String(v || "");
  if (v === state.view) return;
  state.view = v;
  if (v) localStorage.setItem(local("wdd-view"), v); else localStorage.removeItem(local("wdd-view"));
  viewSel.value = v;
  state.jobs.clear();
  state.rows.clear();
  state.groups = null;
  list.replaceChildren();
  renderList();
  if (es) es.close();
  connect();
}

function renderViewSelect() {
  // the admin does not download: he sees the jobs of all users, or of one
  const others = state.users.filter((u) => u.role !== "admin");
  $("#view-user-box").hidden = false;
  const opts = [["all", t("jobs.all_users")]];
  others.forEach((u) => opts.push([String(u.id), u.name]));
  viewSel.replaceChildren(...opts.map(([v, label]) => {
    const o = document.createElement("option");
    o.value = v;
    o.textContent = label;
    return o;
  }));
  if (!opts.some(([v]) => v === state.view)) setView("all");
  viewSel.value = state.view;
  // owners are named in the list of all users
  if (state.view === "all") state.jobs.forEach((j) => renderJob(j));
}

viewSel.addEventListener("change", () => setView(viewSel.value));

function loadUsersSoon(ms) {
  clearTimeout(usersTimer);
  usersTimer = setTimeout(loadUsers, ms || 400);
}

// rate unit of the form, after the display preference
function rateUnit() {
  return pref("speed") === "bits" ? { label: "Mbit/s", bytes: 131072 } : { label: t("jobs.mb_s"), bytes: 1048576 };
}

function userDestName(u) {
  const dests = state.dests || [];
  const d = u.destination_id && dests.find((x) => x.id === u.destination_id);
  return d ? d.name : t("jobs.users.no_dest");
}

function usageText(used, quota) {
  return fmtBytes(used, true) + (quota > 0 ? " / " + fmtBytes(quota, true) : "");
}

function userLevel(u) {
  if (!u.enabled) return "idle";
  let level = "ok";
  for (const [used, quota] of [[u.usage_day, u.quota_day], [u.usage_month, u.quota_month]]) {
    if (quota <= 0) continue;
    if (used >= quota) return "bad";
    if (used >= quota * 0.8) level = "warn";
  }
  return level;
}

function renderUsers() {
  const list = $("#user-list");
  list.textContent = "";
  for (const u of state.users) {
    const admin = u.role === "admin";
    const el = userTpl.content.firstElementChild.cloneNode(true);
    el.classList.add("is-" + userLevel(u));
    $(".dest-name", el).textContent = u.name;
    $(".dest-kind", el).textContent = admin ? t("jobs.admin_role") : "";
    $(".badge-off", el).hidden = u.enabled;
    $(".user-nopw", el).hidden = u.has_password;

    const where = admin ? [t("jobs.users.admin_where")] : [userDestName(u)];
    if (!admin) {
      const names = u.accounts.map((id) => state.accounts.find((a) => a.id === id)).filter(Boolean).map(acctName);
      where.push(names.length ? names.join(", ") : t("jobs.users.no_debrid"));
    }
    $(".user-where", el).textContent = where.join(SEP);

    const limits = [
      t("jobs.users.usage_day", { usage: usageText(u.usage_day, u.quota_day) }),
      t("jobs.users.usage_month", { usage: usageText(u.usage_month, u.quota_month) }),
    ];
    if (u.rate_limit > 0) limits.push(t("jobs.users.rate_max", { rate: fmtSpeed(u.rate_limit) }));
    limits.push(t("jobs.users.max_jobs", { n: u.max_jobs || 1 }));
    const lim = $(".user-limits", el);
    lim.textContent = admin ? "" : limits.join(SEP);
    lim.classList.toggle("is-bad", userLevel(u) === "bad");
    lim.classList.toggle("is-warn", userLevel(u) === "warn");

    const sw = $(".user-enabled", el);
    sw.checked = u.enabled;
    sw.closest(".switch").hidden = admin;
    sw.addEventListener("change", () => setUserEnabled(u, sw.checked));
    $(".user-edit", el).addEventListener("click", () => openUserForm(u));
    const del = $(".user-delete", el);
    del.hidden = admin;
    del.addEventListener("click", () => deleteUser(u));
    list.append(el);
  }
}

async function setUserEnabled(u, enabled) {
  try {
    Object.assign(u, await api("PATCH", `api/users/${u.id}`, { enabled }));
    toast(enabled ? t("jobs.users.enabled", { name: u.name }) : t("jobs.users.disabled", { name: u.name }), "ok");
  } catch (e) {
    toast(userError(e), "bad");
  }
  renderUsers();
}

async function deleteUser(u) {
  const ok = await ask({
    title: t("jobs.users.delete_title"),
    text: u.name + "\n" + t("jobs.users.delete_text"),
    ok: t("common.delete"),
  });
  if (!ok) return;
  try {
    await api("DELETE", `api/users/${u.id}`);
    state.users = state.users.filter((x) => x.id !== u.id);
    renderUsers();
  } catch (e) {
    toast(userError(e), "bad");
  }
}

function numValue(input, unit) {
  const v = parseFloat(input.value.replace(",", "."));
  return v > 0 ? Math.round(v * unit) : 0;
}

function numText(bytes, unit) {
  return bytes > 0 ? String(Math.round((bytes / unit) * 100) / 100) : "";
}

function openUserForm(u) {
  userEditing = u || null;
  const admin = !!u && u.role === "admin";
  $("#user-form-title").textContent = u ? t("jobs.users.edit_title", { name: u.name }) : t("jobs.users.add_title");
  $("#user-submit").textContent = u ? t("common.save") : t("common.add");
  $("#user-name").value = u ? u.name : "";
  const pw = $("#user-password");
  pw.value = "";
  pw.required = !u;
  $("#user-password-help").textContent = !u
    ? PASSWORD_RULE
    : (u.has_password ? t("jobs.users.pw_keep") : t("jobs.users.pw_none")) + " " + PASSWORD_RULE;

  const sel = $("#user-dest");
  sel.textContent = "";
  const dests = state.dests || [];
  for (const d of dests) sel.append(new Option(d.name, String(d.id)));
  // a new user starts with the first destination
  const cur = u ? u.destination_id : dests.length ? dests[0].id : 0;
  if (!dests.some((d) => d.id === cur)) sel.prepend(new Option(t("jobs.users.dest_none"), "0"));
  sel.value = String(dests.some((d) => d.id === cur) ? cur : 0);

  const mj = $("#user-max-jobs");
  mj.textContent = "";
  for (let n = 1; n <= 10; n++) mj.append(new Option(String(n), String(n)));
  mj.value = String(u ? u.max_jobs || 1 : 1);

  const box = $("#user-accounts");
  box.textContent = "";
  for (const a of state.accounts) {
    const label = document.createElement("label");
    label.className = "check";
    const cb = document.createElement("input");
    cb.type = "checkbox";
    cb.value = String(a.id);
    cb.checked = u ? u.accounts.includes(a.id) : true;
    label.append(cb, " " + (a.enabled ? acctName(a) : t("jobs.users.acct_disabled", { name: acctName(a) })));
    box.append(label);
  }
  $("#user-accounts-empty").hidden = state.accounts.length > 0;

  const ru = rateUnit();
  $("#user-rate-unit").textContent = ru.label;
  $("#user-quota-day").value = numText(u ? u.quota_day : 0, GB);
  $("#user-quota-month").value = numText(u ? u.quota_month : 0, GB);
  $("#user-rate").value = numText(u ? u.rate_limit : 0, ru.bytes);
  $("#user-enabled-input").checked = u ? u.enabled : true;
  $("#user-show-accounts").checked = u ? u.show_accounts : false;
  $(".user-limited").hidden = admin;
  $("#user-admin-note").hidden = !admin;
  $("#user-error").hidden = true;
  userFormDlg.showModal();
  $("#user-name").focus();
}

async function submitUser() {
  const admin = !!userEditing && userEditing.role === "admin";
  const body = { name: $("#user-name").value };
  if ($("#user-password").value) body.password = $("#user-password").value;
  if (!admin) {
    body.destination_id = Number($("#user-dest").value);
    body.max_jobs = Number($("#user-max-jobs").value);
    body.accounts = $$("#user-accounts input:checked").map((cb) => Number(cb.value));
    body.quota_day = numValue($("#user-quota-day"), GB);
    body.quota_month = numValue($("#user-quota-month"), GB);
    body.rate_limit = numValue($("#user-rate"), rateUnit().bytes);
    body.enabled = $("#user-enabled-input").checked;
    body.show_accounts = $("#user-show-accounts").checked;
  }
  const btn = $("#user-submit");
  btn.disabled = true;
  $("#user-error").hidden = true;
  try {
    const res = userEditing
      ? await api("PATCH", `api/users/${userEditing.id}`, body)
      : await api("POST", "api/users", body);
    userFormDlg.close();
    toast(userEditing ? t("jobs.users.saved", { name: res.name }) : t("jobs.users.added", { name: res.name }), "ok");
    loadUsers();
  } catch (e) {
    const err = $("#user-error");
    err.textContent = userError(e);
    err.hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#user-add-btn").addEventListener("click", () => openUserForm());
$("#user-form").addEventListener("submit", (e) => { e.preventDefault(); submitUser(); });
