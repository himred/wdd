"use strict";

// destinations and the pairing of a client

/* -- Destinations --------------------------------------------------------- */

const destTpl = $("#dest-tpl");
let clientImage = "wdd-client";

// loadDests reads the state of the destinations; the server keeps the space
// they gave for a short while, fresh asks them again (after a change of
// their files). The last state is kept for the next page of the tab.
async function loadDests(fresh) {
  try {
    // the admin also sees the clients given a code that have not used it
    const [dests, pairings] = await Promise.all([
      api("GET", "api/destinations" + (fresh === true ? "?fresh=1" : "")),
      isAdmin() ? api("GET", "api/agents/pairings").catch(() => state.pairings || []) : [],
    ]);
    state.dests = dests;
    state.pairings = pairings;
  } catch (e) {
    return;
  }
  renderDests();
  checkPaired();
}

// the pill waiting for the state shows at once the led of the previous page
// of the tab, still not clickable
(() => {
  try {
    const last = JSON.parse(sessionStorage.getItem("wdd-dest-led"));
    const pill = $("#dests .is-pending");
    if (last && pill) { pill.className = last.cls; pill.title = last.title; }
    if (pill && location.pathname.endsWith("/files")) pill.classList.add("is-current");
  } catch (e) {}
})();

let destTimer = 0;
function loadDestsSoon(ms, cached) {
  clearTimeout(destTimer);
  destTimer = setTimeout(() => loadDests(!cached), ms || 400);
}

// destSpeed: the last speed test of each destination, {running} or
// {rate, at}, kept while the page is open
const destSpeed = new Map();

// fmtMbit: a measured rate, in Mbit/s (binary, as the sizes)
function fmtMbit(bps) {
  const v = (bps || 0) * 8 / 1048576;
  return (v >= 100 ? nf0 : nf1).format(v) + "\u00a0Mbit/s";
}

// testDestSpeed: wdd writes to the destination for a few seconds, outside
// of the limits, and tells the rate
async function testDestSpeed(d) {
  if ((destSpeed.get(d.id) || {}).running) return;
  const before = destSpeed.get(d.id);
  destSpeed.set(d.id, { running: true });
  renderDests();
  try {
    const r = await api("POST", "api/destinations/" + d.id + "/speedtest");
    destSpeed.set(d.id, { rate: r.rate, at: new Date().toISOString() });
    // an older client keeps the test file a moment on its disk
    const vars = { name: d.name, rate: fmtMbit(r.rate), size: fmtBytes(r.bytes), sec: nf1.format(r.seconds) };
    toast(r.disk ? t("dests.speed.result_disk", vars) : t("dests.speed.result", vars), "ok");
  } catch (e) {
    if (before) destSpeed.set(d.id, before); else destSpeed.delete(d.id);
    toast(t("dests.name_error", { name: d.name, error: e.message }), "bad");
  }
  renderDests();
}

