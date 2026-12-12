"use strict";

// the file browser of a destination, archiving, the state window of a pill

/* -- File browser of a destination ----------------------------------------- */

const filesPage = $("#files-page");
const FILE_SORTS = { name: "ascending", size: "descending", mtime: "descending" };
// sel: the files picked in the folder, by name; rows: the entries shown;
// last: the row of the last click, for Shift+click; age: the slider, in days
const fb = { dest: null, path: "", entries: [], error: "", loading: false, seq: 0, query: "", sort: "mtime", order: "descending",
  sel: new Set(), rows: [], last: -1, age: 0, busy: false };
const DAY = 86400;
try {
  const saved = JSON.parse(localGet("wdd-files-sort") || "null");
  if (saved && FILE_SORTS[saved.sort]) Object.assign(fb, { sort: saved.sort, order: saved.order === "ascending" ? "ascending" : "descending" });
} catch (e) { /* default order */ }

// the kind of a file by its extension, for its icon
const FILE_KINDS = {
  video: "mkv mp4 m4v avi mov wmv webm ts m2ts mts mpg mpeg flv vob ogv 3gp",
  audio: "mp3 flac aac m4a m4b ogg oga opus wav wma alac ape dts ac3 eac3 mka aiff",
  text: "txt nfo md log srt ass ssa sub idx vtt csv json xml ini cfg conf yml yaml nzb sfv md5 sha1 sha256",
  pdf: "pdf",
  image: "jpg jpeg png gif webp bmp tif tiff heic avif svg ico",
  archive: "zip rar 7z tar gz tgz bz2 xz zst iso",
};
const FILE_KIND = new Map(Object.entries(FILE_KINDS).flatMap(([k, list]) => list.split(" ").map((x) => [x, k])));
function fileKind(name) {
  const ext = (name.match(/\.([^./]+)$/) || [])[1];
  if (!ext) return "";
  const x = ext.toLowerCase();
  // the parts of a split archive: .r00, .001
  return FILE_KIND.get(x) || (/^(r\d\d|\d{3})$/.test(x) ? "archive" : "");
}

const fold = (s) => s.normalize("NFD").replace(/[\u0300-\u036f]/g, "").toLowerCase();
const fileDate = new Intl.DateTimeFormat(LOCALE, { dateStyle: "short", timeStyle: "short" });

// openFiles shows the browser of a destination, at path (its top by default)
// filesPath gives a folder of the destination as the server takes it, or
// "" (the top) for an address that goes up or around: no "." or "..", no
// empty name, no "\\" nor control character
function filesPath(p) {
  if (!p || p === "/" || p.length > 1000) return "";
  const parts = p.split("/");
  const bad = parts.some((s) => !s || s === "." || s === ".." || /[\\\u0000-\u001f\u007f]/.test(s));
  return bad ? "" : p;
}

function openFiles(d, path) {
  fb.dest = d;
  fb.path = filesPath(path);
  fb.query = "";
  fb.sel.clear();
  setFilesAge(0);
  arc.status = null;
  arc.seen.clear();
  renderArchive();
  loadArchive();
  $("#files-search").value = "";
  renderFilesHead();
  // a mouse goes to the search; a phone keeps its keyboard closed
  if (matchMedia("(pointer: fine)").matches) $("#files-search").focus();
  loadFiles();
}

// destLabel: the name shown for a destination; the user sees his own as
// "Fichiers", the admin the real names
function destLabel(d) {
  return isAdmin() ? d.name : t("files.dest_label");
}

function renderFilesHead() {
  const d = fb.dest;
  const st = d.status || {};
  $("#files-dot").className = "state-dot is-" + destLevel(d);
  $("#files-name").textContent = destLabel(d);
  $("#files-kind").textContent = KIND_LABEL[d.kind] || d.kind;
  // the gauge, with the text under it
  const box = $("#files-space");
  box.textContent = "";
  if (st.online && st.total > 0) {
    const bar = document.createElement("progress");
    bar.className = "job-bar";
    bar.max = 1;
    bar.value = 1 - st.free / st.total;
    box.append(bar);
  }
  const info = [destSpace(d)];
  if (st.online && d.kind === "agent" && d.since) info.push(t("files.agent_since", { when: fmtWhen(d.since) }));
  if (isAdmin() && d.kind === "agent" && d.remote) info.push(d.remote);
  if (isAdmin() && d.kind === "sftp" && d.config) info.push(d.config.user + "@" + d.config.host + ":" + d.config.dir);
  if (isAdmin() && d.kind === "smb" && d.config) info.push(smbPlace(d.config));
  if (isAdmin() && d.kind === "webdav" && d.config) info.push(webdavPlace(d.config));
  if (isAdmin() && d.kind === "ftp" && d.config) info.push(ftpPlace(d.config));
  if (isAdmin() && d.kind === "local") info.push(localPath(d.config));
  const line = document.createElement("div");
  line.textContent = info.filter(Boolean).join(SEP);
  const err = destErrorText(d);
  if (err) {
    const bad = document.createElement("span");
    bad.className = "is-bad";
    bad.textContent = (line.textContent ? SEP : "") + err;
    line.append(bad);
  }
  if (line.textContent) box.append(line);
}

