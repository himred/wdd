"use strict";

/* Shared by every page: helpers, display preferences, job labels. */

/* -- Helpers -------------------------------------------------------------- */

const $ = (sel, el = document) => el.querySelector(sel);
const $$ = (sel, el = document) => [...el.querySelectorAll(sel)];

const nf1 = new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 1 });
const nf0 = new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 0 });
const rtf = new Intl.RelativeTimeFormat(LOCALE, { numeric: "auto" });
const SEP = " \u00b7 ";

// messages of the server, for the page
const API_ERRORS = {
  "already being downloaded": t("api.already_being_downloaded"),
  "1 to 1000 links": t("api.1_to_1000_links"),
  "a client waiting for its pairing already has this name": t("api.a_client_waiting_for_its_pairing_already"),
  "a destination already has this name": t("api.a_destination_already_has_this_name"),
  "admin only": t("api.admin_only"),
  "a test of this destination is running": t("api.a_test_of_this_destination_is_running"),
  "at least one extension": t("api.at_least_one_extension"),
  "a token exists: delete it first": t("api.a_token_exists_delete_it_first"),
  "bad credentials": t("api.bad_credentials"),
  "bad id": t("api.bad_id"),
  "Direct Download is built in": t("api.direct_download_is_built_in"),
  "no directory bound on /downloads": t("api.no_directory_bound_on_downloads"),
  "file being written": t("api.file_being_written"),
  "files cannot be moved on this destination": t("api.files_cannot_be_moved_on_this_destinatio"),
  "internal error": t("api.internal_error"),
  "invalid token": t("api.invalid_token"),
  "job already finished": t("api.job_already_finished"),
  "job is not paused": t("api.job_is_not_paused"),
  "job is starting, try again": t("api.job_is_starting_try_again"),
  "login required": t("api.login_required"),
  "name: 1 to 64 characters": t("api.name_1_to_64_characters"),
  "name already used": t("api.name_already_used"),
  "name and password are required": t("api.name_and_password_are_required"),
  "name is empty or too long": t("api.name_is_empty_or_too_long"),
  "no such account": t("api.no_such_account"),
  "no such destination": t("api.no_such_destination"),
  "no such directory": t("api.no_such_directory"),
  "no such file": t("api.no_such_file"),
  "no such job": t("api.no_such_job"),
  "no such pairing (the client may have used it)": t("api.no_such_pairing_the_client_may_have_used"),
  "no such user": t("api.no_such_user"),
  "not enough free space for a test": t("api.not_enough_free_space_for_a_test"),
  "nothing to test: the files go to the browser of the user": t("api.nothing_to_test_the_files_go_to_the_brow"),
  "only a finished job can be retried": t("api.only_a_finished_job_can_be_retried"),
  "plugin not loaded": t("api.plugin_not_loaded"),
  "same password": t("api.same_password"),
  "the admin cannot be deleted": t("api.the_admin_cannot_be_deleted"),
  "the admin configures, he does not download": t("api.the_admin_configures_he_does_not_downloa"),
  "the file is being processed": t("api.the_file_is_being_processed"),
  "the job is on the list": t("api.the_job_is_on_the_list"),
  "the state page is not open to this account": t("api.the_state_page_is_not_open_to_this_accou"),
  "this account downloads with its browser: no token": t("api.this_account_downloads_with_its_browser"),
  "this account is no longer logged in": t("api.this_account_is_no_longer_logged_in"),
  "this destination cannot be listed": t("api.this_destination_cannot_be_listed"),
  "this service already has an account: edit or enable it": t("api.this_service_already_has_an_account_edit"),
  "to: a folder of the destination": t("api.to_a_folder_of_the_destination"),
  "too many extensions": t("api.too_many_extensions"),
  "unknown plugin": t("api.unknown_plugin"),
  "unknown destination": t("api.unknown_destination"),
  "user_agent: printable ASCII, 300 characters at most": t("api.user_agent_printable_ascii_300_character"),
  "user must be an id or all": t("api.user_must_be_an_id_or_all"),
  "wrong current password": t("api.wrong_current_password"),
  "the destination directory itself cannot be removed": t("api.the_destination_directory_itself_cannot"),
  "rate_limit: bytes per second, 0 for no limit": t("api.rate_limit_bytes_per_second_0_for_no_lim"),
  "unknown language": t("api.unknown_language"),
};

function apiErrorText(msg) {
  if (API_ERRORS[msg]) return API_ERRORS[msg];
  if (msg.startsWith("path:")) return t("api.path");
  if (msg.startsWith("max_jobs:")) {
    const m = /to (\d+)/.exec(msg);
    return m ? t("api.max_jobs", { max: m[1] }) : t("api.bad_request");
  }
  if (msg.startsWith("body must be")) return t("api.bad_request");
  if (msg === "sftp: key expired") return t("api.sftp_key_expired");
  if (msg.startsWith("sftp connect:")) return t("api.unreachable", { detail: msg.slice(13).trim() });
  if (/unable to authenticate/.test(msg)) return t("api.sftp_auth");
  if (msg.startsWith("sftp: cannot write in")) return t("api.no_write");
  if (msg.startsWith("sftp mkdir")) return t("api.no_mkdir");
  if (msg === "webdav: url must start with https:// or http://") return t("api.webdav_url");
  if (msg.startsWith("webdav connect:")) return t("api.unreachable", { detail: msg.slice(15).trim() });
  if (/^webdav.*401/.test(msg)) return t("api.webdav_auth");
  if (/^webdav.*(404|405|501)/.test(msg)) return t("api.webdav_not_dav");
  if (/^webdav.*40[37]/.test(msg) || msg.startsWith("webdav: cannot write in")) return t("api.no_write");
  if (msg.startsWith("ftp connect:")) return t("api.unreachable", { detail: msg.slice(12).trim() });
  if (msg.startsWith("ftp login:")) {
    if (/TLS|SSL|secure|encrypt/i.test(msg)) return t("api.ftp_tls");
    return t("api.login_refused");
  }
  if (msg.startsWith("ftp: cannot write in")) return t("api.no_write");
  if (msg.startsWith("ftp mkdir")) return t("api.no_mkdir");
  if (/^(ftp|webdav): untrusted certificate/.test(msg)) return t("api.cert_changed");
  if (/^webdav.*(413|507)/.test(msg)) return t("api.webdav_too_big");
  if (msg.startsWith("smb connect:")) return t("api.smb_unreachable", { detail: msg.slice(12).trim() });
  if (msg.startsWith("smb login:")) return t("api.smb_auth");
  if (msg.startsWith("smb share")) return t("api.smb_share");
  if (msg.startsWith("smb: cannot write in")) return t("api.smb_no_write");
  if (msg.startsWith("smb mkdir")) return t("api.smb_no_mkdir");
  if (msg.startsWith("sftp: unknown host key")) return t("api.host_key_changed");
  return msg;
}