function renderDests() {
  const dests = state.dests || [];

  // pills in the top bar
  // the top bar shows where the files of the user go, the admin included
  const box = $("#dests");
  // until the state is read, the pill of the page waits, without state and
  // not clickable; gone at once for an account without destination
  const wait = !state.dests && !(state.me && !state.me.destination_id);
  if (!wait) box.textContent = "";
  const mine = state.me && state.dests ? dests.filter((d) => !isAdmin() || d.id === state.me.destination_id) : [];
  // the cleanup is for a destination that keeps the files
  const own = state.me && !isAdmin() && dests.find((d) => d.id === state.me.destination_id);
  $("#tidy-nav").hidden = !own || own.kind === "direct";
  $("#alerts-nav").hidden = $("#tidy-nav").hidden;
  for (const d of mine) {
    // the files are a view of the page, at their own address; a second
    // click goes back home
    const link = d.kind !== "direct";
    const pill = document.createElement(link ? "a" : "button");
    if (!link) pill.type = "button";
    pill.className = "provider-pill is-" + destLevel(d);
    const dot = document.createElement("span");
    dot.className = "dot";
    // the pill of the top bar is a folder, never the name, which stays internal
    const disk = document.createElementNS("http://www.w3.org/2000/svg", "svg");
    disk.setAttribute("aria-hidden", "true");
    disk.innerHTML = '<use href="#i-folder"/>';
    pill.classList.add("icon-pill");
    pill.setAttribute("aria-label", t("dests.pill.files"));
    pill.title = [t("dests.pill.files"), destSpace(d), destErrorText(d)].filter(Boolean).join("\n");
    pill.append(dot, disk);
    if (link) {
      pill.dataset.view = "files";
      pill.href = "files";
      if (VIEW === "files") {
        pill.classList.add("is-current");
        pill.setAttribute("aria-current", "page");
      }
    }
    box.append(pill);
  }
  if (!wait) {
    const first = box.querySelector(".provider-pill");
    try {
      sessionStorage.setItem("wdd-dest-led", JSON.stringify(first ? { cls: first.className.replace(" is-current", ""), title: first.title } : null));
    } catch (e) {}
  }

  if (VIEW === "files" && state.dests && state.me) {
    if (fb.dest) {
      // the browser shows the fresh state of its destination
      const cur = dests.find((x) => x.id === fb.dest.id);
      if (cur) { fb.dest = cur; renderFilesHead(); }
    } else {
      // the files of the account, at the folder of the address
      const own = dests.find((x) => x.id === state.me.destination_id);
      if (!own || own.kind === "direct") location.replace("./");
      else openFiles(own, new URLSearchParams(location.search).get("path") || "");
    }
  }

  // list in the dialog; Direct Download is built in, nothing to add nor to
  // remove: it is only chosen for a user
  const list = $("#dest-list");
  list.textContent = "";
  const pending = state.pairings || [];
  const shown = dests.filter((d) => d.kind !== "direct");
  $("#dest-empty").hidden = shown.length + pending.length > 0;
  for (const d of shown) {
    const el = destTpl.content.firstElementChild.cloneNode(true);
    el.classList.add("is-" + destLevel(d));
    $(".dest-name", el).textContent = d.name;
    $(".dest-kind", el).textContent = KIND_LABEL[d.kind] || d.kind;

    const st = d.status || {};
    const space = $(".dest-space", el);
    space.hidden = !(st.online && st.total > 0);
    if (!space.hidden) {
      $(".dest-bar", el).value = 1 - st.free / st.total;
      $(".dest-free", el).textContent = destSpace(d);
    }

    const meta = [];
    if (d.kind === "agent" && st.online && d.since) {
      meta.push(t("dests.meta.connected", { when: fmtWhen(d.since) }));
      if (d.remote) meta.push(d.remote);
    } else if (d.kind === "sftp" && d.config) {
      meta.push(sftpPlace(d.config));
    } else if (d.kind === "ftp" && d.config) {
      meta.push(ftpPlace(d.config) + " (" + d.config.user + ")");
    } else if (d.kind === "webdav" && d.config) {
      meta.push(webdavPlace(d.config) + " (" + d.config.user + ")");
    } else if (d.kind === "smb" && d.config) {
      meta.push(smbPlace(d.config) + " (" + d.config.user + ")");
    } else if (d.kind === "local") {
      meta.push(t("dests.meta.local", { path: localPath(d.config) }));
    }
    const err = destErrorText(d);
    if (err) meta.push(err);
    const users = (state.users || []).filter((u) => u.destination_id === d.id).map((u) => u.name);
    meta.push(users.length ? t("dests.meta.users", { users: users.join(", ") }) : t("dests.meta.no_users"));
    meta.push(...destLimitsText(d));
    const sp = destSpeed.get(d.id);
    if (sp && sp.running) meta.push(t("dests.meta.speed_running"));
    else if (sp) meta.push(t("dests.meta.speed", { rate: fmtMbit(sp.rate), when: fmtWhen(sp.at) }));
    $(".dest-meta", el).textContent = meta.join(SEP);
    const speedBtn = $(".dest-speed", el);
    speedBtn.disabled = !!(sp && sp.running) || !st.online;
    speedBtn.addEventListener("click", () => testDestSpeed(d));
    $(".dest-edit", el).addEventListener("click", () => openDestForm(d));

    $(".dest-delete", el).addEventListener("click", () => deleteDest(d));
    list.append(el);
  }
  // a client given a code that has not used it yet
  for (const p of pending) {
    const el = destTpl.content.firstElementChild.cloneNode(true);
    el.classList.add("is-idle", "is-pairing");
    $(".dest-name", el).textContent = p.name;
    $(".dest-kind", el).textContent = t("dests.pairing.kind", { kind: KIND_LABEL.agent });
    $(".dest-space", el).hidden = true;
    $(".dest-meta", el).textContent = [t("dests.pairing.meta", { when: fmtWhen(p.created_at) }), ...destLimitsText(p)].join(SEP);
    $(".dest-speed", el).hidden = true;
    $(".dest-edit", el).hidden = true;
    const del = $(".dest-delete", el);
    del.title = t("dests.pairing.cancel");
    del.setAttribute("aria-label", t("dests.pairing.cancel"));
    del.addEventListener("click", () => deletePairing(p));
    list.append(el);
  }
  renderUsers();
}