async function loadFiles() {
  const seq = ++fb.seq;
  fb.loading = true;
  renderFiles();
  let entries = [], error = "";
  try {
    entries = await api("GET", `api/destinations/${fb.dest.id}/files?path=${encodeURIComponent(fb.path)}`);
  } catch (e) {
    error = (e.raw || e.message) === "no such directory" ? t("files.dir_gone") : e.message;
  }
  if (seq !== fb.seq) return;
  // the address keeps the folder, for a reload or a bookmark
  history.replaceState(null, "", fb.path ? "?path=" + encodeURIComponent(fb.path) : location.pathname);
  if (error && !(fb.dest.status || {}).online) error = destErrorText(fb.dest);
  Object.assign(fb, { entries, error, loading: false });
  // the picked files gone from the folder leave the selection
  const names = new Set(entries.filter(pickable).map((e) => e.name));
  for (const n of [...fb.sel]) if (!names.has(n)) fb.sel.delete(n);
  // the slider goes up to the age of the oldest file
  const now = Date.now() / 1000;
  const oldest = entries.reduce((m, e) => (!e.dir && e.mtime ? Math.max(m, Math.floor((now - e.mtime) / DAY)) : m), 0);
  $("#files-age").max = oldest;
  setFilesAge(Math.min(fb.age, oldest));
  renderFiles();
}

// a file that can be picked: neither a folder nor a download in progress
function pickable(e) {
  return !e.dir && !e.name.startsWith(".down-") && !e.name.endsWith(".part") && !archiving(e);
}

// ageMonths: an age past 60 days is told in months, else 0
const ageMonths = (days) => (days < 61 ? 0 : Math.floor(days / 30.44));

function setFilesAge(days) {
  fb.age = days;
  $("#files-age").value = days;
  const m = ageMonths(days);
  $("#files-age-out").textContent = !days ? t("files.age.all")
    : m ? t("files.age.months", { n: m }) : t("files.age.days", { n: days });
}

function goTo(path) {
  fb.path = filesPath(path);
  fb.query = "";
  fb.sel.clear();
  fb.last = -1;
  $("#files-search").value = "";
  loadFiles();
}

function sortedFiles() {
  const q = fold(fb.query.trim());
  // the slider keeps the files there for at least that many days; the
  // folders stay, to go into them
  const limit = Date.now() / 1000 - fb.age * DAY;
  const list = fb.entries.filter((e) => (!q || fold(e.name).includes(q))
    && (!fb.age || e.dir || (e.mtime && e.mtime <= limit)));
  const dir = fb.order === "ascending" ? 1 : -1;
  const byName = (a, b) => a.name.localeCompare(b.name, LOCALE, { numeric: true, sensitivity: "base" });
  list.sort((a, b) => {
    if (a.dir !== b.dir) return a.dir ? -1 : 1;
    let r;
    if (fb.sort === "size") r = a.dir ? 0 : a.size - b.size;
    else if (fb.sort === "mtime") r = a.mtime - b.mtime;
    else r = byName(a, b);
    return r ? r * dir : byName(a, b);
  });
  return list;
}

function renderFiles() {
  // where we are
  const crumbs = $("#files-crumbs");
  crumbs.textContent = "";
  const parts = fb.path ? fb.path.split("/") : [];
  const addCrumb = (label, path) => {
    // "/" then a/b: no separator right after the root
    if (crumbs.children.length > 1) {
      const sep = document.createElement("span");
      sep.className = "sep";
      sep.textContent = "/";
      crumbs.append(sep);
    }
    const b = document.createElement("button");
    b.type = "button";
    b.textContent = label;
    b.title = path ? label : t("files.crumb_top", { name: destLabel(fb.dest) });
    b.addEventListener("click", () => goTo(path));
    crumbs.append(b);
  };
  addCrumb("/", "");
  parts.forEach((p, i) => addCrumb(p, parts.slice(0, i + 1).join("/")));
  crumbs.scrollLeft = crumbs.scrollWidth;

  for (const b of $$("#files-page .files-head [data-sort]")) {
    if (b.dataset.sort === fb.sort) b.setAttribute("aria-sort", fb.order); else b.removeAttribute("aria-sort");
  }

  const list = $("#files-list");
  const shown = fb.loading ? [] : sortedFiles();
  if (shown.length !== fb.rows.length) fb.last = -1;
  fb.rows = shown;
  const rows = shown.map(fileRow);
  if (fb.path && !fb.loading) rows.unshift(parentRow());
  list.replaceChildren(...rows);
  const empty = $("#files-empty");
  empty.classList.toggle("is-bad", !!fb.error);
  empty.textContent = fb.loading ? t("files.loading")
    : fb.error ? fb.error
    : shown.length ? ""
    : fb.query.trim() && fb.entries.length ? t("files.empty.query", { q: fb.query.trim() })
    : fb.age && fb.entries.length ? (ageMonths(fb.age) ? t("files.empty.age_months", { n: ageMonths(fb.age) }) : t("files.empty.age_days", { n: fb.age }))
    : t("files.empty.dir");
  empty.hidden = !empty.textContent;

  const dirs = shown.filter((e) => e.dir).length;
  const files = shown.length - dirs;
  const bytes = shown.reduce((n, e) => n + (e.dir ? 0 : e.size), 0);
  const count = [];
  if (dirs) count.push(t("files.count.dirs", { n: dirs }));
  if (files) count.push(t("files.count.files", { n: files, size: fmtBytes(bytes) }));
  $("#files-count").textContent = fb.loading || fb.error ? "" : count.join(SEP);

  // the header box acts on the files shown
  const can = shown.filter(pickable);
  const on = can.filter((e) => fb.sel.has(e.name)).length;
  const all = $("#files-all");
  all.checked = can.length > 0 && on === can.length;
  all.indeterminate = on > 0 && on < can.length;
  all.disabled = !can.length;

  const picked = fb.entries.filter((e) => pickable(e) && fb.sel.has(e.name));
  const n = picked.length;
  const del = $("#files-del");
  del.hidden = !n && !fb.busy;
  $("#files-arc").hidden = !n || fb.busy;
  if (n) {
    const pb = picked.reduce((sum, e) => sum + e.size, 0);
    $("#files-count").textContent = t("files.sel.count", { n, size: fmtBytes(pb) })
      + (can.length < fb.entries.filter(pickable).length ? " " + t("files.sel.shown", { n: can.length }) : "");
    if (!fb.busy) {
      del.textContent = n === 1 ? t("files.del.one") : t("files.del.many", { n });
      del.disabled = false;
    }
  }
}

