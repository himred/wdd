"use strict";

/* -- Statistics of the finished jobs ------------------------------------- */

const tz = Intl.DateTimeFormat().resolvedOptions().timeZone;
const form = $("#filters");
const SVGNS = "http://www.w3.org/2000/svg";
const SLOTS = 6; // categorical colors, one per debrid plugin; past them, series share the "other" gray

const S = { me: null, data: null, seq: 0 };

function el(tag, cls, text) {
  const e = document.createElement(tag);
  if (cls) e.className = cls;
  if (text !== undefined) e.textContent = text;
  return e;
}

function svg(tag, attrs) {
  const e = document.createElementNS(SVGNS, tag);
  for (const k in attrs) e.setAttribute(k, attrs[k]);
  return e;
}


/* -- Period and loading --------------------------------------------------- */

// a single day, today or yesterday, goes by hour
const ONE_DAY = { today: 0, yesterday: 1 };

function daysParam() {
  const v = form.elements.days.value;
  if (v in ONE_DAY) return "1";
  if (v !== "year") return v;
  const now = new Date();
  return String(Math.floor((now - new Date(now.getFullYear(), 0, 1)) / 86400000) + 1);
}

async function load() {
  const seq = ++S.seq;
  const p = new URLSearchParams({ days: daysParam(), tz });
  if (ONE_DAY[form.elements.days.value]) p.set("back", String(ONE_DAY[form.elements.days.value]));
  const u = form.elements.user.value;
  if (u) p.set("user", u);
  const addr = new URLSearchParams({ days: form.elements.days.value });
  if (u && u !== "all") addr.set("user", u);
  history.replaceState(null, "", "?" + addr);
  $("#stats").classList.add("is-loading");
  try {
    const d = await api("GET", "api/stats?" + p);
    if (seq !== S.seq) return;
    S.data = d;
    render();
  } catch (e) {
    if (seq === S.seq) toast(e.message, "bad");
  } finally {
    if (seq === S.seq) $("#stats").classList.remove("is-loading");
  }
}

/* -- Units ---------------------------------------------------------------- */

// niceStep rounds a raw tick step up to 1, 2, 2.5 or 5 times a power of ten
function niceStep(x) {
  if (!(x > 0)) return 1;
  const p = Math.pow(10, Math.floor(Math.log10(x)));
  const f = x / p;
  return (f <= 1 ? 1 : f <= 2 ? 2 : f <= 2.5 ? 2.5 : f <= 5 ? 5 : 10) * p;
}

// axisScale picks one unit for a whole axis and clean ticks in it
function axisScale(max, kind) {
  let base = 1024;
  let units = [t("stats.unit_b"), t("stats.unit_kb"), t("stats.unit_mb"), t("stats.unit_gb"), t("stats.unit_tb")];
  let mult = 1;
  if (kind === "rate") {
    if (pref("speed") === "bits") {
      units = ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"];
      mult = 8;
    } else {
      units = units.map((x) => x + "/s");
    }
  }
  let v = max * mult;
  let i = 0;
  while (v >= base && i < units.length - 1) { v /= base; i++; }
  const div = Math.pow(base, i) / mult;
  const step = niceStep(v / 4);
  const top = Math.max(step, Math.ceil(v / step - 1e-9) * step);
  return { div, unit: units[i], step, top };
}

function fmtValue(v, kind) {
  if (kind === "rate") return fmtSpeed(v);
  if (kind === "count") return nf0.format(v);
  return fmtBytes(v);
}

/* -- Tooltip -------------------------------------------------------------- */

const tip = $("#viz-tip");

function showTip(target, title, rows, evt) {
  tip.replaceChildren(el("div", "viz-tip-title", title));
  for (const r of rows) {
    const line = el("div", "viz-tip-row");
    // every row has the room of the key, the values align
    const k = el("span", "viz-tip-key");
    if (r.color) k.style.background = r.color;
    line.append(k);
    line.append(el("strong", "", r.value));
    if (r.name) line.append(el("span", "viz-tip-name", r.name));
    tip.append(line);
  }
  tip.hidden = false;
  const box = target.getBoundingClientRect();
  const x = evt && evt.clientX !== undefined ? evt.clientX : box.left + box.width / 2;
  const y = evt && evt.clientY !== undefined ? evt.clientY : box.top;
  const w = tip.offsetWidth;
  const h = tip.offsetHeight;
  // the pointer is in screen pixels, the tip in those of the zoomed page
  const z = pageZoom();
  const px = x / z, py = y / z, pw = innerWidth / z;
  let left = px + 14;
  if (left + w > pw - 8) left = px - w - 14;
  let top = py - h - 12;
  if (top < 8) top = py + 18;
  tip.style.left = Math.max(8, left) + "px";
  tip.style.top = top + "px";
}

