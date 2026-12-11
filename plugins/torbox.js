// TorBox (https://torbox.app), API v1 (https://api-docs.torbox.app).
// Account: { token } = API key (https://torbox.app/settings).

exports.name = "TorBox";
exports.site = "https://torbox.app";
exports.fields = [
  {
    key: "token",
    label: "API key",
    secret: true,
    url: "https://torbox.app/settings",
    help: "The \u00ab Settings \u00bb page of your TorBox account, API key section.",
    i18n: { fr: { label: "Cl\u00e9 d'API", help: "Page \u00ab Settings \u00bb de votre compte TorBox, rubrique API key." } },
  },
];

const API = "https://api.torbox.app/v1/api";

// The files of a torrent are given as their download request without the
// key: the key is added when the file is fetched, and never shows in a job.
const FILE = new RegExp("^" + API.replace(/[.\/]/g, "\\$&") + "/torrents/requestdl\\?torrent_id=(\\d+)&file_id=(\\d+)$");

// No supports(): every link is tried, the service answers UNSUPPORTED_SITE
// for the hosts it does not handle.

// Error codes of the API documentation, by kind.
const KINDS = {
  NO_AUTH: "auth",
  BAD_TOKEN: "auth",
  AUTH_ERROR: "auth",
  PLAN_RESTRICTED_FEATURE: "unsupported",
  UPGRADE_REQUIRED: "unsupported",
  ITEM_NOT_ALLOWED: "unsupported",
  DOWNLOAD_TOO_LARGE: "unsupported",
  UNSUPPORTED_SITE: "unsupported",
  URL_NOT_ALLOWED: "unsupported",
  BOZO_TORRENT: "unsupported",
  INVALID_OPTION: "unsupported",
  MISSING_REQUIRED_OPTION: "unsupported",
  ITEM_NOT_FOUND: "notFound",
  NOT_OWNER: "notFound",
  LINK_OFFLINE: "hostDown",
  TEMPORARILY_DISABLED: "hostDown",
  DOWNLOAD_SERVER_OFFLINE: "temporary",
  NO_SERVERS_AVAILABLE_ERROR: "temporary",
  AUTH_UNAVAILABLE: "temporary",
  DATABASE_ERROR: "temporary",
  UNKNOWN_ERROR: "temporary",
  DOWNLOAD_SERVER_ERROR: "temporary",
  DOWNLOAD_METADATA_ERROR: "temporary",
  STORAGE_ERROR: "temporary",
  RATE_LIMIT_EXCEEDED: "temporary",
  MONTHLY_LIMIT: "quota",
  COOLDOWN_LIMIT: "quota",
  ACTIVE_LIMIT: "quota",
  DOWNLOAD_LIMIT_REACHED: "quota",
  DAILY_BANDWIDTH_LIMIT_EXCEEDED: "quota",
  AIRLOCK_LIMIT_REACHED: "quota",
};

function code(r) {
  return r.json && r.json.error;
}