// the ".." row goes up one folder
function upDir() {
  if (fb.path) goTo(fb.path.split("/").slice(0, -1).join("/"));
}

function parentRow() {
  const row = document.createElement("div");
  row.className = "files-row is-dir is-up";
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#i-back");
  icon.append(use);
  const name = document.createElement("button");
  name.type = "button";
  name.className = "files-name";
  name.textContent = "..";
  name.title = t("files.parent_title");
  name.setAttribute("aria-label", t("files.parent"));
  name.addEventListener("click", upDir);
  const size = document.createElement("span");
  size.className = "files-num";
  const date = document.createElement("span");
  date.className = "files-date";
  row.append(document.createElement("span"), icon, name, size, date, document.createElement("span"));
  return row;
}

function fileRow(e, i) {
  // a temporary file shows the file it becomes
  const temp = !e.dir && (e.name.startsWith(".down-") || e.name.endsWith(".part"));
  const pick = pickable(e);
  const on = pick && fb.sel.has(e.name);
  const row = document.createElement("div");
  row.className = "files-row" + (e.dir ? " is-dir" : "") + (temp ? " is-part" : "") + (pick ? " is-pick" : "") + (on ? " is-on" : "");
  row.dataset.i = i;
  let box = document.createElement("span");
  if (pick) {
    box = document.createElement("input");
    box.type = "checkbox";
    box.tabIndex = -1;
    box.checked = on;
    box.setAttribute("aria-label", t("files.select", { name: e.name }));
  }
  const icon = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  // a file in progress shows the kind of the file it becomes
  const kind = e.dir ? "" : fileKind(e.target || e.name.replace(/\.part$/, ""));
  use.setAttribute("href", e.dir ? "#i-folder" : kind ? "#i-file-" + kind : "#i-file");
  if (kind) icon.classList.add("is-" + kind);
  icon.append(use);
  const name = document.createElement(e.dir ? "button" : "span");
  name.className = "files-name";
  name.textContent = e.target || e.name;
  // no tooltip repeating the name; a temporary file tells what it is
  if (temp) {
    name.title = e.target ? e.target + "\n" + t("files.temp.downloading", { name: e.name }) : e.name + "\n" + t("files.temp.orphan");
  }
  if (temp) {
    const tag = document.createElement("span");
    tag.className = "files-tag";
    tag.textContent = e.target ? t("files.tag.downloading") : t("files.tag.orphan");
    name.prepend(tag);
  }
  const arcing = !e.dir && archiving(e);
  if (arcing) {
    const tag = document.createElement("span");
    tag.className = "files-tag";
    tag.textContent = arcing === "current" ? t("files.tag.moving") : t("files.tag.to_move");
    name.prepend(tag);
    row.classList.add("is-part");
  }
  if (e.dir) {
    name.type = "button";
    name.addEventListener("click", () => goTo(fb.path ? fb.path + "/" + e.name : e.name));
  }
  const size = document.createElement("span");
  size.className = "files-num";
  size.textContent = e.dir ? "" : fmtBytes(e.size);
  const date = document.createElement("span");
  date.className = "files-date";
  date.textContent = e.mtime ? fileDate.format(new Date(e.mtime * 1000)) : "";
  if (e.mtime && !e.dir) {
    const days = Math.floor((Date.now() / 1000 - e.mtime) / DAY);
    date.title = days < 1 ? t("files.arrived.today") : ageMonths(days) ? t("files.arrived.months", { n: ageMonths(days) }) : t("files.arrived.days", { n: days });
  }
  const del = document.createElement("button");
  del.type = "button";
  del.className = "btn-icon";
  del.title = t("common.delete");
  del.setAttribute("aria-label", t("files.delete_name", { name: e.name }));
  del.innerHTML = '<svg><use href="#i-trash"/></svg>';
  del.addEventListener("click", () => deleteFile(e));
  // a file being archived stays until the client has copied it
  if (arcing) {
    del.disabled = true;
    del.title = t("files.moving_title");
  }
  row.append(box, icon, name, size, date, del);
  return row;
}