async function api(method, path, body) {
  const opt = { method, headers: {} };
  if (body !== undefined) {
    opt.headers["Content-Type"] = "application/json";
    opt.body = JSON.stringify(body);
  }
  const r = await fetch(path, opt);
  // session ended: back to the login page
  if (r.status === 401) {
    location.replace("login");
    return new Promise(() => {});
  }
  let data = null;
  if (r.status !== 204) {
    try { data = await r.json(); } catch (e) { data = null; }
  }
  if (!r.ok && !(data && data.jobs)) {
    // raw: the message of the server, message: its text for the page
    const raw = (data && data.error) || "HTTP " + r.status;
    const err = new Error(apiErrorText(raw));
    err.raw = raw;
    err.status = r.status;
    err.kind = data && data.kind;
    err.line = data && data.line;
    err.data = data;
    throw err;
  }
  return data;
}

// fmtBytes: a size; whole: no decimals (the quotas)
function fmtBytes(n, whole) {
  const units = [t("fmt.unit_b"), t("fmt.unit_kb"), t("fmt.unit_mb"), t("fmt.unit_gb"), t("fmt.unit_tb")];
  if (!n || n < 0) return "0\u00a0" + units[0];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  // a decimal from 1 Go only: 829 Mo, 1,7 Go
  return (i < 3 || whole ? nf0 : nf1).format(n) + "\u00a0" + units[i];
}

/* Display preferences: saved with the account, and copied in the browser
   under the account. The theme is a choice of the browser (people sharing
   an account, a phone in dark): it stays there, read before the page is
   drawn. */
const PREFS = {
  speed: { key: "wdd-speed", values: ["bytes", "bits"] },
  // auto, light, dark, or the id of a skin
  theme: { key: "wdd-theme", values: ["auto", "light", "dark"], free: /^[a-z0-9][a-z0-9-]{0,31}$/, browser: true },
  bar: { key: "wdd-bar", values: ["small", "large"] },
  history: { key: "wdd-history", values: ["20", "10", "50", "100"] },
  // weeks of downloads the tab "Suivi" is made of
  tracking: { key: "wdd-tracking", values: ["4", "1", "2", "8", "12"] },
  // display size in percent, for this browser
  zoom: { key: "wdd-zoom", values: ["100", "90", "110", "120", "130", "140", "150"], browser: true },
};

// applyZoom enlarges the whole page (text, icons, spaces) by the chosen
// size, as the script of the head does before the page is drawn
function applyZoom() {
  if (window.wddZoom) window.wddZoom();
}

// pageZoom: the zoom of the page, to turn the positions the browser gives
// (screen pixels) into those of the page
function pageZoom() {
  return parseFloat(getComputedStyle(document.documentElement).zoom) || 1;
}

// what the pages remember for the account, in the browser only
const LOCAL_KEYS = ["wdd-files-sort", "wdd-archive-to", "wdd-view", "wdd-prefs"];

// the account of the last page, until the server says
let prefUser = localStorage.getItem("wdd-uid") || "";

// local: the key of a value of the current account
function local(key) {
  return key + "@" + prefUser;
}

// localGet: a value of the current account, or of the whole browser before
// the values went to the accounts
function localGet(key) {
  return localStorage.getItem(local(key)) ?? localStorage.getItem(key);
}

// prefKey: where the browser keeps a preference
function prefKey(name) {
  const p = PREFS[name];
  return p.browser ? p.key : local(p.key);
}

function validPref(name, v) {
  const p = PREFS[name];
  return typeof v === "string" && (p.values.includes(v) || (!!p.free && p.free.test(v)));
}

function pref(name) {
  const p = PREFS[name];
  // the account preferences were first kept for the whole browser, and the
  // theme for a while with the account
  const v = p.browser ? localStorage.getItem(p.key) ?? localStorage.getItem(local(p.key))
    : localStorage.getItem(local(p.key)) ?? localStorage.getItem(p.key);
  return validPref(name, v) ? v : p.values[0];
}

// setPref: a choice of the user, saved with his account, or in the browser
function setPref(name, v) {
  localStorage.setItem(prefKey(name), v);
  if (!PREFS[name].browser) api("PATCH", "api/me", { prefs: { [name]: v } }).catch((e) => toast(e.message, "bad"));
}

