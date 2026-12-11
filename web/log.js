"use strict";

/* -- Log: the lines of the server, newest first (admin) ------------------- */

const PAGE = 100;
const form = $("#filters");
const FIELDS = ["q", "kind", "level", "dest", "user"];

const L = { entries: [], total: 0, seq: 0 };

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function params() {
  const p = new URLSearchParams();
  for (const k of FIELDS) {
    const v = form.elements[k].value.trim();
    if (v) p.set(k, v);
  }
  return p;
}

// the filters live in the address: /log?dest=4 from the state page
function readAddress() {
  const p = new URLSearchParams(location.search);
  for (const k of FIELDS) {
    const sel = form.elements[k];
    const v = p.get(k) || "";
    if (sel.tagName === "SELECT" && v && ![...sel.options].some((o) => o.value === v)) sel.append(new Option(v, v));
    sel.value = v;
  }
}

async function search(more) {
  const seq = ++L.seq;
  const p = params();
  history.replaceState(null, "", p.size ? "?" + p : location.pathname);
  p.set("limit", PAGE);
  p.set("offset", more ? L.entries.length : 0);
  $("#log").classList.add("is-loading");
  try {
    const r = await api("GET", "api/log?" + p);
    if (seq !== L.seq) return;
    L.entries = more ? L.entries.concat(r.entries) : r.entries;
    L.total = r.total;
    render();
  } catch (e) {
    if (seq === L.seq) toast(e.message, "bad");
  } finally {
    if (seq === L.seq) $("#log").classList.remove("is-loading");
  }
}

function row(e) {
  const tr = el("tr");
  tr.dataset.level = e.level;
  const td0 = el("td", "hist-date", fmtLogTime(e.at));
  td0.title = new Date(e.at).toLocaleString(LOCALE);
  const td1 = el("td", "log-level");
  const dot = el("span", "state-dot is-" + ({ warn: "warn", error: "bad" }[e.level] || "ok"));
  dot.title = LOG_LEVEL[e.level] || e.level;
  td1.append(dot);
  const td2 = el("td", "log-kind", LOG_KIND[e.kind] || e.kind);
  const td3 = el("td", "log-dest", e.destination || "");
  const td4 = el("td", "log-user", e.user || "");
  const td5 = el("td", "hist-file log-text", e.message);
  tr.append(td0, td1, td2, td3, td4, td5);
  return tr;
}

function render() {
  $("#log-rows").replaceChildren(...L.entries.map(row));
  $("#log").hidden = !L.entries.length;
  $("#log-empty").hidden = !!L.entries.length;
  const parts = [t("log.count", { n: L.total })];
  if (L.entries.length < L.total) parts.push(t("history.shown", { n: L.entries.length }));
  $("#log-summary").textContent = parts.join(SEP);
  $("#log-more").hidden = L.entries.length >= L.total;
}

/* -- Controls ------------------------------------------------------------- */

let typing = 0;
form.addEventListener("input", (e) => {
  clearTimeout(typing);
  typing = setTimeout(() => search(false), e.target.name === "q" ? 250 : 0);
});
form.addEventListener("submit", (e) => e.preventDefault());
form.addEventListener("reset", () => setTimeout(() => search(false)));
$("#log-more").addEventListener("click", () => search(true));

addEventListener("storage", (e) => {
  if (e.key === prefKey("theme")) applyThemeAttr();
});

/* -- Start ---------------------------------------------------------------- */

async function start() {
  const me = await meP;
  if (me.role !== "admin") {
    location.replace("./");
    return;
  }
  setupAccounts(me);
  for (const [k, v] of Object.entries(LOG_KIND)) form.elements.kind.append(new Option(v, k));
  const [users, dests] = await Promise.all([
    api("GET", "api/users").catch(() => []),
    api("GET", "api/destinations").catch(() => []),
  ]);
  for (const d of dests) form.elements.dest.append(new Option(d.name, String(d.id)));
  for (const u of users) form.elements.user.append(new Option(u.name, String(u.id)));
  readAddress();
  search(false);
  // the newest lines come in while the first page is shown
  setInterval(() => {
    if (L.entries.length <= PAGE && !document.hidden) search(false);
  }, 30 * 1000);
}

start();