async function deleteFile(e) {
  const ok = await ask({
    title: e.dir ? t("files.ask.del_dir") : t("files.ask.del_file"),
    text: (e.target || e.name) + "\n\n" + (e.dir ? t("files.ask.del_dir_text", { dest: destLabel(fb.dest) }) : t("files.ask.del_file_text", { dest: destLabel(fb.dest) })),
    ok: t("common.delete"),
  });
  if (!ok) return;
  const path = fb.path ? fb.path + "/" + e.name : e.name;
  try {
    await api("DELETE", `api/destinations/${fb.dest.id}/files?path=${encodeURIComponent(path)}`);
    fb.entries = fb.entries.filter((x) => x !== e);
    fb.sel.delete(e.name);
    renderFiles();
    if (!isAdmin()) checkAlerts();
    toast(e.dir ? t("files.deleted_dir", { name: e.target || e.name }) : t("files.deleted_file", { name: e.target || e.name }), "ok");
    loadDestsSoon(1000);
  } catch (err) {
    const msg = err.message === "file being written" ? t("files.err.writing")
      : err.message === "no such file" ? t("files.err.gone") : err.message;
    toast(t("files.err.delete", { msg }), "bad");
    if (err.message === "no such file") loadFiles();
  }
}

// deletes the picked files, one by one; the sizes are measured again after,
// an alert may go
async function deleteSelection() {
  const picked = fb.entries.filter((e) => pickable(e) && fb.sel.has(e.name));
  const n = picked.length;
  if (!n || fb.busy) return;
  const bytes = picked.reduce((sum, e) => sum + e.size, 0);
  const ok = await ask({
    title: n === 1 ? t("files.ask.del_file") : t("files.ask.del_files", { n }),
    text: t("files.ask.del_sel_text", { n, size: fmtBytes(bytes), where: fb.path || destLabel(fb.dest) }),
    list: picked.map((e) => e.name),
    ok: n === 1 ? t("common.delete") : t("files.ask.del_n", { n }),
  });
  if (!ok) return;
  const del = $("#files-del");
  fb.busy = true;
  del.disabled = true;
  let done = 0, freed = 0;
  const failed = [];
  for (const e of picked) {
    del.textContent = t("files.deleting", { i: done + failed.length + 1, n });
    const path = fb.path ? fb.path + "/" + e.name : e.name;
    try {
      await api("DELETE", `api/destinations/${fb.dest.id}/files?path=${encodeURIComponent(path)}`);
      done++;
      freed += e.size;
      fb.sel.delete(e.name);
    } catch (err) {
      if (err.message === "no such file") fb.sel.delete(e.name);
      failed.push(e.name + " (" + (err.message === "file being written" ? t("files.err.writing_short") : err.message === "no such file" ? t("files.err.gone_short") : err.message) + ")");
    }
  }
  fb.busy = false;
  if (done) toast(t("files.deleted_n", { n: done, size: fmtBytes(freed) }), "ok");
  if (failed.length) {
    const list = failed.slice(0, 3).join(", ") + (failed.length > 3 ? "..." : "");
    toast(failed.length > 1 ? t("files.not_deleted_n", { n: failed.length, list }) : t("files.not_deleted_one", { list }), "bad");
  }
  loadFiles();
  loadDestsSoon(1000);
  if (!isAdmin()) checkAlerts();
}

// a click on a file picks it, Shift+click the range from the last click
$("#files-list").addEventListener("click", (e) => {
  const row = e.target.closest(".files-row.is-pick");
  if (!row || e.target.closest("button")) return;
  const i = +row.dataset.i;
  const rows = fb.rows;
  let on = !fb.sel.has(rows[i].name);
  let a = i, b = i;
  if (e.shiftKey && fb.last >= 0 && fb.last < rows.length) {
    a = Math.min(i, fb.last);
    b = Math.max(i, fb.last);
    on = fb.sel.has(rows[fb.last].name);
  }
  for (let k = a; k <= b; k++) {
    if (!pickable(rows[k])) continue;
    if (on) fb.sel.add(rows[k].name); else fb.sel.delete(rows[k].name);
  }
  fb.last = i;
  renderFiles();
});
// Shift+click would select the text of the rows too
$("#files-list").addEventListener("mousedown", (e) => { if (e.shiftKey && e.target.closest(".is-pick")) e.preventDefault(); });
$("#files-all").addEventListener("change", (e) => {
  for (const x of fb.rows.filter(pickable)) {
    if (e.target.checked) fb.sel.add(x.name); else fb.sel.delete(x.name);
  }
  renderFiles();
});
$("#files-age").addEventListener("input", (e) => { setFilesAge(+e.target.value); renderFiles(); });
$("#files-del").addEventListener("click", deleteSelection);

/* -- Archiving --------------------------------------------------------------- */
// The picked files move into a folder at the top of the destination. Into
// an archive of a wdd-client (a folder mounted from another disk) the
// client copies them in the background, file after file: the browser shows
// that work and follows it until it ends.