// usePrefs takes the preferences of the account the server gives, and
// answers the names whose value changed for the page.
function usePrefs(me) {
  const before = {};
  for (const n in PREFS) before[n] = pref(n);
  prefUser = String(me.id);
  localStorage.setItem("wdd-uid", prefUser);
  const saved = me.prefs || {};
  const push = {};
  for (const [n, p] of Object.entries(PREFS)) {
    if (p.browser) {
      // the theme the account had: this browser keeps it
      if (localStorage.getItem(p.key) === null) {
        const v = localStorage.getItem(local(p.key)) ?? saved[n];
        if (validPref(n, v)) localStorage.setItem(p.key, v);
      }
      for (let i = localStorage.length - 1; i >= 0; i--) {
        const k = localStorage.key(i);
        if (k && k.startsWith(p.key + "@")) localStorage.removeItem(k);
      }
      continue;
    }
    if (validPref(n, saved[n])) {
      localStorage.setItem(local(p.key), saved[n]);
      continue;
    }
    // not saved yet: the copy of this browser, or the choice made for the
    // whole browser, which the first account seen takes
    const v = localStorage.getItem(local(p.key)) ?? localStorage.getItem(p.key);
    if (validPref(n, v)) {
      localStorage.setItem(local(p.key), v);
      push[n] = v;
    } else localStorage.removeItem(local(p.key));
  }
  for (const k of LOCAL_KEYS) {
    const v = localStorage.getItem(k);
    if (v !== null && localStorage.getItem(local(k)) === null) localStorage.setItem(local(k), v);
  }
  const shared = Object.values(PREFS).filter((p) => !p.browser).map((p) => p.key);
  for (const k of [...shared, ...LOCAL_KEYS]) localStorage.removeItem(k);
  if (Object.keys(push).length) api("PATCH", "api/me", { prefs: push }).catch(() => {});
  showLang(saved.lang);
  return Object.keys(PREFS).filter((n) => pref(n) !== before[n]);
}

// fmtSpeed shows a rate in bytes or in bits per second, both in binary units
// (1 Mo/s = 8 Mbit/s).
function fmtSpeed(bps) {
  if (pref("speed") !== "bits") return fmtBytes(bps) + "/s";
  let n = (bps || 0) * 8;
  const units = ["bit/s", "kbit/s", "Mbit/s", "Gbit/s"];
  let i = 0;
  while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
  return (i === 0 || n >= 100 ? nf0 : nf1).format(n) + "\u00a0" + units[i];
}

function fmtDuration(s) {
  s = Math.max(0, Math.round(s));
  if (s < 60) return s + " s";
  const m = Math.floor(s / 60);
  if (m < 60) return m + " min " + String(s % 60).padStart(2, "0") + " s";
  const h = Math.floor(m / 60);
  return h + " h " + String(m % 60).padStart(2, "0");
}