function fail(r, what) {
  const j = r.json || {};
  const detail = typeof j.detail === "string" ? j.detail : "";
  const msg = what + ": " + (j.error ? j.error + (detail ? " (" + detail + ")" : "") : "HTTP " + r.status);
  const kind = KINDS[j.error];
  if (kind) return err[kind](msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  if (r.status === 429 || r.status >= 500 || r.status === 0) return err.temporary(msg);
  return err.unknown(msg);
}

function ok(r) {
  return r.status === 200 && r.json && r.json.success === true;
}

function get(path, query, acct, timeout) {
  if (!acct.token) throw err.auth("no token");
  return http.get(API + path, { token: acct.token, query: query, timeout: timeout || 30 });
}

function post(path, body, acct, json, timeout) {
  if (!acct.token) throw err.auth("no token");
  return http.post(API + path, body, { token: acct.token, json: !!json, timeout: timeout || 60 });
}

function baseName(p) {
  return String(p || "").split("/").pop();
}

// requestdl gives the download link of a file (CDN, valid 3 hours to start).
function requestdl(kind, query, acct) {
  if (!acct.token) throw err.auth("no token");
  query.token = acct.token;
  const r = http.get(API + "/" + kind + "/requestdl", { query: query, timeout: 60 });
  if (!ok(r)) throw fail(r, kind + "/requestdl");
  if (typeof r.json.data !== "string" || !/^https?:\/\//.test(r.json.data)) throw err.unknown(kind + "/requestdl: no download link");
  return r.json.data;
}

// -- Links -----------------------------------------------------------------
// A link becomes a web download: TorBox fetches the file first, at once when
// it has it in its cache, otherwise in the background; until then the job
// is tried again later.

// web download ids by account and link
const webIds = {};

function webItem(id, acct) {
  const r = get("/webdl/mylist", { id: String(id), bypass_cache: "true" }, acct);
  if (code(r) === "ITEM_NOT_FOUND" || code(r) === "NOT_OWNER") return null;
  if (!ok(r)) throw fail(r, "webdl/mylist");
  return r.json.data && r.json.data.id !== undefined ? r.json.data : null;
}

function findWeb(url, acct) {
  const r = get("/webdl/mylist", { bypass_cache: "true" }, acct);
  if (!ok(r)) throw fail(r, "webdl/mylist");
  const list = Array.isArray(r.json.data) ? r.json.data : [];
  return list.find((x) => x.original_url === url && x.download_present) || list.find((x) => x.original_url === url) || null;
}

function ready(it) {
  return !!it.download_present && !!(it.download_finished || it.cached);
}

function failed(it) {
  return /^failed|error/i.test(String(it.download_state || "")) || !!it.error;
}

exports.unrestrict = function (url, acct) {
  const f = FILE.exec(url);
  if (f) return { url: requestdl("torrents", { torrent_id: f[1], file_id: f[2] }, acct) };

  const key = acct.token + "|" + url;
  let it = webIds[key] ? webItem(webIds[key], acct) : null;
  if (!it) it = findWeb(url, acct);
  if (!it) {
    const r = post("/webdl/createwebdownload", { link: url }, acct);
    if (!ok(r)) throw fail(r, "webdl/createwebdownload");
    const id = r.json.data && r.json.data.webdownload_id;
    if (id === undefined || id === null) throw err.unknown("webdl/createwebdownload: no id");
    webIds[key] = id;
    // a file of the cache is there at once
    for (let i = 0; i < 2 && !(it && (ready(it) || failed(it))); i++) {
      sleep(4);
      it = webItem(id, acct);
    }
    if (!it) throw err.temporary("TorBox prepares the file");
  }
  webIds[key] = it.id;
  if (failed(it)) {
    delete webIds[key];
    post("/webdl/controlwebdownload", { webdl_id: Number(it.id), operation: "delete" }, acct, true);
    throw err.hostDown("TorBox: " + (it.error || it.download_state));
  }
  if (!ready(it)) {
    throw err.temporary("TorBox prepares the file (" + Math.round((it.progress || 0) * 100) + "%)");
  }
  const files = Array.isArray(it.files) ? it.files : [];
  // a folder link gives several files: one job is one file
  if (files.length > 1) throw err.unsupported("folder link (" + files.length + " files)");
  const q = { web_id: String(it.id) };
  if (files.length) q.file_id = String(files[0].id);
  const file = files[0] || {};
  return {
    url: requestdl("webdl", q, acct),
    name: file.short_name || baseName(file.name) || it.name,
    size: file.size || it.size || 0,
  };
};

const PLANS = ["free", "essential", "pro", "standard"];

exports.account = function (acct) {
  const r = get("/user/me", null, acct, 20);
  if (!ok(r) || !r.json.data) throw fail(r, "user/me");
  const u = r.json.data;
  const until = u.premium_expires_at ? new Date(u.premium_expires_at).getTime() : 0;
  const info = {
    premium: until > Date.now(),
    plan: PLANS[u.plan] || "plan " + u.plan,
    quotas: [],
  };
  if (until > 0) info.expires = u.premium_expires_at;
  return info;
};

// -- Torrents --------------------------------------------------------------
// TorBox downloads every file of the torrent (no choice): wdd chooses among
// the links once done. Torrents are added without seeding.

function torrent(id, acct) {
  const r = get("/torrents/mylist", { id: String(id), bypass_cache: "true" }, acct);
  if (code(r) === "ITEM_NOT_FOUND" || code(r) === "NOT_OWNER") throw err.notFound("torrent " + id + " not found");
  if (!ok(r)) throw fail(r, "torrents/mylist");
  const t = r.json.data;
  if (!t || Array.isArray(t) || t.id === undefined) throw err.notFound("torrent " + id + " not found");
  return t;
}

exports.torrentAdd = function (uri, acct) {
  const r = post("/torrents/createtorrent", { magnet: uri, seed: "3", allow_zip: "false" }, acct);
  if (!ok(r)) throw fail(r, "torrents/createtorrent");
  const d = r.json.data || {};
  if (d.torrent_id === undefined || d.torrent_id === null) {
    throw err.quota("torrents/createtorrent: " + (r.json.detail || "no torrent id"));
  }
  return String(d.torrent_id);
};

exports.torrentInfo = function (id, acct) {
  const t = torrent(id, acct);
  const state = String(t.download_state || "").toLowerCase();
  const out = {
    name: t.name,
    size: t.size || 0,
    progress: (t.progress || 0) * 100,
    speed: t.download_speed || 0,
    seeders: t.seeds || 0,
  };
  if (t.download_present && (t.download_finished || t.cached)) out.status = "done";
  else if (/^failed|error/.test(state)) {
    out.status = "error";
    out.message = "TorBox: " + (t.tracker_message || t.download_state);
    return out;
  } else if (/^metadl|^checking/.test(state)) out.status = "metadata";
  else if (/^queued|^paused/.test(state)) out.status = "queued";
  else out.status = "downloading";
  if (out.status === "done") {
    out.progress = 100;
    out.links = (Array.isArray(t.files) ? t.files : []).map((f) => ({
      url: API + "/torrents/requestdl?torrent_id=" + t.id + "&file_id=" + f.id,
      name: f.short_name || baseName(f.name),
      path: f.name,
      size: f.size || 0,
    }));
    if (!out.links.length) {
      out.status = "error";
      out.message = "TorBox: no file in the torrent";
    }
  }
  return out;
};

exports.torrentDelete = function (id, acct) {
  const r = post("/torrents/controltorrent", { torrent_id: Number(id), operation: "delete" }, acct, true);
  if (ok(r) || code(r) === "ITEM_NOT_FOUND" || code(r) === "NOT_OWNER") return;
  throw fail(r, "torrents/controltorrent");
};

// -- Cleanup ---------------------------------------------------------------
// After a download: the finished or failed torrents but those wdd still
// needs, then the finished or failed web downloads. Bounded per call: the
// rest goes the next time.

const CLEANUP_MAX = 50;

exports.cleanup = function (acct, keep) {
  const kept = new Set(((keep && keep.torrents) || []).map(String));
  let n = 0;
  const lists = [
    { path: "/torrents/mylist", control: "/torrents/controltorrent", key: "torrent_id" },
    { path: "/webdl/mylist", control: "/webdl/controlwebdownload", key: "webdl_id" },
  ];
  for (const l of lists) {
    const r = get(l.path, { bypass_cache: "true" }, acct);
    if (!ok(r)) throw fail(r, l.path.slice(1));
    for (const it of Array.isArray(r.json.data) ? r.json.data : []) {
      if (n >= CLEANUP_MAX) return n;
      if (l.key === "torrent_id" && kept.has(String(it.id))) continue;
      if (!ready(it) && !failed(it)) continue;
      const body = { operation: "delete" };
      body[l.key] = Number(it.id);
      const x = post(l.control, body, acct, true);
      if (x.status === 429) return n;
      if (!ok(x) && code(x) !== "ITEM_NOT_FOUND" && code(x) !== "NOT_OWNER") throw fail(x, l.control.slice(1));
      n++;
    }
  }
  return n;
};