// limits of a destination, all its users together
// the limit fields of the dialogs pair-* and dest-*
function fillLimits(pre, d) {
  const mj = $("#" + pre + "-max-jobs");
  mj.textContent = "";
  mj.append(new Option(t("common.unlimited"), "0"));
  for (let n = 1; n <= 10; n++) mj.append(new Option(String(n), String(n)));
  const cur = d ? d.max_jobs || 0 : 0;
  if (cur > 10) mj.append(new Option(String(cur), String(cur)));
  mj.value = String(cur);
  const ru = rateUnit();
  $("#" + pre + "-rate-unit").textContent = ru.label;
  $("#" + pre + "-rate").value = numText(d ? d.rate_limit : 0, ru.bytes);
}

function readLimits(pre) {
  return {
    max_jobs: Number($("#" + pre + "-max-jobs").value),
    rate_limit: numValue($("#" + pre + "-rate"), rateUnit().bytes),
  };
}

const destFormDlg = $("#dest-form-dlg");
let destEditing = null;

function openDestForm(d) {
  destEditing = d;
  // a wdd-client or the local disk extracts the archives
  const unpacks = d.kind === "agent" || d.kind === "local";
  $("#dest-form-title").textContent = unpacks ? t("dests.settings.title", { name: d.name }) : t("dests.limits.title", { name: d.name });
  fillLimits("dest", d);
  $("#dest-unpack-box").hidden = !unpacks;
  $("#dest-unpack-client").hidden = d.kind !== "agent";
  $("#dest-unpack").checked = !!d.unpack;
  $("#dest-error").hidden = true;
  destFormDlg.showModal();
}