const archiveDlg = $("#archive-dlg");
const arc = { status: null, timer: 0, seen: new Set(), seq: 0 };

function relOf(e) {
  return fb.path ? fb.path + "/" + e.name : e.name;
}

// the files the client is archiving or will archive
function archiving(e) {
  const st = arc.status;
  if (!st || !st.available) return "";
  const rel = relOf(e);
  if (st.current && st.current.from === rel) return "current";
  return st.pending.some((p) => p.from === rel) ? "pending" : "";
}

async function loadArchive() {
  const d = fb.dest;
  // a wdd-client archives and extracts, the local disk extracts
  if (!d || (d.kind !== "agent" && d.kind !== "local")) {
    arc.status = null;
    renderArchive();
    return;
  }
  const seq = ++arc.seq;
  let st = null;
  try {
    st = await api("GET", `api/destinations/${d.id}/archive`);
  } catch (e) {
    // the client away: nothing to show
  }
  if (seq !== arc.seq || fb.dest !== d) return;
  const was = arc.status;
  arc.status = st;
  if (st) {
    for (const f of st.failed) {
      const key = f.at + f.from;
      // the failures seen at the opening are old news
      if (!arc.seen.has(key) && was) toast(t("files.arc.failed", { msg: f.from.split("/").pop() + " (" + f.error + ")" }), "bad");
      arc.seen.add(key);
    }
    for (const f of st.unpack ? st.unpack.failed : []) {
      const key = "u" + f.at + f.file;
      const why = f.error === "password protected" ? t("files.unpack.password") : f.error;
      if (!arc.seen.has(key) && was) toast(t("files.unpack.failed", { msg: f.file.split("/").pop() + " (" + why + ")" }), "bad");
      arc.seen.add(key);
    }
  }
  const unpacking = (s) => !!s && !!s.unpack && (!!s.unpack.current || s.unpack.waiting > 0);
  const busy = (s) => !!s && (!!s.current || s.waiting > 0 || unpacking(s));
  const doneOf = (s) => s.done + (s.unpack ? s.unpack.done : 0);
  if (busy(was) && st && (!busy(st) || doneOf(st) !== doneOf(was))) {
    // files have left the folder
    loadFiles();
    loadDestsSoon(1000);
    if (!busy(st) && !isAdmin()) checkAlerts();
  }
  renderArchive();
  renderFiles();
  clearTimeout(arc.timer);
  if (busy(st) && !filesPage.hidden) arc.timer = setTimeout(loadArchive, 2000);
}

function renderArchive() {
  const box = $("#files-archive");
  const st = arc.status;
  const un = st && st.unpack && (st.unpack.current || st.unpack.waiting) ? st.unpack : null;
  if (!st || ((!st.available || (!st.current && !st.waiting)) && !un)) {
    box.hidden = true;
    return;
  }
  const lines = [];
  if (st.current || st.waiting) {
    const parts = [];
    if (st.current) {
      const c = st.current;
      const pct = c.size ? Math.floor((c.copied / c.size) * 100) : 0;
      parts.push(t("files.arc.current", { to: "/" + (c.to === "." ? "" : c.to), name: c.from.split("/").pop(), pct, copied: fmtBytes(c.copied), size: fmtBytes(c.size) }));
    }
    if (st.waiting) parts.push(t("files.arc.waiting", { n: st.waiting }));
    lines.push(t("files.arc.progress", { what: parts.join(SEP) }));
  }
  if (un) {
    const parts = [];
    if (un.current) {
      const c = un.current;
      const pct = c.size ? Math.min(100, Math.floor((c.done / c.size) * 100)) : 0;
      parts.push(t("files.unpack.current", { name: c.file.split("/").pop(), pct, done: fmtBytes(c.done), size: fmtBytes(c.size) }));
    }
    if (un.waiting) parts.push(t("files.unpack.waiting", { n: un.waiting }));
    lines.push(t("files.unpack.progress", { what: parts.join(SEP) }));
  }
  $("#files-archive-text").textContent = lines.join(SEP);
  const bar = $("#files-archive-bar");
  const c = st.current || (un && un.current);
  bar.value = st.current ? (c.size ? c.copied / c.size : 0) : c && c.size ? Math.min(1, c.done / c.size) : 0;
  box.hidden = false;
}

