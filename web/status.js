"use strict";

// state page: the destination of the files with its log, then every debrid
// account with the detail of its state (to who sees them)

// open: the accounts whose tile is enlarged, with the detail of the quotas
// ip: the public address of the server
// logs: destination id -> its last lines; logN: how many are shown;
// logOpen: the destinations whose log is open (closed at first)
const ST = { me: null, accts: [], dests: [], users: [], ip: null, open: new Set(), logs: new Map(), logN: new Map(), logOpen: new Set() };
const LOG_FIRST = 15;
const LOG_MORE = 50;

function icon(name) {
  const svg = document.createElementNS("http://www.w3.org/2000/svg", "svg");
  const use = document.createElementNS("http://www.w3.org/2000/svg", "use");
  use.setAttribute("href", "#" + name);
  svg.append(use);
  return svg;
}

async function load() {
  const admin = ST.me.role === "admin";
  // without the accounts, a user sees his destination and its log only
  const accts = ST.me.show_accounts;
  try {
    [ST.accts, ST.dests, ST.users, ST.ip] = await Promise.all([
      accts ? api("GET", "api/accounts") : [],
      api("GET", "api/destinations"),
      admin ? api("GET", "api/users") : [],
      accts ? api("GET", "api/publicip").catch((e) => ({ error: e.message })) : null,
    ]);
  } catch (e) {
    toast(e.message, "bad");
    return;
  }
  // the browser of the users keeps nothing: only the destination of a user
  // who downloads with it
  if (admin) ST.dests = ST.dests.filter((d) => d.kind !== "direct");
  // the logs read only when open
  await Promise.all(ST.dests.filter((d) => ST.logOpen.has(d.id)).map(loadLog));
  renderIP();
  renderStateDests();
  render();
}

// renderIP: the address the sites see, to check the VPN
function renderIP() {
  const grid = $("#ip-grid");
  const v = ST.ip;
  $("#ip-title").hidden = !v;
  if (!v) {
    grid.replaceChildren();
    return;
  }
  const card = document.createElement("section");
  card.className = "state-card";
  const head = document.createElement("header");
  head.className = "state-head";
  const dot = document.createElement("span");
  dot.className = "state-dot is-" + (v.ip ? "ok" : "bad");
  const name = document.createElement("h2");
  name.textContent = t("status.ip.title");
  const kind = document.createElement("span");
  kind.className = "status-kind";
  kind.textContent = "ifconfig.me";
  head.append(dot, name, kind);
  const rows = document.createElement("div");
  rows.className = "state-rows";
  if (v.ip) rows.append(statusRow(t("status.ip.address"), v.ip));
  else rows.append(statusRow(t("status.state"), t("status.ip.unreadable", { error: v.error || t("status.ip.no_answer") }), "bad"));
  if (v.at) rows.append(statusRow(t("status.ip.read"), ago(v.at) + (v.ms ? SEP + t("status.in_ms", { ms: v.ms }) : "")));
  card.append(head, rows);
  grid.replaceChildren(card);
}

// ago: a recent moment to the second, as the liveness checks of a client
function ago(iso) {
  const s = Math.round((Date.now() - new Date(iso)) / 1000);
  return s < 60 ? t("status.seconds_ago", { s: Math.max(0, s) }) : fmtWhen(iso);
}

function diskRow(label, free, total) {
  if (!(total > 0)) return statusRow(label, t("status.disk.unknown"));
  return statusRow(label, gauge((total - free) / total, t("status.disk.free", { free: fmtBytes(free), total: fmtBytes(total) })), diskLevel(free, total));
}