function fmtWhen(iso) {
  const d = new Date(iso);
  const diff = (d - Date.now()) / 1000;
  if (Math.abs(diff) < 45) return t("fmt.just_now");
  if (Math.abs(diff) < 3600) return rtf.format(Math.round(diff / 60), "minute");
  if (Math.abs(diff) < 86400 && d.getDate() === new Date().getDate()) {
    return t("fmt.today_at", { time: d.toLocaleTimeString(LOCALE, { hour: "2-digit", minute: "2-digit" }) });
  }
  return d.toLocaleString(LOCALE, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
}

function fmtClock(iso) {
  return new Date(iso).toLocaleTimeString(LOCALE, { hour: "2-digit", minute: "2-digit" });
}

/* -- State ---------------------------------------------------------------- */

const ACTIVE = new Set(["unrestricting", "browser", "transferring", "postprocessing", "finishing"]);
const FINAL = new Set(["done", "failed", "canceled"]);

const STATE_LABEL = {
  queued: t("state.queued"),
  paused: t("state.paused"),
  unrestricting: t("state.unrestricting"),
  browser: t("state.browser"),
  transferring: t("state.transferring"),
  postprocessing: t("state.postprocessing"),
  finishing: t("state.finishing"),
  done: t("state.done"),
  failed: t("state.failed"),
  canceled: t("state.canceled"),
};

// the extraction of the archive of a done job by a wdd-client
const UNPACK_LABEL = {
  waiting: t("jobs.unpack.waiting"),
  running: t("jobs.unpack.running"),
  done: t("jobs.unpack.done"),
  failed: t("jobs.unpack.failed"),
};

const STATE_ICON = {
  queued: "i-clock",
  paused: "i-pause",
  unrestricting: "i-key",
  browser: "i-down",
  transferring: "i-down",
  postprocessing: "i-down",
  finishing: "i-down",
  done: "i-check",
  failed: "i-alert",
  canceled: "i-x",
};

// state of a torrent at the debrid service, before its files are queued
const TORRENT_LABEL = {
  metadata: t("torrent.metadata"),
  select: t("torrent.select"),
  queued: t("torrent.queued"),
  downloading: t("torrent.downloading"),
  done: t("torrent.done"),
};

const ERROR_LABEL = {
  not_found: t("error.not_found"),
  auth: t("error.auth"),
  quota: t("error.quota"),
  user_quota: t("error.user_quota"),
  host_down: t("error.host_down"),
  unsupported: t("error.unsupported"),
  temporary: t("error.temporary"),
  network: t("error.network"),
  stall: t("error.stall"),
  size: t("error.size"),
  http: t("error.http"),
  destination: t("error.destination"),
  no_account: t("error.no_account"),
  offline: t("error.offline"),
  browser: t("error.browser"),
  torrent: t("error.torrent"),
  torrent_stalled: t("error.torrent_stalled"),
  exists: t("error.exists"),
  in_progress: t("error.in_progress"),
  account_busy: t("error.account_busy"),
  internal: t("error.internal"),
  unknown: t("error.unknown"),
};

/* -- File already at the destination ------------------------------------- */

const ON_EXISTS_HELP = {
  refuse: t("exists.refuse"),
  overwrite: t("exists.overwrite"),
  rename: t("exists.rename"),
};

// a redownload refused, the file still at the destination
const EXISTS_TEXT = t("exists.prefix");

// what a redownload does to the file already received, by the user's choice
function redownloadText(name, mode) {
  const what = {
    refuse: t("redownload.refuse"),
    overwrite: t("redownload.overwrite"),
    rename: t("redownload.rename"),
  }[mode] || t("redownload.plain");
  return name + "\n\n" + what;
}

// resetText: when a quota starts again, at midnight or on a day
function resetText(iso) {
  const d = new Date(iso);
  if (isNaN(d)) return "";
  if (d.getHours() === 0 && d.getMinutes() === 0 && d - Date.now() <= 86400000) return t("fmt.at_midnight");
  const date = d.getDate() === 1 ? t("fmt.first_of_month", { month: d.toLocaleDateString(LOCALE, { month: "long" }) })
    : d.toLocaleDateString(LOCALE, { day: "numeric", month: "long" });
  return t("fmt.on_date", { date });
}

// errorText: the error of a job for the user; the quotas of wdd in words
function errorText(kind, msg, retryAt) {
  if (kind === "user_quota") {
    const monthly = /monthly/.test(msg || "");
    if (/larger/.test(msg || "")) return monthly ? t("quota.larger_month") : t("quota.larger_day");
    if (retryAt) {
      const when = resetText(retryAt);
      return monthly ? t("quota.reached_month_until", { when }) : t("quota.reached_day_until", { when });
    }
    return monthly ? t("quota.reached_month") : t("quota.reached_day");
  }
  if (kind === "account_busy") return t("error.account_busy_long");
  // the answers of the services stay in the tooltip
  if (kind === "unsupported" || kind === "not_found" || kind === "quota") return ERROR_LABEL[kind];
  const label = ERROR_LABEL[kind] || kind || ERROR_LABEL.unknown;
  return msg ? t("fmt.label_detail", { label, detail: msg }) : label;
}

/* -- Destinations --------------------------------------------------------- */

const KIND_LABEL = { agent: t("dest.kind_agent"), sftp: "SFTP", webdav: "WebDAV", ftp: "FTP", smb: t("dest.kind_smb"), direct: t("dest.kind_direct"), local: t("dest.kind_local") };

// ftpPlace: where an FTP destination writes
function ftpPlace(c) {
  const scheme = c.tls === "none" ? "ftp" : "ftps";
  const port = c.port || (c.tls === "implicit" ? 990 : 21);
  let dir = (c.dir || "").split("/").filter((x) => x && x !== "." && x !== "..").join("/");
  if (dir && !(c.dir || "").startsWith("/")) dir = "~/" + dir;
  return scheme + "://" + c.host + (port === 21 || port === 990 ? "" : ":" + port) + (dir ? "/" + dir : "");
}

// webdavPlace: where a WebDAV destination writes, its address and directory
function webdavPlace(c) {
  const dir = (c.dir || "").split("/").filter((x) => x && x !== "." && x !== "..").join("/");
  return c.url.replace(/\/+$/, "") + (dir ? "/" + dir : "");
}

// smbPlace: where an SMB destination writes, //host/share/dir
function smbPlace(c) {
  const port = c.port && c.port !== 445 ? ":" + c.port : "";
  // as the server cleans it: ".." goes up, never above the share
  const parts = [];
  for (const x of (c.dir || "").replace(/\\/g, "/").split("/")) {
    if (x === "..") parts.pop();
    else if (x && x !== ".") parts.push(x);
  }
  const dir = parts.join("/");
  return "//" + c.host + port + "/" + c.share + (dir ? "/" + dir : "");
}

// the directory of a local destination, in the container of wdd
function localPath(config) {
  const sub = ((config && config.dir) || "").split("/").filter((x) => x && x !== "." && x !== "..").join("/");
  return "/downloads" + (sub ? "/" + sub : "");
}

// diskLevel: the state of a disk from its free space
function diskLevel(free, total) {
  if (!(total > 0)) return "ok";
  const r = free / total;
  return r < 0.03 ? "bad" : r < 0.1 ? "warn" : "ok";
}

function destLevel(d) {
  const st = d.status || {};
  if (!st.online) return "bad";
  return diskLevel(st.free, st.total);
}

function destErrorText(d) {
  const st = d.status || {};
  if (st.online) return st.error || "";
  if (d.kind === "agent") return t("dest.client_offline");
  return st.error ? t("dest.unreachable_detail", { detail: apiErrorText(st.error) }) : t("dest.unreachable");
}

function destSpace(d) {
  const st = d.status || {};
  if (!st.online || !(st.total > 0)) return "";
  return t("dest.space", { free: fmtBytes(st.free), total: fmtBytes(st.total) });
}

function destLimitsText(d) {
  const out = [];
  if (d.max_jobs > 0) out.push(t("dest.jobs_at_once", { n: d.max_jobs }));
  if (d.rate_limit > 0) out.push(t("dest.rate_max", { rate: fmtSpeed(d.rate_limit) }));
  return out;
}

/* -- Debrid accounts ------------------------------------------------------ */

function acctName(a) {
  return a.label || a.plugin_name || a.plugin;
}

// state of an account: level (ok, warn, bad, idle) and its causes, the
// subscription (expLevel, text) apart from the quotas (quotaLevel, quotas)
function acctState(a) {
  const res = { level: "ok", expLevel: "ok", quotaLevel: "ok", short: "", text: "", tips: [], quotas: [] };
  if (!a.enabled) {
    res.level = "idle";
    res.short = res.text = t("acct.disabled_short");
    return res;
  }
  if (a.error) {
    res.level = res.expLevel = "bad";
    res.short = ERROR_LABEL[a.error.kind] || a.error.kind;
    res.text = a.error.message ? t("fmt.label_detail", { label: res.short, detail: a.error.message }) : res.short;
    res.tips.push(a.error.message);
    return res;
  }
  if (!a.info) return res;
  const parts = [];
  if (a.info.plan) parts.push(a.info.plan.charAt(0).toUpperCase() + a.info.plan.slice(1));
  else if (a.info.premium) parts.push("Premium");
  if (a.info.expires) {
    const days = Math.floor((new Date(a.info.expires) - Date.now()) / 86400000);
    res.short = t("fmt.days_short", { n: days });
    parts.push(t("acct.until", { date: new Date(a.info.expires).toLocaleDateString(LOCALE), days: t("fmt.days_short", { n: days }) }));
    if (days < 3) res.expLevel = "bad"; else if (days < 10) res.expLevel = "warn";
  }
  for (const q of a.info.quotas || []) {
    const r = q.limit > 0 ? q.used / q.limit : 0;
    const txt = `${quotaName(q)} ${nf1.format(q.used)}/${nf1.format(q.limit)} ${q.unit}`;
    res.tips.push(txt);
    // only the quotas already in use: a long list of zeros says nothing
    if (q.used > 0) res.quotas.push(r >= 1 ? t("quota.used_up", { quota: txt }) : txt);
    if (r >= 1) res.quotaLevel = "bad"; else if (r >= 0.8 && res.quotaLevel === "ok") res.quotaLevel = "warn";
  }
  if (a.ms) parts.push("API " + a.ms + " ms");
  if (a.checked_at) parts.push(t("acct.checked", { when: fmtWhen(a.checked_at) }));
  res.text = parts.join(SEP);
  const rank = { ok: 0, warn: 1, bad: 2 };
  res.level = rank[res.quotaLevel] > rank[res.expLevel] ? res.quotaLevel : res.expLevel;
  return res;
}

// worstLevel: the state of a set of accounts, the worst of the enabled
// ones; idle when none is enabled
function worstLevel(accts) {
  const rank = { idle: -1, ok: 0, warn: 1, bad: 2 };
  let level = "idle";
  for (const a of accts) {
    const l = acctState(a).level;
    if (rank[l] > rank[level]) level = l;
  }
  return level;
}

function statusRow(label, value, level) {
  const row = document.createElement("div");
  row.className = "status-row";
  const l = document.createElement("span");
  l.textContent = label;
  const v = document.createElement("div");
  v.className = "status-value" + (level && level !== "ok" ? " is-" + level : "");
  if (typeof value === "string") v.textContent = value; else v.append(value);
  row.append(l, v);
  return row;
}

function gauge(ratio, text) {
  const box = document.createElement("div");
  box.className = "status-gauge";
  const bar = document.createElement("progress");
  bar.className = "job-bar";
  bar.max = 1;
  bar.value = Math.min(1, Math.max(0, ratio));
  const cap = document.createElement("small");
  cap.textContent = text;
  box.append(bar, cap);
  return box;
}

// accountRows: the lines of the state of an account, without its quotas
// (see quotaRows)
function accountRows(a) {
  const st = acctState(a);
  const rows = [];
  if (!a.enabled) rows.push(statusRow(t("acct.row_state"), t("acct.disabled"), "idle"));
  else if (a.error) rows.push(statusRow(t("acct.row_state"), st.text, "bad"));
  else rows.push(statusRow(t("acct.row_state"), t("acct.in_service")));
  if (a.enabled && !a.error && a.info) {
    if (a.info.plan || a.info.premium) {
      const plan = a.info.plan ? a.info.plan.charAt(0).toUpperCase() + a.info.plan.slice(1) : "Premium";
      rows.push(statusRow(t("acct.row_plan"), plan));
    }
    if (a.info.expires) {
      const days = Math.floor((new Date(a.info.expires) - Date.now()) / 86400000);
      rows.push(statusRow(t("acct.row_expires"), t("acct.expires_value", { date: new Date(a.info.expires).toLocaleDateString(LOCALE, { dateStyle: "long" }), days: t("fmt.days_short", { n: days }) }), st.expLevel));
    }
    if (a.ms) rows.push(statusRow(t("acct.row_response"), t("acct.api_ms", { ms: a.ms })));
  }
  // the state is read in the background, not at each display
  if (a.enabled && a.checked_at) rows.push(statusRow(t("acct.row_checked"), fmtWhen(a.checked_at)));
  return rows;
}

// quotaName: the name of a quota of a debrid service, with its period
const QUOTA_PERIOD = { day: t("quota.period_day"), week: t("quota.period_week"), month: t("quota.period_month") };
function quotaName(q) {
  return q.label + (QUOTA_PERIOD[q.period] ? " (" + QUOTA_PERIOD[q.period] + ")" : "");
}

// quotaReset: when a quota starts again from zero, when the service tells
const resetTime = new Intl.DateTimeFormat(LOCALE, { hour: "2-digit", minute: "2-digit" });
const resetDay = new Intl.DateTimeFormat(LOCALE, { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
function quotaReset(q) {
  if (!q.reset) return "";
  const d = new Date(q.reset);
  if (d <= Date.now()) return "";
  return d - Date.now() < 86400000 ? t("quota.reset_at", { time: resetTime.format(d) }) : t("quota.reset_on", { date: resetDay.format(d) });
}

// quotaRows: every quota of an account in service, the most used first
function quotaRows(a) {
  if (!a.enabled || a.error || !a.info) return [];
  const ratio = (q) => (q.limit > 0 ? q.used / q.limit : 0);
  const quotas = (a.info.quotas || []).map((q, i) => ({ q, i }))
    .sort((x, y) => ratio(y.q) - ratio(x.q) || (y.q.used > 0) - (x.q.used > 0) || x.i - y.i)
    .map((x) => x.q);
  return quotas.map((q) => {
    const r = ratio(q);
    const reset = quotaReset(q);
    const used = `${nf1.format(q.used || 0)} / ${nf1.format(q.limit)} ${q.unit}`;
    const txt = (r >= 1 ? t("quota.used_up", { quota: used }) : used) + (reset ? SEP + reset : "");
    return statusRow(quotaName(q), q.limit > 0 ? gauge(r, txt) : txt, r >= 1 ? "bad" : r >= 0.8 ? "warn" : "");
  });
}

/* -- Log ------------------------------------------------------------------ */
// The lines of the server, shown as it writes them.

const LOG_KIND = {
  dest: t("logs.kind.dest"),
  file: t("logs.kind.file"),
  job: t("logs.kind.job"),
  auth: t("logs.kind.auth"),
  user: t("logs.kind.user"),
  account: t("logs.kind.account"),
  server: t("logs.kind.server"),
};
const LOG_LEVEL = { info: t("logs.level_info"), warn: t("logs.level_warn"), error: t("logs.level_error") };

const logTimeFmt = new Intl.DateTimeFormat(LOCALE, {
  day: "2-digit", month: "2-digit", hour: "2-digit", minute: "2-digit", second: "2-digit",
});

function fmtLogTime(iso) {
  return logTimeFmt.format(new Date(iso)).replace(",", "");
}

/* -- Dialogs -------------------------------------------------------------- */

// a window closes by its buttons or Escape, never by a click outside it
for (const dlg of $$("dialog")) {
  dlg.addEventListener("click", (e) => {
    // a dialog shown in the page stays
    if (!dlg.matches(":modal")) return;
    if (e.target.closest("[data-close]")) dlg.close("cancel");
  });
}

// in-page confirmation, resolves to true when confirmed; list: names shown
// under the text, the first 12
function ask({ title, text, ok, cancel, safe, list }) {
  const confirmDlg = $("#confirm-dlg");
  $("#confirm-title").textContent = title;
  $("#confirm-text").textContent = text;
  const ul = $("#confirm-list");
  if (ul) {
    const names = list || [];
    const items = names.slice(0, 12).map((n) => {
      const li = document.createElement("li");
      li.textContent = n;
      return li;
    });
    if (names.length > 12) {
      const li = document.createElement("li");
      li.className = "more";
      const more = names.length - 12;
      li.textContent = t("ask.more", { n: more });
      items.push(li);
    }
    ul.replaceChildren(...items);
    ul.hidden = !items.length;
  }
  $("#confirm-ok").textContent = ok;
  // red for what cannot be undone, the usual color otherwise
  $("#confirm-ok").className = "btn " + (safe ? "btn-primary" : "btn-danger");
  $("#confirm-cancel").textContent = cancel || t("common.cancel");
  confirmDlg.returnValue = "";
  confirmDlg.showModal();
  $("#confirm-ok").focus();
  return new Promise((resolve) => {
    confirmDlg.addEventListener("close", () => resolve(confirmDlg.returnValue === "ok"), { once: true });
  });
}

$("#confirm-ok").addEventListener("click", (e) => {
  e.preventDefault();
  $("#confirm-dlg").close("ok");
});

/* -- Tooltips ------------------------------------------------------------- */
// The title of an element shows in a bubble drawn in the page, in the
// colors of the theme, in place of the bubble of the browser: the title
// moves to data-tip as soon as it is set.

const hoverTip = { el: null, target: null, timer: 0, warm: 0 };

function adoptTitle(el) {
  const tip = el.getAttribute("title");
  el.removeAttribute("title");
  // what the title gave to screen readers
  if (el.dataset.tipLabel) el.removeAttribute("aria-label");
  el.removeAttribute("aria-description");
  delete el.dataset.tipLabel;
  if (!tip) {
    delete el.dataset.tip;
    return;
  }
  el.dataset.tip = tip;
  if (!el.hasAttribute("aria-label") && !el.hasAttribute("aria-labelledby") && !el.textContent.trim()) {
    el.setAttribute("aria-label", tip);
    el.dataset.tipLabel = "1";
  } else if (el.getAttribute("aria-label") !== tip) el.setAttribute("aria-description", tip);
  if (el === hoverTip.target && hoverTip.el && hoverTip.el.matches(":popover-open")) hoverTip.el.textContent = tip;
}

function hideHoverTip() {
  clearTimeout(hoverTip.timer);
  if (hoverTip.el && hoverTip.el.matches(":popover-open")) {
    hoverTip.el.hidePopover();
    hoverTip.warm = Date.now();
  }
  hoverTip.target = null;
}

function showHoverTip(target) {
  const text = target.dataset.tip;
  if (!text || !target.isConnected) return;
  if (!hoverTip.el) {
    hoverTip.el = document.createElement("div");
    hoverTip.el.className = "tip";
    hoverTip.el.setAttribute("popover", "manual");
    hoverTip.el.setAttribute("role", "tooltip");
    document.body.append(hoverTip.el);
  }
  const d = hoverTip.el;
  d.textContent = text;
  // shown again, so it goes above a dialog opened since
  if (d.matches(":popover-open")) d.hidePopover();
  d.showPopover();
  // under the element, above it when the window ends; the page zoom
  // scales the measures, not the position given
  const z = parseFloat(document.documentElement.style.zoom) || 1;
  const r = target.getBoundingClientRect();
  const b = d.getBoundingClientRect();
  let y = r.bottom + 6;
  if (y + b.height > innerHeight - 4 && r.top - 6 - b.height >= 4) y = r.top - 6 - b.height;
  const x = Math.max(4, Math.min(r.left + r.width / 2 - b.width / 2, innerWidth - b.width - 4));
  d.style.left = x / z + "px";
  d.style.top = y / z + "px";
}

document.addEventListener("pointerover", (e) => {
  // nothing to hover on a touch screen
  if (e.pointerType === "touch" || !matchMedia("(hover: hover)").matches) return;
  const target = e.target.closest ? e.target.closest("[data-tip]") : null;
  if (target === hoverTip.target) return;
  hideHoverTip();
  if (!target) return;
  hoverTip.target = target;
  // from one bubble to the next, no wait
  hoverTip.timer = setTimeout(() => showHoverTip(target), Date.now() - hoverTip.warm < 600 ? 0 : 450);
});
document.addEventListener("pointerdown", hideHoverTip, true);
document.addEventListener("keydown", hideHoverTip, true);
document.addEventListener("scroll", hideHoverTip, true);
addEventListener("blur", hideHoverTip);

new MutationObserver((muts) => {
  for (const m of muts) {
    if (m.type === "attributes") {
      if (m.target.hasAttribute("title")) adoptTitle(m.target);
      continue;
    }
    for (const n of m.addedNodes) {
      if (n.nodeType !== 1) continue;
      if (n.hasAttribute("title")) adoptTitle(n);
      n.querySelectorAll("[title]").forEach(adoptTitle);
    }
  }
  if (hoverTip.target && !hoverTip.target.isConnected) hideHoverTip();
}).observe(document.documentElement, { subtree: true, childList: true, attributes: true, attributeFilter: ["title"] });
document.querySelectorAll("[title]").forEach(adoptTitle);

/* -- Toasts --------------------------------------------------------------- */

function toast(msg, kind) {
  const el = document.createElement("div");
  el.className = "toast" + (kind ? " is-" + kind : "");
  el.textContent = msg;
  $("#toasts").append(el);
  setTimeout(() => el.remove(), kind === "bad" ? 6000 : 3000);
}

/* -- Session and account selector -------------------------------------- */

// The browser keeps several logins; the menu of the round button passes
// from one to another, adds one, or ends them.

// logout ends the current login (every login with all): another one left
// takes over, the login page comes otherwise.
async function logout(all) {
  let r = null;
  try {
    r = await fetch("api/logout", all === true ? { method: "POST", body: '{"all":true}' } : { method: "POST" });
  } catch (e) {
    r = null;
  }
  if (r && r.status === 200) {
    // the next account takes over
    try { localStorage.setItem("wdd-uid", String((await r.json()).id)); } catch (e) { /* its theme comes with the page */ }
    location.replace(location.pathname);
  }
  else location.replace("login");
}

const ROLE_LABEL = { admin: t("role.admin"), user: t("role.user") };
let accountMe = null;

// initial: the letter of the avatar; the admin is "#"
function initial(name, role) {
  if (role === "admin") return "#";
  return (name || "?").trim().charAt(0).toUpperCase() || "?";
}

// adminHome: on the other pages, the logo of the admin leads to the
// settings, his home page
function adminHome(me) {
  if (me.role !== "admin") return;
  const brand = document.querySelector("a.brand");
  if (brand) brand.title = t("nav.settings");
  // the first pill of the top bar leads there too, with a gear
  const home = document.querySelector('.topbar a[data-view=""]');
  if (home) {
    home.title = t("nav.settings");
    home.setAttribute("aria-label", t("nav.settings"));
    home.querySelector("use").setAttribute("href", "#i-gear");
  }
}

// setupAccounts: the account is known; answers the preferences that
// changed (see usePrefs), the theme already applied
function setupAccounts(me) {
  // the state page, to who sees the debrid accounts or has a destination
  const stateTab = document.querySelector('.pagenav a[href="status"]');
  if (stateTab) stateTab.hidden = !me.show_accounts && !me.destination_id;
  const changed = usePrefs(me);
  if (changed.includes("theme")) applyThemeAttr();
  adminHome(me);
  accountMe = me;
  const b = $("#account-btn");
  b.textContent = initial(me.name, me.role);
  const label = me.others.length ? t("account.label_many", { name: me.name, n: me.others.length + 1 }) : t("account.label", { name: me.name });
  b.title = label;
  b.setAttribute("aria-label", label);
  return changed;
}

function menuItem(text, sub, onClick, avatar) {
  const it = document.createElement("button");
  it.type = "button";
  it.className = "account-item";
  it.setAttribute("role", "menuitem");
  if (avatar !== undefined) {
    const av = document.createElement("span");
    av.className = "account-avatar";
    av.textContent = avatar;
    it.append(av);
  }
  const txt = document.createElement("span");
  txt.className = "account-text";
  txt.textContent = text;
  if (sub) {
    const s = document.createElement("small");
    s.textContent = sub;
    txt.append(s);
  }
  it.append(txt);
  it.addEventListener("click", onClick);
  return it;
}

function sep() {
  const d = document.createElement("div");
  d.className = "account-sep";
  return d;
}

// the version of the server, shown at the bottom of the menu
let wddVersion = "";

// keyboard: the focus goes into the menu (not on a click, it would show)
function openAccountMenu(keyboard) {
  const me = accountMe;
  if (!me) return;
  const m = $("#account-menu");
  m.replaceChildren();
  const head = document.createElement("div");
  head.className = "account-head";
  const av = document.createElement("span");
  av.className = "account-avatar is-current";
  av.textContent = initial(me.name, me.role);
  const txt = document.createElement("span");
  txt.className = "account-text";
  txt.textContent = me.name;
  const s = document.createElement("small");
  s.textContent = ROLE_LABEL[me.role] || me.role;
  txt.append(s);
  head.append(av, txt);
  m.append(head);
  // a very small screen: the settings and the quota leave the
  // top bar for this menu
  if (matchMedia("(max-width: 430px)").matches) {
    const items = [];
    const prefs = $("#prefs-btn");
    if (prefs && !document.body.classList.contains("admin-home")) items.push(menuItem(t("nav.settings"), "", () => { closeAccountMenu(); prefs.click(); }));
    const quota = $("#quota-chip");
    if (quota && !quota.hidden) {
      // to read, not to click
      const q = menuItem(t("account.quota"), $("#quota-chip-text").textContent, () => {});
      q.disabled = true;
      q.classList.add("account-info");
      items.push(q);
    }
    if (items.length) m.append(sep(), ...items);
  }
  if (me.others.length) {
    m.append(sep());
    for (const o of me.others) {
      m.append(menuItem(o.name, ROLE_LABEL[o.role] || o.role, () => switchAccount(o.id), initial(o.name, o.role)));
    }
  }
  // the extension sends links with the token, which a user downloading with
  // his browser has not
  if (!me.direct) {
    m.append(sep());
    m.append(menuItem(t("account.extension"), "", () => { closeAccountMenu(); location.href = "wdd-chrome.zip"; }));
  }
  m.append(sep());
  m.append(menuItem(t("account.add"), "", () => { location.href = "login?add=1"; }));
  m.append(menuItem(t("account.logout"), "", () => logout()));
  if (me.others.length) m.append(menuItem(t("account.logout_all"), "", () => logout(true)));
  if (wddVersion) {
    const v = document.createElement("div");
    v.className = "account-version";
    v.textContent = "wdd " + wddVersion;
    m.append(sep(), v);
  }
  // under the button; the menu lives outside the top bar, whose themes
  // redefine the colors
  const r = $("#account-btn").getBoundingClientRect();
  const z = pageZoom();
  m.style.top = Math.round(r.bottom / z + 8) + "px";
  m.style.right = Math.round((document.documentElement.clientWidth - r.right) / z) + "px";
  m.hidden = false;
  $("#account-btn").setAttribute("aria-expanded", "true");
  const first = $(".account-item", m);
  if (keyboard && first) first.focus();
}

function closeAccountMenu() {
  $("#account-menu").hidden = true;
  $("#account-btn").setAttribute("aria-expanded", "false");
}

let switching = false;

async function switchAccount(id) {
  // one switch at a time
  if (switching) return;
  switching = true;
  closeAccountMenu();
  let r;
  try {
    r = await fetch("api/switch", { method: "POST", headers: { "Content-Type": "application/json" }, body: JSON.stringify({ user: id }) });
  } catch (e) {
    switching = false;
    toast(t("account.server_unreachable"), "bad");
    return;
  }
  if (r.status === 401) location.replace("login");
  // the page again, without the filters of the other account
  else if (r.ok) {
    localStorage.setItem("wdd-uid", String(id));
    location.replace(location.pathname);
  }
  else if (r.status === 409) location.href = "login?add=1";
  else {
    switching = false;
    toast(t("account.switch_failed", { status: r.status }), "bad");
  }
}

document.body.append($("#account-menu"));

$("#account-btn").addEventListener("click", (e) => {
  e.stopPropagation();
  if ($("#account-menu").hidden) openAccountMenu(e.detail === 0);
  else closeAccountMenu();
});

document.addEventListener("click", (e) => {
  if (!$("#account-menu").hidden && !e.target.closest("#account, #account-menu")) closeAccountMenu();
});

window.addEventListener("resize", () => {
  if (!$("#account-menu").hidden) closeAccountMenu();
});

document.addEventListener("keydown", (e) => {
  if (e.key === "Escape" && !$("#account-menu").hidden) {
    closeAccountMenu();
    $("#account-btn").focus();
  }
});

/* -- Theme --------------------------------------------------------------- */

// skins: the themes of the server, besides auto, light and dark; null until
// the list is read
let skins = null;
const skinsLoaded = [];

function applyThemeAttr() {
  const root = document.documentElement;
  const theme = pref("theme");
  let skin = null;
  if (!PREFS.theme.values.includes(theme)) {
    if (skins) skin = skins.find((s) => s.id === theme) || null;
    else {
      // list not read yet: the skin applied at load stays
      if (root.dataset.skin === theme) return;
      try { skin = JSON.parse(localStorage.getItem("wdd-skin") || "null"); } catch (e) { skin = null; }
      if (skin && skin.id !== theme) skin = null;
    }
  }
  let link = $("#skin-css");
  if (!skin) {
    // a skin removed from the server: automatic
    delete root.dataset.skin;
    if (link) link.remove();
    if (theme === "light" || theme === "dark") root.dataset.theme = theme;
    else delete root.dataset.theme;
    return;
  }
  localStorage.setItem("wdd-skin", JSON.stringify({ id: skin.id, scheme: skin.scheme, version: skin.version }));
  const href = "skins/" + encodeURIComponent(skin.id) + ".css?v=" + skin.version;
  if (!link) {
    link = document.createElement("link");
    link.rel = "stylesheet";
    link.id = "skin-css";
    document.head.append(link);
  }
  if (link.getAttribute("href") !== href) link.setAttribute("href", href);
  root.dataset.theme = skin.scheme === "dark" ? "dark" : "light";
  root.dataset.skin = skin.id;
}
applyThemeAttr();

function loadSkins() {
  return api("GET", "api/skins").then((list) => {
    skins = list;
    applyThemeAttr();
    skinsLoaded.forEach((f) => f());
  }).catch(() => {});
}
loadSkins();

/* -- Language of the interface -------------------------------------------- */
// The pages come translated from the server: a new language reloads them.

const langSelect = $("#lang-select");

function showLang(v) {
  if (!langSelect) return;
  if (!langSelect.options.length) {
    for (const [code, name] of [["auto", t("lang.auto")], ...I18N.langs.map((l) => [l.code, l.name])]) {
      langSelect.append(new Option(name, code));
    }
  }
  langSelect.value = v && [...langSelect.options].some((o) => o.value === v) ? v : "auto";
}

if (langSelect) {
  langSelect.addEventListener("change", async () => {
    langSelect.disabled = true;
    try {
      await api("PATCH", "api/me", { prefs: { lang: langSelect.value } });
      location.reload();
    } catch (e) {
      langSelect.disabled = false;
      toast(e.message, "bad");
    }
  });
}