async function openArchive() {
  const picked = fb.entries.filter((e) => pickable(e) && fb.sel.has(e.name));
  if (!picked.length) return;
  const n = picked.length;
  const bytes = picked.reduce((sum, e) => sum + e.size, 0);
  dirPick.title = t("files.arc.title", { n, size: fmtBytes(bytes), from: folderName(fb.path) });
  $("#archive-title").textContent = dirPick.title;
  dirPick.ready = false;
  dirPick.sel = null;
  dirPick.open = new Set();
  $("#archive-find").value = "";
  $("#archive-recent").hidden = true;
  $(".archive-find").hidden = true;
  $("#archive-tree").hidden = true;
  $("#archive-tree").replaceChildren();
  $("#archive-ok").disabled = true;
  $("#archive-error").hidden = true;
  $("#archive-help").textContent = t("files.arc.loading");
  archiveDlg.showModal();

  let all = [], st = null;
  try {
    [all, st] = await Promise.all([
      api("GET", `api/destinations/${fb.dest.id}/folders`),
      fb.dest.kind === "agent" ? api("GET", `api/destinations/${fb.dest.id}/archive`).catch(() => null) : null,
    ]);
  } catch (e) {
    $("#archive-help").textContent = "";
    $("#archive-error").textContent = t("files.arc.unreadable", { msg: e.message });
    $("#archive-error").hidden = false;
    return;
  }
  const archives = new Set(st && st.available ? st.archives : []);
  const inArchive = (f) => archives.has(f.split("/")[0]);
  // another disk: in, out of or between archives
  const here = fb.path.split("/")[0];
  dirPick.away = (f) => { const top = f.split("/")[0]; return top !== here && (archives.has(top) || archives.has(here)); };
  if (!all.some((f) => f !== fb.path) && fb.path === "") {
    $("#archive-help").textContent = "";
    $("#archive-error").textContent = t("files.arc.no_folder", { dest: destLabel(fb.dest) });
    $("#archive-error").hidden = false;
    return;
  }
  // the archives first, then by name; each folder under its parent
  dirPick.all = all.slice().sort((a, b) => (inArchive(b) - inArchive(a)) || a.localeCompare(b, LOCALE, { numeric: true, sensitivity: "base" }));
  dirPick.has = new Set(dirPick.all);
  dirPick.kids = new Map();
  for (const f of dirPick.all) {
    const p = parentOf(f);
    if (!dirPick.kids.has(p)) dirPick.kids.set(p, []);
    dirPick.kids.get(p).push(f);
  }
  dirPick.ready = true;
  $(".archive-find").hidden = false;
  $("#archive-tree").hidden = false;
  renderRecent();
  const last = localGet("wdd-archive-to");
  if (last !== null && canPick(last)) choose(last);
  else renderPick();
  archiveHelp();
  $("#archive-tree").focus();
}

/* -- Folder picker ----------------------------------------------------------- */
// The folders of the destination as a tree that opens folder by folder, a
// search that lists the matching folders, and the folders used last.

const dirPick = { title: "", ready: false, all: [], has: new Set(), kids: new Map(), open: new Set(), sel: null, away: () => false };
const parentOf = (f) => (f.includes("/") ? f.slice(0, f.lastIndexOf("/")) : "");
const PICK_MAX = 300;

function canPick(f) {
  return f !== fb.path && (f === "" || dirPick.has.has(f));
}

function recentFolders() {
  let list = [];
  try {
    list = JSON.parse(localGet("wdd-archive-recent") || "[]");
  } catch (e) {
    list = [];
  }
  return Array.isArray(list) ? list.filter((f) => typeof f === "string") : [];
}

function renderRecent() {
  const box = $("#archive-recent");
  const list = recentFolders().filter(canPick).slice(0, 4);
  box.replaceChildren(...list.map((f) => {
    const b = document.createElement("button");
    b.type = "button";
    b.className = "archive-chip";
    b.dataset.f = f;
    b.textContent = "/" + f;
    b.title = "/" + f;
    return b;
  }));
  if (list.length) {
    const head = document.createElement("span");
    head.className = "archive-recent-title";
    head.textContent = t("files.arc.recent");
    box.prepend(head);
  }
  box.hidden = !list.length;
}

function pickRow(f, depth, flat) {
  const row = document.createElement("div");
  row.className = "arc-row";
  row.setAttribute("role", "treeitem");
  row.dataset.f = f;
  row.style.setProperty("--depth", depth);
  const tog = document.createElement("span");
  tog.className = "arc-tog";
  if (!flat && f !== "" && dirPick.kids.has(f)) {
    const open = dirPick.open.has(f);
    tog.innerHTML = '<svg aria-hidden="true"><use href="#i-dn"/></svg>';
    row.setAttribute("aria-expanded", open);
    if (!open) row.classList.add("closed");
  }
  const ic = document.createElement("span");
  ic.className = "arc-icon";
  ic.innerHTML = f === "" ? '<svg aria-hidden="true"><use href="#i-drive"/></svg>' : '<svg aria-hidden="true"><use href="#i-folder"/></svg>';
  const name = document.createElement("span");
  name.className = "arc-name";
  if (f === "") name.textContent = destLabel(fb.dest);
  else if (flat && f.includes("/")) {
    const up = document.createElement("span");
    up.className = "arc-up";
    up.textContent = "/" + parentOf(f) + "/";
    name.append(up, f.slice(f.lastIndexOf("/") + 1));
  } else name.textContent = flat ? "/" + f : f.slice(f.lastIndexOf("/") + 1);
  row.append(tog, ic, name);
  const tag = (text) => {
    const el = document.createElement("span");
    el.className = "arc-tag";
    el.textContent = text;
    row.append(el);
  };
  if (f === fb.path) {
    row.classList.add("here");
    row.setAttribute("aria-disabled", "true");
    tag(t("files.arc.here"));
  } else if (!f.includes("/") && dirPick.away(f)) tag(t("files.arc.away"));
  if (f === dirPick.sel) {
    row.classList.add("on");
    row.setAttribute("aria-selected", "true");
  }
  return row;
}