function destRows(d) {
  const st = d.status || {};
  const rows = [];
  if (d.kind === "direct") {
    rows.push(statusRow(t("status.state"), t("status.dest.always")));
    rows.push(statusRow(t("status.dest.files"), t("status.dest.direct_files")));
    return rows;
  }
  if (!st.online) rows.push(statusRow(t("status.state"), destErrorText(d), "bad"));
  else rows.push(statusRow(t("status.state"), t("status.dest.online")));
  if (d.kind === "agent" && st.online) {
    if (d.version) rows.push(statusRow(t("status.dest.version"), "wdd-client " + d.version));
    if (d.since) rows.push(statusRow(t("status.dest.connected"), fmtWhen(d.since)));
    if (d.beat) {
      // a check every 30 s: none for 90 s, the tunnel is about to close
      const old = Date.now() - new Date(d.beat) > 90 * 1000;
      rows.push(statusRow(t("status.dest.heartbeat"), ago(d.beat) + (d.beat_ms ? SEP + t("status.dest.rtt", { ms: d.beat_ms }) : ""), old ? "warn" : ""));
    }
    if (d.remote) rows.push(statusRow("IP", d.remote));
  }
  if (d.kind === "sftp" && d.config) {
    rows.push(statusRow(t("status.dest.server"), d.config.user + "@" + d.config.host + (d.config.port && d.config.port !== 22 ? ":" + d.config.port : "")));
    rows.push(statusRow(t("status.dest.folder"), d.config.dir || "/"));
  }
  if (st.online) {
    if (d.ms) rows.push(statusRow(t("status.dest.response"), t("status.in_ms", { ms: d.ms })));
    if (st.total > 0) rows.push(diskRow(t("status.dest.disk"), st.free, st.total));
    else if (st.error) rows.push(statusRow(t("status.dest.disk"), t("status.disk.unknown"), "warn"));
    for (const a of d.archives || []) {
      const label = t("status.dest.archive", { name: a.name });
      if (a.error) rows.push(statusRow(label, a.error, "warn"));
      else rows.push(diskRow(label, a.free, a.total));
    }
  }
  const limits = destLimitsText(d);
  if (limits.length) rows.push(statusRow(t("status.dest.limits"), limits.join(SEP)));
  const users = ST.users.filter((u) => u.destination_id === d.id).map((u) => u.name);
  if (ST.me.role === "admin") rows.push(statusRow(t("status.dest.users"), users.length ? users.join(", ") : t("status.dest.no_users")));
  return rows;
}

// cardLevel: the state of a destination, its archive disks included
function cardLevel(d) {
  if (d.kind === "direct") return "ok";
  const rank = { ok: 0, warn: 1, bad: 2 };
  let lvl = destLevel(d);
  for (const a of d.archives || []) {
    const l = a.error ? "warn" : diskLevel(a.free, a.total);
    if (rank[l] > rank[lvl]) lvl = l;
  }
  return lvl;
}

// loadLog reads the last lines of a destination, as many as shown
async function loadLog(d) {
  const n = ST.logN.get(d.id) || LOG_FIRST;
  try {
    ST.logs.set(d.id, await api("GET", "api/destinations/" + d.id + "/log?limit=" + n));
  } catch (e) {
    ST.logs.set(d.id, { entries: [], total: 0, error: e.message });
  }
}

const LOG_DOT = { warn: "warn", error: "bad" };

// logBox: the log of a destination, closed at first, newest first once
// opened; to the admin, a link to the whole log of this destination
function logBox(d) {
  const open = ST.logOpen.has(d.id);
  const log = ST.logs.get(d.id) || { entries: [], total: 0 };
  const box = document.createElement("div");
  box.className = "dest-log" + (open ? " is-open" : "");
  const head = document.createElement("div");
  head.className = "dest-log-head";
  const toggle = document.createElement("button");
  toggle.type = "button";
  toggle.className = "dest-log-toggle";
  toggle.setAttribute("aria-expanded", String(open));
  toggle.append(icon(open ? "i-minus" : "i-plus"), document.createTextNode(t("status.log.title")));
  toggle.title = open ? t("status.log.close") : t("status.log.open");
  toggle.addEventListener("click", async () => {
    if (ST.logOpen.has(d.id)) {
      ST.logOpen.delete(d.id);
    } else {
      ST.logOpen.add(d.id);
      toggle.disabled = true;
      await loadLog(d);
    }
    renderStateDests();
  });
  head.append(toggle);
  if (ST.me.role === "admin") {
    const all = document.createElement("a");
    all.href = "log?dest=" + d.id;
    all.textContent = t("status.log.all");
    head.append(all);
  }
  box.append(head);
  if (!open) return box;
  if (!log.entries.length) {
    const p = document.createElement("p");
    p.className = "dest-log-empty";
    p.textContent = log.error ? t("status.log.unreadable", { error: log.error }) : t("status.log.empty");
    box.append(p);
    return box;
  }
  const list = document.createElement("ol");
  list.className = "dest-log-list";
  for (const e of log.entries) {
    const li = document.createElement("li");
    const dot = document.createElement("span");
    dot.className = "state-dot is-" + (LOG_DOT[e.level] || "ok");
    dot.title = LOG_LEVEL[e.level] || e.level;
    const tm = document.createElement("time");
    tm.dateTime = e.at;
    tm.textContent = fmtLogTime(e.at);
    const txt = document.createElement("span");
    txt.className = "log-text";
    txt.textContent = e.message;
    li.append(dot, tm, txt);
    list.append(li);
  }
  box.append(list);
  if (log.total > log.entries.length) {
    const more = document.createElement("div");
    more.className = "hist-more";
    const b = document.createElement("button");
    b.type = "button";
    b.className = "btn btn-ghost btn-small";
    b.textContent = t("status.log.more", { count: log.total - log.entries.length });
    b.addEventListener("click", async () => {
      b.disabled = true;
      ST.logN.set(d.id, log.entries.length + LOG_MORE);
      await loadLog(d);
      renderStateDests();
    });
    more.append(b);
    box.append(more);
  }
  return box;
}