function hideTip() { tip.hidden = true; }

function hover(target, fill) {
  const on = (e) => { target.classList.add("is-hot"); showTip(target, ...fill(), e); };
  const off = () => { target.classList.remove("is-hot"); hideTip(); };
  target.addEventListener("pointermove", on);
  target.addEventListener("pointerleave", off);
  target.addEventListener("focusin", on);
  target.addEventListener("focusout", off);
}

/* -- Table view ----------------------------------------------------------- */

function tableView(card, head, rows) {
  const tbl = el("table", "viz-tbl");
  const tr = el("tr");
  head.forEach((h, i) => tr.append(el("th", i ? "num" : "", h)));
  const thead = el("thead");
  thead.append(tr);
  const tbody = el("tbody");
  for (const r of rows) {
    const line = el("tr");
    r.forEach((c, i) => line.append(el("td", i ? "num" : "", c)));
    tbody.append(line);
  }
  tbl.append(thead, tbody);
  $(".viz-table > div", card).replaceChildren(tbl);
  $(".viz-table", card).hidden = !rows.length;
}

function noData(plot, text) {
  plot.replaceChildren(el("p", "viz-none", text || t("stats.no_data")));
}

/* -- Columns over time ---------------------------------------------------- */

const dayFmt = new Intl.DateTimeFormat(LOCALE, { day: "2-digit", month: "2-digit" });
const monthFmt = new Intl.DateTimeFormat(LOCALE, { month: "short", year: "2-digit" });
const dayLong = new Intl.DateTimeFormat(LOCALE, { weekday: "long", day: "numeric", month: "long", year: "numeric" });
const monthLong = new Intl.DateTimeFormat(LOCALE, { month: "long", year: "numeric" });

function hourText(d) {
  return t("stats.hour", { h: String(d.getHours()).padStart(2, "0") });
}

function bucketLabel(b, long) {
  const d = new Date(b.start * 1000);
  if (S.data.unit === "hour") {
    if (!long) return hourText(d);
    return dayLong.format(d) + ", " + hourText(d) + "-" + hourText(new Date(d.getTime() + 3600000));
  }
  if (S.data.unit === "month") return (long ? monthLong : monthFmt).format(d);
  return (long ? dayLong : dayFmt).format(d);
}

// topPath is a column with its data end rounded and its base square
function topPath(x, y, w, h, r) {
  r = Math.min(r, w / 2, h);
  return `M${x},${y + h}V${y + r}Q${x},${y} ${x + r},${y}H${x + w - r}Q${x + w},${y} ${x + w},${y + r}V${y + h}Z`;
}