async function submitDest() {
  const btn = $("#dest-submit");
  btn.disabled = true;
  $("#dest-error").hidden = true;
  try {
    const body = readLimits("dest");
    if (destEditing.kind === "agent" || destEditing.kind === "local") body.unpack = $("#dest-unpack").checked;
    const res = await api("PATCH", `api/destinations/${destEditing.id}`, body);
    destFormDlg.close();
    toast(t("dests.saved", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    const err = $("#dest-error");
    err.textContent = e.message;
    err.hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#dest-form").addEventListener("submit", (e) => { e.preventDefault(); submitDest(); });

async function deleteDest(d) {
  const ok = await ask({
    title: t("dests.delete.title"),
    text: d.kind === "agent" ? t("dests.delete.text_agent", { name: d.name }) : t("dests.delete.text", { name: d.name }),
    ok: t("common.delete"),
  });
  if (!ok) return;
  try {
    await api("DELETE", `api/destinations/${d.id}`);
    loadDests(true);
  } catch (e) {
    toast(e.message, "bad");
  }
}


/* -- A local disk --------------------------------------------------------- */
// a directory of the server itself, /downloads of its container

const localDlg = $("#local-dlg");

function showLocalPath() {
  $("#local-path").textContent = t("dests.files_go", { path: localPath({ dir: $("#local-dir").value }) });
}

function openLocal() {
  $("#local-name").value = "";
  $("#local-dir").value = "";
  $("#local-error").hidden = true;
  $("#local-submit").disabled = false;
  fillLimits("local", null);
  showLocalPath();
  localDlg.showModal();
  $("#local-name").focus();
}

async function submitLocal() {
  const name = $("#local-name").value.trim();
  if (!name) { $("#local-name").focus(); return; }
  const btn = $("#local-submit");
  btn.disabled = true;
  $("#local-error").hidden = true;
  try {
    const res = await api("POST", "api/destinations", {
      name, kind: "local", config: { dir: $("#local-dir").value.trim() }, ...readLimits("local"),
    });
    localDlg.close();
    toast(t("dests.added", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    $("#local-error").textContent = e.message;
    $("#local-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#local-btn").addEventListener("click", () => { closeAddMenu(); openLocal(); });
$("#local-dir").addEventListener("input", showLocalPath);
$("#local-form").addEventListener("submit", (e) => { e.preventDefault(); submitLocal(); });

/* -- An SFTP server ------------------------------------------------------- */
// wdd logs in with a key it made (the page only sees its public line) or a
// password; the key of the server is shown to be confirmed before wdd sends
// anything to it

const sftpDlg = $("#sftp-dlg");
let sftpKeyID = "";

function sftpAuth() {
  return $("#sftp-auth [aria-checked=\"true\"]").dataset.value;
}

function setSftpAuth(v) {
  for (const b of $$("#sftp-auth button")) b.setAttribute("aria-checked", String(b.dataset.value === v));
  $("#sftp-key-box").hidden = v !== "key";
  $("#sftp-pw-box").hidden = v !== "password";
}

async function openSftp() {
  for (const id of ["name", "host", "port", "user", "dir", "pw"]) $("#sftp-" + id).value = "";
  $("#sftp-error").hidden = true;
  $("#sftp-submit").disabled = false;
  $("#sftp-pub").textContent = "...";
  sftpKeyID = "";
  setSftpAuth("key");
  fillLimits("sftp", null);
  sftpDlg.showModal();
  $("#sftp-name").focus();
  try {
    const k = await api("POST", "api/destinations/sftp/key");
    sftpKeyID = k.id;
    $("#sftp-pub").textContent = k.public_key;
  } catch (e) {
    $("#sftp-pub").textContent = "";
    $("#sftp-error").textContent = e.message;
    $("#sftp-error").hidden = false;
  }
}

async function submitSftp(hostKeys) {
  const name = $("#sftp-name").value.trim();
  if (!name) { $("#sftp-name").focus(); return; }
  for (const id of ["host", "user"]) {
    if (!$("#sftp-" + id).value.trim()) { $("#sftp-" + id).focus(); return; }
  }
  const portText = $("#sftp-port").value.trim();
  const port = portText ? Number(portText) : 0;
  if (portText && !(Number.isInteger(port) && port > 0 && port < 65536)) { $("#sftp-port").focus(); return; }
  const config = {
    host: $("#sftp-host").value.trim(),
    user: $("#sftp-user").value.trim(),
    dir: $("#sftp-dir").value.trim(),
  };
  if (port && port !== 22) config.port = port;
  if (sftpAuth() === "password") {
    config.password = $("#sftp-pw").value;
    if (!config.password) { $("#sftp-pw").focus(); return; }
  } else {
    config.key_id = sftpKeyID;
  }
  if (hostKeys) config.host_keys = hostKeys;
  const btn = $("#sftp-submit");
  btn.disabled = true;
  $("#sftp-error").hidden = true;
  try {
    const res = await api("POST", "api/destinations", { name, kind: "sftp", config, ...readLimits("sftp") });
    sftpDlg.close();
    toast(t("dests.added", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    if (e.kind === "host_key" && e.data && e.data.fingerprint && !hostKeys) {
      btn.disabled = false;
      const ok = await ask({
        title: t("dests.sftp.hostkey_title"),
        text: t("dests.sftp.hostkey_text", { host: config.host, fingerprint: e.data.fingerprint }),
        ok: t("dests.accept"),
        safe: true,
      });
      if (ok) submitSftp([e.data.fingerprint]);
      return;
    }
    $("#sftp-error").textContent = e.message;
    $("#sftp-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
}

// sftpPlace: where an SFTP destination writes, user@host:port/dir
function sftpPlace(c) {
  const port = c.port && c.port !== 22 ? ":" + c.port : "";
  const place = c.user + "@" + c.host + port + ":" + (c.dir || ".");
  return c.auth === "password" ? t("dests.sftp.place_password", { place }) : place;
}

$("#sftp-btn").addEventListener("click", () => { closeAddMenu(); openSftp(); });
$("#sftp-form").addEventListener("submit", (e) => { e.preventDefault(); submitSftp(); });
for (const b of $$("#sftp-auth button")) b.addEventListener("click", () => setSftpAuth(b.dataset.value));
$("#sftp-copy").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText($("#sftp-pub").textContent);
    toast(t("dests.sftp.key_copied"), "ok");
  } catch (e) {
    toast(t("dests.copy_failed"), "bad");
  }
});

/* -- A WebDAV server ------------------------------------------------------- */

// askCert shows the certificate of a server the system does not trust, to
// be accepted once and pinned
function askCert(host, fingerprint) {
  const fp = fingerprint.match(/../g).join(":").toUpperCase();
  return ask({
    title: t("dests.cert.title"),
    text: t("dests.cert.text", { host, fingerprint: fp }),
    ok: t("dests.accept"),
    safe: true,
  });
}

// wdd logs in, creates the directory and writes a test file; a certificate
// the system does not trust (self-signed NAS) is shown to be confirmed

const webdavDlg = $("#webdav-dlg");

function openWebdav() {
  for (const id of ["name", "url", "user", "pw", "dir"]) $("#webdav-" + id).value = "";
  $("#webdav-error").hidden = true;
  $("#webdav-submit").disabled = false;
  fillLimits("webdav", null);
  webdavDlg.showModal();
  $("#webdav-name").focus();
}

async function submitWebdav(fingerprint) {
  for (const id of ["name", "url", "user"]) {
    if (!$("#webdav-" + id).value.trim()) { $("#webdav-" + id).focus(); return; }
  }
  let url = $("#webdav-url").value.trim();
  if (!/^https?:\/\//i.test(url)) url = "https://" + url;
  const config = { url, user: $("#webdav-user").value.trim(), password: $("#webdav-pw").value, dir: $("#webdav-dir").value.trim() };
  if (fingerprint) config.tls_fingerprint = fingerprint;
  const btn = $("#webdav-submit");
  btn.disabled = true;
  $("#webdav-error").hidden = true;
  try {
    const res = await api("POST", "api/destinations", { name: $("#webdav-name").value.trim(), kind: "webdav", config, ...readLimits("webdav") });
    webdavDlg.close();
    toast(t("dests.added", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    if (e.kind === "tls_cert" && e.data && e.data.fingerprint && !fingerprint) {
      btn.disabled = false;
      if (await askCert(new URL(url).host, e.data.fingerprint)) submitWebdav(e.data.fingerprint);
      return;
    }
    $("#webdav-error").textContent = e.message;
    $("#webdav-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#webdav-btn").addEventListener("click", () => { closeAddMenu(); openWebdav(); });
$("#webdav-form").addEventListener("submit", (e) => { e.preventDefault(); submitWebdav(); });

/* -- An FTP server ---------------------------------------------------------- */
// FTPS by default; a certificate the system does not trust is confirmed
// like for WebDAV

const ftpDlg = $("#ftp-dlg");
const FTP_TLS_HELP = {
  explicit: t("dests.ftp.tls_explicit"),
  implicit: t("dests.ftp.tls_implicit"),
  none: t("dests.ftp.tls_none"),
};

function ftpTLS() {
  return $("#ftp-tls [aria-checked=\"true\"]").dataset.value;
}

function setFtpTLS(v) {
  for (const b of $$("#ftp-tls button")) b.setAttribute("aria-checked", String(b.dataset.value === v));
  $("#ftp-tls-help").textContent = FTP_TLS_HELP[v];
  $("#ftp-port").placeholder = v === "implicit" ? "990" : "21";
}

function openFtp() {
  for (const id of ["name", "host", "port", "user", "pw", "dir"]) $("#ftp-" + id).value = "";
  setFtpTLS("explicit");
  $("#ftp-error").hidden = true;
  $("#ftp-submit").disabled = false;
  fillLimits("ftp", null);
  ftpDlg.showModal();
  $("#ftp-name").focus();
}

async function submitFtp(fingerprint) {
  for (const id of ["name", "host", "user"]) {
    if (!$("#ftp-" + id).value.trim()) { $("#ftp-" + id).focus(); return; }
  }
  const port = $("#ftp-port").value.trim();
  if (port && !(/^\d+$/.test(port) && +port > 0 && +port < 65536)) {
    $("#ftp-error").textContent = t("dests.ftp.bad_port");
    $("#ftp-error").hidden = false;
    $("#ftp-port").focus();
    return;
  }
  const config = { host: $("#ftp-host").value.trim(), tls: ftpTLS(), user: $("#ftp-user").value.trim(), password: $("#ftp-pw").value, dir: $("#ftp-dir").value.trim() };
  if (port) config.port = +port;
  if (fingerprint) config.tls_fingerprint = fingerprint;
  const btn = $("#ftp-submit");
  btn.disabled = true;
  $("#ftp-error").hidden = true;
  try {
    const res = await api("POST", "api/destinations", { name: $("#ftp-name").value.trim(), kind: "ftp", config, ...readLimits("ftp") });
    ftpDlg.close();
    toast(t("dests.added", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    if (e.kind === "tls_cert" && e.data && e.data.fingerprint && !fingerprint) {
      btn.disabled = false;
      if (await askCert(config.host, e.data.fingerprint)) submitFtp(e.data.fingerprint);
      return;
    }
    $("#ftp-error").textContent = e.message;
    $("#ftp-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#ftp-btn").addEventListener("click", () => { closeAddMenu(); openFtp(); });
$("#ftp-form").addEventListener("submit", (e) => { e.preventDefault(); submitFtp(); });
for (const b of $$("#ftp-tls button")) b.addEventListener("click", () => setFtpTLS(b.dataset.value));

/* -- An SMB share --------------------------------------------------------- */
// a share of the local network (NAS, Windows); wdd logs in, creates the
// directory and writes a test file before keeping it

const smbDlg = $("#smb-dlg");

function smbForm() {
  return {
    host: $("#smb-host").value.trim(),
    share: $("#smb-share").value.trim().replace(/^[\\/]+|[\\/]+$/g, ""),
    dir: $("#smb-dir").value.trim(),
  };
}

function showSmbPath() {
  const c = smbForm();
  $("#smb-path").textContent = c.host && c.share ? t("dests.files_go", { path: smbPlace(c) }) : "";
}

function openSmb() {
  for (const id of ["name", "host", "port", "share", "dir", "user", "pw", "domain"]) $("#smb-" + id).value = "";
  $("#smb-error").hidden = true;
  $("#smb-submit").disabled = false;
  fillLimits("smb", null);
  showSmbPath();
  smbDlg.showModal();
  $("#smb-name").focus();
}

async function submitSmb() {
  for (const id of ["name", "host", "share", "user"]) {
    if (!$("#smb-" + id).value.trim()) { $("#smb-" + id).focus(); return; }
  }
  const portText = $("#smb-port").value.trim();
  const port = portText ? Number(portText) : 0;
  if (portText && !(Number.isInteger(port) && port > 0 && port < 65536)) { $("#smb-port").focus(); return; }
  const config = { ...smbForm(), user: $("#smb-user").value.trim(), password: $("#smb-pw").value };
  const domain = $("#smb-domain").value.trim();
  if (domain) config.domain = domain;
  if (port && port !== 445) config.port = port;
  const btn = $("#smb-submit");
  btn.disabled = true;
  $("#smb-error").hidden = true;
  try {
    const res = await api("POST", "api/destinations", { name: $("#smb-name").value.trim(), kind: "smb", config, ...readLimits("smb") });
    smbDlg.close();
    toast(t("dests.added", { name: res.name }), "ok");
    loadDests(true);
  } catch (e) {
    $("#smb-error").textContent = e.message;
    $("#smb-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
}

$("#smb-btn").addEventListener("click", () => { closeAddMenu(); openSmb(); });
$("#smb-form").addEventListener("submit", (e) => { e.preventDefault(); submitSmb(); });
for (const id of ["host", "share", "dir"]) $("#smb-" + id).addEventListener("input", showSmbPath);

/* -- The add menu --------------------------------------------------------- */

function closeAddMenu() {
  $("#dest-add-menu").hidden = true;
  $("#dest-add-btn").setAttribute("aria-expanded", "false");
}

$("#dest-add-btn").addEventListener("click", (e) => {
  const open = $("#dest-add-menu").hidden;
  $("#dest-add-menu").hidden = !open;
  $("#dest-add-btn").setAttribute("aria-expanded", String(open));
  // from the keyboard: on the first choice
  if (open && e.detail === 0) $("#dest-add-menu .add-item").focus();
});
document.addEventListener("click", (e) => {
  if (!e.target.closest(".add-menu")) closeAddMenu();
});
document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && !$("#dest-add-menu").hidden) { e.stopPropagation(); closeAddMenu(); $("#dest-add-btn").focus(); }
}, true);

/* -- Pairing a client ----------------------------------------------------- */

// deletePairing: the code of a client waiting for its pairing pairs nothing
// anymore
async function deletePairing(p) {
  const ok = await ask({
    title: t("dests.pairing.cancel_title"),
    text: t("dests.pairing.cancel_text", { name: p.name }),
    ok: t("dests.pairing.cancel"),
  });
  if (!ok) return;
  try {
    await api("DELETE", `api/agents/pairings/${p.id}`);
  } catch (e) {
    toast(e.message, "bad");
  }
  loadDests();
}

const pairDlg = $("#pair-dlg");
let pairing = null; // {name} while waiting for the client

function serverURL() {
  return new URL(".", location.href).href.replace(/\/$/, "");
}

function openPair() {
  pairing = null;
  $("#pair-step1").hidden = false;
  $("#pair-step2").hidden = true;
  $("#pair-submit").hidden = false;
  $("#pair-submit").disabled = false;
  $("#pair-close").textContent = t("common.cancel");
  $("#pair-wait").classList.remove("is-ok");
  $("#pair-wait-text").textContent = t("dests.pair.waiting");
  $("#pair-name").value = (state.dests || []).length ? "" : t("dests.pair.default_name");
  fillLimits("pair", null);
  pairDlg.showModal();
  $("#pair-name").focus();
}

async function submitPair() {
  const name = $("#pair-name").value.trim();
  if (!name) { $("#pair-name").focus(); return; }
  $("#pair-submit").disabled = true;
  try {
    const res = await api("POST", "api/agents/pair", { name, ...readLimits("pair") });
    pairing = { name };
    $("#pair-code").textContent = res.code;
    $("#pair-cmd").textContent = [
      "docker run -d --name wdd-client --restart unless-stopped \\",
      '  --user "$(id -u):$(id -g)" \\',
      "  -v " + t("dests.pair.cmd_path") + ":/downloads \\",
      "  -e WDD_URL=" + serverURL() + " \\",
      "  -e WDD_PAIR=" + res.code + " \\",
      "  " + clientImage,
    ].join("\n");
    $("#pair-step1").hidden = true;
    $("#pair-step2").hidden = false;
    $("#pair-submit").hidden = true;
    $("#pair-close").textContent = t("common.close");
    loadDests();
  } catch (e) {
    toast(e.message, "bad");
    $("#pair-submit").disabled = false;
  }
}

// the new client shows up as a connected destination of that name
function checkPaired() {
  if (!pairing || pairing.done) return;
  const d = (state.dests || []).find((x) => x.kind === "agent" && x.name.startsWith(pairing.name) && x.status && x.status.online);
  if (!d) return;
  pairing.done = true;
  $("#pair-wait").classList.add("is-ok");
  $("#pair-wait-text").textContent = t("dests.pair.connected", { name: d.name });
  toast(t("dests.pair.connected_toast", { name: d.name }), "ok");
}

$("#pair-form").addEventListener("submit", (e) => { e.preventDefault(); submitPair(); });
$("#pair-btn").addEventListener("click", () => { closeAddMenu(); openPair(); });
$("#pair-copy").addEventListener("click", async () => {
  try {
    await navigator.clipboard.writeText($("#pair-cmd").textContent);
    toast(t("dests.pair.cmd_copied"), "ok");
  } catch (e) {
    getSelection().selectAllChildren($("#pair-cmd"));
  }
});