function renderPick() {
  const tree = $("#archive-tree");
  const q = fold($("#archive-find").value.trim());
  const rows = [];
  if (q) {
    const hits = dirPick.all.filter((f) => fold(f).includes(q));
    for (const f of hits.slice(0, PICK_MAX)) rows.push(pickRow(f, 0, true));
    if (!hits.length || hits.length > PICK_MAX) {
      const p = document.createElement("p");
      p.className = "arc-none";
      p.textContent = !hits.length ? t("files.arc.no_match") : t("files.arc.more", { n: hits.length - PICK_MAX });
      rows.push(p);
    }
  } else {
    rows.push(pickRow("", 0, false));
    const walk = (parent, depth) => {
      for (const f of dirPick.kids.get(parent) || []) {
        rows.push(pickRow(f, depth, false));
        if (dirPick.open.has(f)) walk(f, depth + 1);
      }
    };
    walk("", 1);
  }
  tree.replaceChildren(...rows);
  const on = tree.querySelector(".arc-row.on");
  if (on) on.scrollIntoView({ block: "nearest" });
}

// choose: select a folder and show it, its parents opened
function choose(f) {
  if (!dirPick.ready || !canPick(f)) return;
  dirPick.sel = f;
  for (let p = parentOf(f); p; p = parentOf(p)) dirPick.open.add(p);
  renderPick();
  $("#archive-ok").disabled = false;
  archiveHelp();
}

function toggleFolder(f, open) {
  if (!dirPick.kids.has(f)) return;
  if (open === undefined) open = !dirPick.open.has(f);
  if (open) dirPick.open.add(f);
  else dirPick.open.delete(f);
  renderPick();
}

const folderName = (f) => (f ? "/" + f : t("files.arc.top"));

// archiveHelp: the title names the chosen folder, the help says how it goes
function archiveHelp() {
  const f = dirPick.sel;
  $("#archive-title").textContent = f === null ? dirPick.title : t("files.arc.title_to", { title: dirPick.title, to: folderName(f) });
  $("#archive-help").textContent = f === null ? t("files.arc.choose")
    : dirPick.away(f) ? t("files.arc.away_help")
    : t("files.arc.now");
}

$("#archive-tree").addEventListener("click", (ev) => {
  const row = ev.target.closest(".arc-row");
  if (!row) return;
  if (ev.target.closest(".arc-tog") && row.hasAttribute("aria-expanded")) toggleFolder(row.dataset.f);
  else choose(row.dataset.f);
});

$("#archive-tree").addEventListener("dblclick", (ev) => {
  const row = ev.target.closest(".arc-row");
  if (!row || ev.target.closest(".arc-tog") || !canPick(row.dataset.f)) return;
  choose(row.dataset.f);
  $("#archive-ok").click();
});

$("#archive-tree").addEventListener("keydown", (ev) => {
  if (!dirPick.ready) return;
  const rows = [...$("#archive-tree").querySelectorAll(".arc-row:not(.here)")];
  const i = rows.findIndex((r) => r.dataset.f === dirPick.sel);
  const f = dirPick.sel;
  const flat = !!$("#archive-find").value.trim();
  switch (ev.key) {
    case "ArrowDown":
      if (rows.length) choose(rows[Math.min(i + 1, rows.length - 1)].dataset.f);
      break;
    case "ArrowUp":
      if (rows.length) choose(rows[Math.max(i - 1, 0)].dataset.f);
      break;
    case "ArrowRight":
      if (f && !flat) toggleFolder(f, true);
      break;
    case "ArrowLeft":
      if (f && !flat) {
        if (dirPick.open.has(f)) toggleFolder(f, false);
        else if (canPick(parentOf(f))) choose(parentOf(f));
      }
      break;
    case "Enter":
      if (f !== null) $("#archive-ok").click();
      break;
    default:
      return;
  }
  ev.preventDefault();
});

$("#archive-find").addEventListener("input", () => {
  renderPick();
});

$("#archive-find").addEventListener("keydown", (ev) => {
  if (ev.key !== "ArrowDown" && ev.key !== "Enter") return;
  // Enter in the search does not move the files: it goes to the list
  ev.preventDefault();
  const rows = [...$("#archive-tree").querySelectorAll(".arc-row:not(.here)")];
  if (rows.length && !rows.some((r) => r.dataset.f === dirPick.sel)) choose(rows[0].dataset.f);
  $("#archive-tree").focus();
});

$("#archive-recent").addEventListener("click", (ev) => {
  const b = ev.target.closest(".archive-chip");
  if (!b) return;
  $("#archive-find").value = "";
  choose(b.dataset.f);
  $("#archive-tree").focus();
});