// columns draws one column per bucket, its series stacked
function columns(plot, series, kind, label) {
  const buckets = S.data.buckets;
  const totals = buckets.map((_, i) => series.reduce((s, x) => s + (x.values[i] || 0), 0));
  const max = Math.max(0, ...totals);
  if (!max) return noData(plot);

  const W = Math.max(280, plot.clientWidth);
  const H = 230;
  const sc = axisScale(max, kind);
  const ticks = [];
  for (let v = 0; v <= sc.top + 1e-9; v += sc.step) ticks.push(v);
  const tickText = (v) => nf1.format(v) + "\u00a0" + sc.unit;
  const left = 12 + 7 * Math.max(...ticks.map((v) => tickText(v).length));
  const top = 18;
  const bottom = 24;
  const pw = W - left - 4;
  const ph = H - top - bottom;
  const y = (v) => top + ph - (v / sc.div / sc.top) * ph;

  const root = svg("svg", { class: "viz-svg", viewBox: `0 0 ${W} ${H}`, width: W, height: H, role: "img", "aria-label": label });
  for (const v of ticks) {
    const yy = Math.round(y(v * sc.div)) + 0.5;
    root.append(svg("line", { class: v ? "viz-grid" : "viz-base", x1: left, x2: left + pw, y1: yy, y2: yy }));
    const tx = svg("text", { class: "viz-tick", x: left - 8, y: yy + 4, "text-anchor": "end" });
    tx.textContent = tickText(v);
    root.append(tx);
  }

  const n = buckets.length;
  const band = pw / n;
  const bw = Math.max(2, Math.min(24, band * 0.72));
  const every = Math.max(1, Math.ceil(52 / band));
  const best = totals.indexOf(max);

  buckets.forEach((b, i) => {
    const cx = left + band * i + band / 2;
    const g = svg("g", { class: "viz-col" });
    const hit = svg("rect", { class: "viz-hit", x: left + band * i, y: top, width: band, height: ph });
    g.append(hit);
    let base = top + ph;
    const parts = series.map((s) => ({ s, v: s.values[i] || 0 })).filter((p) => p.v > 0);
    parts.forEach((p, k) => {
      const h = (p.v / sc.div / sc.top) * ph;
      const last = k === parts.length - 1;
      const gap = last ? 0 : 2;
      if (h - gap >= 0.5) {
        const shape = last
          ? svg("path", { d: topPath(cx - bw / 2, base - h, bw, h, 4) })
          : svg("rect", { x: cx - bw / 2, y: base - h + gap, width: bw, height: h - gap });
        shape.style.fill = p.s.color;
        g.append(shape);
      }
      base -= h;
    });
    if ((n - 1 - i) % every === 0) {
      const tx = svg("text", { class: "viz-tick", x: cx, y: H - 6, "text-anchor": "middle" });
      tx.textContent = bucketLabel(b, false);
      root.append(tx);
    }
    if (i === best) {
      const tx = svg("text", { class: "viz-label", x: cx, y: base - 6, "text-anchor": i < 2 ? "start" : i > n - 3 ? "end" : "middle" });
      if (i < 2) tx.setAttribute("x", cx - bw / 2);
      if (i > n - 3) tx.setAttribute("x", cx + bw / 2);
      tx.textContent = fmtValue(max, kind);
      root.append(tx);
    }
    hit.setAttribute("tabindex", "0");
    hit.setAttribute("aria-label", t("stats.label_value", { label: bucketLabel(b, true), value: fmtValue(totals[i], kind) }));
    hover(g, () => {
      const rows = series.length > 1
        ? series.filter((s) => s.values[i]).map((s) => ({ color: s.color, value: fmtValue(s.values[i], kind), name: s.name }))
        : [];
      if (series.length > 1 && rows.length > 1) rows.push({ value: fmtValue(totals[i], kind), name: t("stats.in_total") });
      if (!rows.length) rows.push({ value: totals[i] ? fmtValue(totals[i], kind) : "\u2014", name: series.length > 1 ? "" : series[0].name });
      if (b.done) rows.push({ value: t("stats.files", { n: b.done }) });
      if (b.failed) rows.push({ value: t("stats.failures", { n: b.failed }) });
      return [bucketLabel(b, true), rows];
    });
    root.append(g);
  });
  plot.replaceChildren(root);
}

function legend(box, series) {
  box.replaceChildren(...series.map((s) => {
    const it = el("span", "viz-key");
    const sw = el("span", "viz-swatch");
    sw.style.background = s.color;
    it.append(sw, document.createTextNode(s.name));
    return it;
  }));
  box.hidden = series.length < 2;
}

/* -- Ranked bars ---------------------------------------------------------- */

// ranks draws one horizontal bar per row, largest first; past max rows the
// tail folds into "Others"
function ranks(plot, rows, opt) {
  const { kind, max = 10, name = (r) => r.key, color = "var(--viz-1)" } = opt;
  let list = rows.filter((r) => opt.value(r) > 0);
  if (!list.length) return noData(plot, opt.empty);
  list.sort((a, b) => opt.value(b) - opt.value(a));
  if (list.length > max && opt.fold) {
    const tail = list.slice(max - 1);
    list = list.slice(0, max - 1);
    list.push(opt.fold(tail));
  } else {
    list = list.slice(0, max);
  }
  const top = opt.value(list[0]);
  const box = el("div", "rank");
  for (const r of list) {
    const v = opt.value(r);
    const line = el("div", "rank-row" + (r.other ? " is-other" : ""));
    line.tabIndex = 0;
    const bar = el("span", "rank-bar");
    bar.style.width = Math.max(0.5, (100 * v) / top) + "%";
    bar.style.background = r.other ? "var(--viz-other)" : color;
    const track = el("span", "rank-track");
    track.append(bar);
    line.append(el("span", "rank-name", r.other ? r.key : name(r)), track, el("span", "rank-val", fmtValue(v, kind)));
    line.setAttribute("aria-label", t("stats.label_value", { label: r.other ? r.key : name(r), value: fmtValue(v, kind) }));
    hover(line, () => [r.other ? r.key : name(r), opt.tip(r)]);
    box.append(line);
  }
  plot.replaceChildren(box);
}