function destCard(d) {
  const card = document.createElement("section");
  card.className = "state-card";
  const head = document.createElement("header");
  head.className = "state-head";
  const dot = document.createElement("span");
  dot.className = "state-dot is-" + cardLevel(d);
  const name = document.createElement("h2");
  name.textContent = d.name;
  const kind = document.createElement("span");
  kind.className = "status-kind";
  kind.textContent = KIND_LABEL[d.kind] || d.kind;
  head.append(dot, name, kind);
  const rows = document.createElement("div");
  rows.className = "state-rows";
  rows.append(...destRows(d));
  card.append(head, rows, logBox(d));
  return card;
}

function renderStateDests() {
  const grid = $("#dest-grid");
  grid.replaceChildren(...ST.dests.map(destCard));
  $("#dest-title").hidden = !ST.dests.length;
  $("#dest-title").textContent = t("status.dest_title", { n: ST.dests.length });
  // the accounts named as soon as another section is above them
  $("#acct-title").hidden = !ST.me.show_accounts || (!ST.dests.length && !ST.ip);
}

function render() {
  const grid = $("#state-grid");
  grid.replaceChildren();
  $("#state-empty").hidden = ST.accts.length > 0 || !ST.me.show_accounts;
  const count = { ok: 0, warn: 0, bad: 0, idle: 0 };
  for (const a of ST.accts) {
    const st = acctState(a);
    count[st.level]++;
    const card = document.createElement("section");
    card.className = "state-card";
    const head = document.createElement("header");
    head.className = "state-head";
    const dot = document.createElement("span");
    dot.className = "state-dot is-" + st.level;
    const name = document.createElement("h2");
    name.textContent = acctName(a);
    head.append(dot, name);
    if (a.label) {
      const kind = document.createElement("span");
      kind.className = "status-kind";
      kind.textContent = a.plugin_name || a.plugin;
      head.append(kind);
    }
    const rows = document.createElement("div");
    rows.className = "state-rows";
    rows.append(...accountRows(a));
    card.append(head, rows);
    const quotas = quotaRows(a);
    if (quotas.length) {
      const open = ST.open.has(a.id);
      const more = document.createElement("button");
      more.type = "button";
      more.className = "btn-icon state-more";
      more.title = open ? t("status.acct.collapse") : t("status.acct.see_limits", { n: quotas.length });
      more.setAttribute("aria-label", more.title);
      more.setAttribute("aria-expanded", String(open));
      more.append(icon(open ? "i-minus" : "i-plus"));
      more.addEventListener("click", () => {
        if (ST.open.has(a.id)) ST.open.delete(a.id); else ST.open.add(a.id);
        render();
      });
      head.append(more);
      if (open) {
        card.classList.add("is-open");
        const box = document.createElement("div");
        box.className = "state-quotas";
        box.append(...quotas);
        card.append(box);
      }
    }
    grid.append(card);
  }
  sameHeight();
  const parts = [];
  const nd = ST.dests.length;
  const down = ST.dests.filter((d) => !(d.status || {}).online).length;
  const full = ST.dests.filter((d) => (d.status || {}).online && cardLevel(d) !== "ok").length;
  if (nd) {
    parts.push(t("status.sum.dests", { n: nd }));
    if (down) parts.push(t("status.sum.down", { n: down }));
    if (full) parts.push(t("status.sum.watch", { n: full }));
  }
  const n = ST.accts.length;
  if (n) parts.push(t("status.sum.debriders", { n }));
  if (count.bad) parts.push(t("status.sum.down", { n: count.bad }));
  if (count.warn) parts.push(t("status.sum.watch", { n: count.warn }));
  if (count.idle) parts.push(t("status.sum.disabled", { n: count.idle }));
  if (count.ok && !count.bad && !count.warn && !down && !full) parts.push(t("status.sum.all_ok"));
  $("#state-summary").textContent = parts.join(SEP);
}

// sameHeight: the closed tiles take the height of the tallest of them (an
// account in error has fewer lines), the enlarged ones grow beyond it
function sameHeight() {
  const cards = $$("#state-grid .state-card");
  for (const c of cards) c.style.minHeight = "";
  let h = 0;
  for (const c of cards) if (!c.classList.contains("is-open")) h = Math.max(h, c.offsetHeight);
  for (const c of cards) c.style.minHeight = h + "px";
}

addEventListener("resize", sameHeight);

async function start() {
  const me = await meP;
  // the page of whoever sees the accounts, or has a destination to follow
  if (!me.show_accounts && !me.destination_id) {
    location.replace("./");
    return;
  }
  ST.me = me;
  setupAccounts(me);
  load();
  // the server reads the accounts in the background; the clients are
  // checked every 30 s, the logs read again with them
  setInterval(load, 30 * 1000);
}

start();