$("#archive-ok").addEventListener("click", async (ev) => {
  ev.preventDefault();
  const to = dirPick.sel;
  const picked = fb.entries.filter((e) => pickable(e) && fb.sel.has(e.name));
  if (!dirPick.ready || to === null || !picked.length) return;
  const n = picked.length;
  const bytes = picked.reduce((sum, e) => sum + e.size, 0);
  const sure = await ask({
    title: t("files.arc.confirm_title"),
    text: t("files.arc.confirm_text", { n, size: fmtBytes(bytes), from: folderName(fb.path), to: folderName(to) })
      + (dirPick.away(to) ? "\n" + t("files.arc.confirm_away") : ""),
    ok: t("files.arc.move"),
    safe: true,
  });
  if (!sure || !archiveDlg.open) return;
  const ok = $("#archive-ok");
  ok.disabled = true;
  try {
    const res = await api("POST", `api/destinations/${fb.dest.id}/archive`, { path: fb.path, files: picked.map((e) => e.name), to });
    localStorage.setItem(local("wdd-archive-to"), to);
    localStorage.setItem(local("wdd-archive-recent"), JSON.stringify([to, ...recentFolders().filter((f) => f !== to)].slice(0, 6)));
    archiveDlg.close();
    for (const e of picked) fb.sel.delete(e.name);
    if (res.moved) toast(t("files.arc.moved", { n: res.moved, to: "/" + to }), "ok");
    if (res.queued) toast(t("files.arc.queued", { n: res.queued, to: "/" + to }), "ok");
    if (res.refused.length) {
      const list = res.refused.slice(0, 3).join(", ");
      toast(res.refused.length > 1 ? t("files.arc.refused_n", { n: res.refused.length, list }) : t("files.arc.refused_one", { list }), "bad");
    }
    loadFiles();
    loadArchive();
    if (res.moved) {
      loadDestsSoon(1000);
      if (!isAdmin()) checkAlerts();
    }
  } catch (e) {
    $("#archive-error").textContent = t("files.arc.failed", { msg: e.message });
    $("#archive-error").hidden = false;
  }
  ok.disabled = !dirPick.ready || dirPick.sel === null;
});

$("#files-arc").addEventListener("click", openArchive);


for (const b of $$("#files-page .files-head [data-sort]")) {
  b.addEventListener("click", () => {
    const key = b.dataset.sort;
    if (fb.sort === key) fb.order = fb.order === "ascending" ? "descending" : "ascending";
    else Object.assign(fb, { sort: key, order: FILE_SORTS[key] });
    localStorage.setItem(local("wdd-files-sort"), JSON.stringify({ sort: fb.sort, order: fb.order }));
    renderFiles();
  });
}

$("#files-search").addEventListener("input", (e) => { fb.query = e.target.value; renderFiles(); });
$("#files-search").addEventListener("keydown", (e) => {
  // Escape empties the search
  if (e.key === "Escape" && e.target.value) { e.preventDefault(); e.target.value = ""; fb.query = ""; renderFiles(); }
});
// Backspace goes up one folder, unless a field has text to erase
document.addEventListener("keydown", (e) => {
  if (e.key !== "Backspace" || e.altKey || e.ctrlKey || e.metaKey || !fb.path || filesPage.hidden) return;
  if (document.querySelector("dialog[open]")) return;
  const field = e.target.closest("input, textarea, select");
  if (field && !(field.id === "files-search" && !field.value)) return;
  e.preventDefault();
  upDir();
});
$("#files-refresh").addEventListener("click", () => { loadFiles(); loadDestsSoon(); });
$("#files-manage").addEventListener("click", () => openPrefs("dests"));

/* -- State window of a pill ------------------------------------------------ */

const statusDlg = $("#status-dlg");
let statusManage = null;

function openStatus(level, name, kind, rows, manage) {
  $("#status-dot").className = "is-" + level;
  $("#status-name").textContent = name;
  $("#status-kind").textContent = kind || "";
  $("#status-body").replaceChildren(...rows);
  statusManage = manage;
  statusDlg.showModal();
}

$("#status-manage").addEventListener("click", () => {
  statusDlg.close();
  if (statusManage) openPrefs(statusManage);
});

async function moveAccount(i, dir) {
  const ids = state.accounts.map((a) => a.id);
  const j = i + dir;
  if (j < 0 || j >= ids.length) return;
  [ids[i], ids[j]] = [ids[j], ids[i]];
  // show the new order at once, without waiting for the services
  const byId = new Map(state.accounts.map((a) => [a.id, a]));
  state.accounts = ids.map((id) => byId.get(id));
  renderAccounts();
  try {
    await api("POST", "api/accounts/order", { ids });
  } catch (e) {
    toast(e.message, "bad");
    loadAccounts();
  }
}

async function setAccountEnabled(a, enabled) {
  try {
    const res = await api("PATCH", `api/accounts/${a.id}`, { enabled });
    Object.assign(a, res);
    renderAccounts();
    toast(enabled ? t("files.acct.enabled", { name: acctName(a) }) : t("files.acct.disabled", { name: acctName(a) }), "ok");
  } catch (e) {
    toast(e.message, "bad");
    renderAccounts();
  }
}

async function deleteAccount(a) {
  const ok = await ask({
    title: t("files.acct.del_title"),
    text: acctName(a) + "\n" + t("files.acct.del_text"),
    ok: t("common.delete"),
  });
  if (!ok) return;
  try {
    await api("DELETE", `api/accounts/${a.id}`);
    state.accounts = state.accounts.filter((x) => x.id !== a.id);
    renderAccounts();
  } catch (e) {
    toast(e.message, "bad");
  }
}