function foldVolume(tail) {
  const o = { key: t("stats.others", { count: tail.length }), other: true, bytes: 0, count: 0, secs: 0 };
  for (const r of tail) { o.bytes += r.bytes; o.count += r.count; }
  return o;
}

function volumeTip(r) {
  const out = [{ value: fmtBytes(r.bytes) }, { value: t("stats.files", { n: r.count }) }];
  if (r.rate) out.push({ value: fmtSpeed(r.rate), name: t("stats.average") });
  return out;
}

function rateTip(r) {
  return [{ value: fmtSpeed(r.rate), name: t("stats.average") }, { value: fmtBytes(r.bytes) }, { value: t("stats.files", { n: r.count }) }];
}

/* -- Render --------------------------------------------------------------- */

function pluginName(id) {
  if (id === "none") return t("stats.not_unrestricted");
  return S.data.names[id] || id;
}

// colorOf gives each debrid plugin the same slot whatever the period shows
function colorOf(id) {
  const ids = Object.keys(S.data.names).filter((k) => k !== "none").sort();
  const i = ids.indexOf(id);
  return i >= 0 && i < SLOTS ? "var(--viz-" + (i + 1) + ")" : "var(--viz-other)";
}

function kpi(label, value, sub) {
  const box = el("div", "kpi");
  box.append(el("div", "kpi-label", label), el("div", "kpi-value", value));
  if (sub) box.append(el("div", "kpi-sub", sub));
  return box;
}

function periodText() {
  const o = form.elements.days.selectedOptions[0];
  return o ? o.textContent.toLowerCase() : "";
}

function unitText(u) {
  return u === "month" ? t("stats.per_month") : u === "hour" ? t("stats.per_hour") : t("stats.per_day");
}

function unitHead(u) {
  return u === "month" ? t("stats.head_month") : u === "hour" ? t("stats.head_hour") : t("stats.head_day");
}

function render() {
  const d = S.data;
  const tot = d.totals;
  const days = Math.max(1, d.days);
  const per = periodText();

  const tries = tot.done + tot.failed;
  $("#kpis").replaceChildren(
    kpi(t("stats.volume"), fmtBytes(tot.bytes), per),
    kpi(t("stats.files_head"), nf0.format(tot.done), tot.hidden ? t("stats.hidden", { n: tot.hidden }) : ""),
    d.unit === "hour"
      ? kpi(t("stats.per_hour"), fmtBytes(tot.bytes / Math.max(1, d.hours)), t("stats.over_hours", { n: Math.max(1, d.hours) }))
      : kpi(t("stats.per_day"), fmtBytes(tot.bytes / days), t("stats.over_days", { n: days })),
    kpi(t("stats.avg_rate"), tot.rate ? fmtSpeed(tot.rate) : "\u2014", t("stats.finished")),
    kpi(t("stats.failures_head"), nf0.format(tot.failed),
      (tries ? t("stats.fail_pct", { pct: nf0.format((100 * tot.failed) / tries) }) : "") + (tot.canceled ? SEP + t("stats.canceled", { n: tot.canceled }) : "")),
  );

  // volume over time, one series per debrid plugin
  const ids = [...new Set(d.buckets.flatMap((b) => Object.keys(b.bytes)))].sort();
  const series = ids.map((id) => ({ key: id, name: pluginName(id), color: colorOf(id), values: d.buckets.map((b) => b.bytes[id] || 0) }));
  const vol = $("#viz-volume");
  $(".viz-sub", vol).textContent = unitText(d.unit) + SEP + t("stats.total_value", { value: fmtBytes(tot.bytes) });
  legend($(".viz-legend", vol), series);
  columns($(".viz-plot", vol), series.length ? series : [{ name: "", color: "var(--viz-1)", values: [] }], "bytes", t("stats.volume"));
  tableView(vol, [unitHead(d.unit), ...series.map((s) => s.name), t("stats.files_head"), t("stats.failures_head")],
    d.buckets.filter((b) => b.done || b.failed).map((b) => [bucketLabel(b, false), ...series.map((s) => fmtBytes(b.bytes[s.key] || 0)), nf0.format(b.done), nf0.format(b.failed)]));

  const rate = $("#viz-rate");
  $(".viz-sub", rate).textContent = unitText(d.unit) + SEP + t("stats.rate_help");
  columns($(".viz-plot", rate), [{ name: t("stats.average"), color: "var(--viz-1)", values: d.buckets.map((b) => b.rate) }], "rate", t("stats.avg_rate"));
  tableView(rate, [unitHead(d.unit), t("stats.rate_head")],
    d.buckets.filter((b) => b.rate).map((b) => [bucketLabel(b, false), fmtSpeed(b.rate)]));

  const byVolume = (id, rows, opt) => {
    const card = $(id);
    ranks($(".viz-plot", card), rows, { kind: "bytes", value: (r) => r.bytes, fold: foldVolume, tip: volumeTip, ...opt });
    $(".viz-sub", card).textContent = rows.length ? opt.count(rows.length) : "";
    tableView(card, [opt.head, t("stats.volume_head"), t("stats.files_head"), t("stats.rate_head")],
      rows.map((r) => [(opt.name || ((x) => x.key))(r), fmtBytes(r.bytes), nf0.format(r.count), r.rate ? fmtSpeed(r.rate) : "\u2014"]));
  };
  const byRate = (id, rows, opt) => {
    const card = $(id);
    ranks($(".viz-plot", card), rows, { kind: "rate", value: (r) => r.rate || 0, tip: rateTip, empty: t("stats.no_rate"), ...opt });
    $(".viz-sub", card).textContent = rows.filter((r) => r.rate).length > 10 ? t("stats.top10") : "";
    tableView(card, [opt.head, t("stats.rate_head"), t("stats.volume_head")],
      rows.filter((r) => r.rate).sort((a, b) => b.rate - a.rate).map((r) => [(opt.name || ((x) => x.key))(r), fmtSpeed(r.rate), fmtBytes(r.bytes)]));
  };

  byVolume("#viz-sites", d.sites, { head: t("stats.site_head"), count: (n) => t("stats.sites", { n }) });
  byRate("#viz-sites-rate", d.sites, { head: t("stats.site_head") });
  const pn = (r) => pluginName(r.key);
  byVolume("#viz-plugins", d.plugins, { head: t("stats.debrider_head"), count: (n) => t("stats.debriders", { n }), name: pn });
  byRate("#viz-plugins-rate", d.plugins, { head: t("stats.debrider_head"), name: pn });

  const users = $("#viz-users");
  users.hidden = !d.users;
  if (d.users) byVolume("#viz-users", d.users, { head: t("stats.user_head"), count: (n) => t("stats.users", { n }) });

  const errs = $("#viz-errors");
  const en = (r) => ERROR_LABEL[r.key] || r.key;
  ranks($(".viz-plot", errs), d.errors, {
    kind: "count", value: (r) => r.count, name: en, empty: t("stats.no_failures"),
    fold: (tail) => ({ key: t("stats.others", { count: tail.length }), other: true, count: tail.reduce((s, r) => s + r.count, 0) }),
    tip: (r) => [{ value: t("stats.failures", { n: r.count }) }],
  });
  $(".viz-sub", errs).textContent = tot.failed ? t("stats.failures", { n: tot.failed }) : "";
  tableView(errs, [t("stats.cause_head"), t("stats.failures_head")], d.errors.map((r) => [en(r), nf0.format(r.count)]));
}

/* -- Controls ------------------------------------------------------------- */

form.addEventListener("input", load);
form.addEventListener("submit", (e) => e.preventDefault());

let resizing = 0;
let lastWidth = innerWidth;
addEventListener("resize", () => {
  if (innerWidth === lastWidth) return;
  lastWidth = innerWidth;
  clearTimeout(resizing);
  resizing = setTimeout(() => S.data && render(), 120);
});

addEventListener("storage", (e) => {
  if (e.key === prefKey("theme")) applyThemeAttr();
  if (e.key === prefKey("speed") && S.data) render();
});

addEventListener("scroll", hideTip, { passive: true });

/* -- Start ---------------------------------------------------------------- */

async function start() {
  S.me = await meP;
  setupAccounts(S.me);
  const p = new URLSearchParams(location.search);
  const days = form.elements.days;
  if ([...days.options].some((o) => o.value === p.get("days"))) days.value = p.get("days");
  if (S.me.role === "admin") {
    const users = await api("GET", "api/users").catch(() => []);
    const sel = form.elements.user;
    sel.append(new Option(t("stats.all_users"), "all"));
    for (const u of users) if (u.role !== "admin") sel.append(new Option(u.name, String(u.id)));
    sel.value = "all";
    if ([...sel.options].some((o) => o.value === p.get("user"))) sel.value = p.get("user");
    $("#user-box").hidden = false;
  }
  load();
}

start();
