// Real-Debrid (https://real-debrid.com)
// Account: { token } = private API token (https://real-debrid.com/apitoken).

exports.name = "Real-Debrid";
exports.site = "https://real-debrid.com";
exports.fields = [
  {
    key: "token",
    label: "Private API token",
    secret: true,
    url: "https://real-debrid.com/apitoken",
    help: "The \u00ab API token \u00bb page of your Real-Debrid account.",
    i18n: { fr: { label: "Jeton d'API priv\u00e9", help: "Page \u00ab API token \u00bb de votre compte Real-Debrid." } },
  },
];

const API = "https://api.real-debrid.com/rest/1.0";

// Supported hosts: regex list published by Real-Debrid, kept 6 hours.
let hostRegex = [];
let hostRegexAt = 0;

function loadHostRegex() {
  const now = Date.now();
  if (hostRegex.length && now - hostRegexAt < 6 * 3600 * 1000) return;
  const r = http.get(API + "/hosts/regex", { timeout: 20 });
  if (r.status !== 200 || !Array.isArray(r.json)) return;
  const list = [];
  for (const s of r.json) {
    // entries are written "/pattern/"
    const m = /^\/(.*)\/([a-z]*)$/.exec(s);
    try {
      list.push(m ? new RegExp(m[1], m[2]) : new RegExp(s));
    } catch (e) {
      log("bad host regex", s);
    }
  }
  if (list.length) {
    hostRegex = list;
    hostRegexAt = now;
  }
}

exports.supports = function (url) {
  try {
    loadHostRegex();
  } catch (e) {
    // list unreachable: let unrestrict decide
  }
  if (!hostRegex.length) return true;
  return hostRegex.some((re) => re.test(url));
};

// Map a Real-Debrid error (error_code in the JSON body) to a typed error.
// Codes: https://api.real-debrid.com/ (section "Error codes").
function fail(r, what) {
  const code = r.json && typeof r.json.error_code === "number" ? r.json.error_code : null;
  const msg = what + ": " + ((r.json && r.json.error) || "HTTP " + r.status) +
    (code !== null ? " (" + code + ")" : "");
  switch (code) {
    case 8: case 9: case 10: case 11: case 12: case 13: case 14: case 15: case 22:
      return err.auth(msg);
    case 18: case 21: case 23: case 36:
      return err.quota(msg);
    case 16: case 20:
      return err.unsupported(msg);
    case 17: case 19:
      return err.hostDown(msg);
    case 7: case 24: case 28: case 29: case 30: case 35:
      return err.notFound(msg);
    case -1: case 5: case 6: case 25: case 34:
      return err.temporary(msg);
  }
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  if (r.status === 429 || r.status >= 500) return err.temporary(msg);
  return err.unknown(msg);
}

exports.unrestrict = function (url, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.post(API + "/unrestrict/link", { link: url }, { token: acct.token });
  if (r.status !== 200 || !r.json || !r.json.download) throw fail(r, "unrestrict");
  return {
    url: r.json.download,
    name: r.json.filename,
    size: r.json.filesize,
  };
};

exports.account = function (acct) {
  if (!acct.token) throw err.auth("no token");
  const u = http.get(API + "/user", { token: acct.token, timeout: 20 });
  if (u.status !== 200 || !u.json) throw fail(u, "user");

  // Limits on some hosts only, the others are unlimited; each its own
  // period (reset: "daily", "weekly" or "monthly").
  const PERIOD = { daily: "day", weekly: "week", monthly: "month" };
  const quotas = [];
  const t = http.get(API + "/traffic", { token: acct.token, timeout: 20 });
  if (t.status === 200 && t.json) {
    for (const [host, v] of Object.entries(t.json)) {
      if (!v || typeof v !== "object" || !(v.limit > 0)) continue;
      const period = PERIOD[v.reset];
      if (v.type === "links") {
        quotas.push({ label: host, used: v.links, limit: v.limit, unit: "links", period: period });
      } else {
        // limit in gigabytes, or in bytes for type "bytes"
        const limit = v.type === "bytes" ? Math.round(v.limit / 1073741824 * 10) / 10 : v.limit;
        quotas.push({ label: host, used: Math.round(v.bytes / 1073741824 * 10) / 10, limit: limit, unit: "GB", period: period });
      }
    }
  }
  return {
    premium: u.json.type === "premium",
    plan: u.json.type,
    expires: u.json.expiration,
    quotas: quotas,
  };
};

// -- Torrents --------------------------------------------------------------
// Real-Debrid downloads the torrent, then gives one host link per chosen
// file, in the order of the file ids; each link goes through unrestrict.

const TORRENT_STATUS = {
  magnet_conversion: "metadata",
  waiting_files_selection: "select",
  queued: "queued",
  downloading: "downloading",
  compressing: "downloading",
  uploading: "downloading",
  downloaded: "done",
  magnet_error: "error",
  error: "error",
  virus: "error",
  dead: "error",
};

exports.torrentAdd = function (magnet, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.post(API + "/torrents/addMagnet", { magnet: magnet }, { token: acct.token });
  if ((r.status !== 200 && r.status !== 201) || !r.json || !r.json.id) throw fail(r, "addMagnet");
  return r.json.id;
};

exports.torrentInfo = function (id, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.get(API + "/torrents/info/" + encodeURIComponent(id), { token: acct.token, timeout: 20 });
  if (r.status === 404) throw err.notFound("torrent " + id + " not found");
  if (r.status !== 200 || !r.json) throw fail(r, "torrent info");
  const t = r.json;
  const status = TORRENT_STATUS[t.status] || "downloading";
  const files = (t.files || []).map((f) => ({ id: f.id, path: f.path, size: f.bytes, selected: f.selected === 1 }));
  const out = {
    status: status,
    message: status === "error" ? "Real-Debrid: " + t.status : "",
    name: t.original_filename || t.filename,
    size: t.bytes || t.original_bytes,
    progress: t.progress,
    speed: t.speed,
    seeders: t.seeders,
    files: files,
  };
  if (status === "done") {
    const links = t.links || [];
    const chosen = files.filter((f) => f.selected).sort((a, b) => a.id - b.id);
    // one link per chosen file; otherwise (files packed together) the names
    // come from unrestrict
    out.links = links.map((url, i) => links.length === chosen.length
      ? { url: url, name: chosen[i].path, size: chosen[i].size }
      : { url: url });
  }
  return out;
};

exports.torrentSelect = function (id, fileIds, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.post(API + "/torrents/selectFiles/" + encodeURIComponent(id),
    { files: fileIds.join(",") }, { token: acct.token });
  // 202: already done
  if (r.status !== 204 && r.status !== 202 && r.status !== 200) throw fail(r, "selectFiles");
};

exports.torrentDelete = function (id, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.request("DELETE", API + "/torrents/delete/" + encodeURIComponent(id), null, { token: acct.token });
  if (r.status !== 204 && r.status !== 404) throw fail(r, "delete torrent");
};

// -- Cleanup ---------------------------------------------------------------
// After a download: the history of the links, and the finished torrents but
// those wdd still needs. A torrent still downloading stays. Bounded per call
// (250 requests a minute at most): the rest goes the next time.

const CLEANUP_MAX = 200;
const TORRENT_FINISHED = ["downloaded", "error", "virus", "dead", "magnet_error"];

function rdList(path, acct) {
  const r = http.get(API + path, { token: acct.token, query: { limit: "1000" }, timeout: 30 });
  if (r.status === 204) return []; // nothing
  if (r.status !== 200 || !Array.isArray(r.json)) throw fail(r, path);
  return r.json;
}

// rdDelete returns false when Real-Debrid asks to slow down.
function rdDelete(path, acct) {
  const r = http.request("DELETE", API + path, null, { token: acct.token });
  if (r.status === 204 || r.status === 404) return true;
  if (r.status === 429) return false;
  throw fail(r, "delete");
}

exports.cleanup = function (acct, keep) {
  if (!acct.token) throw err.auth("no token");
  let n = 0;
  for (const d of rdList("/downloads", acct)) {
    if (n >= CLEANUP_MAX) return n;
    if (!rdDelete("/downloads/delete/" + encodeURIComponent(d.id), acct)) return n;
    n++;
  }
  const kept = new Set(keep.torrents || []);
  for (const t of rdList("/torrents", acct)) {
    if (n >= CLEANUP_MAX) return n;
    if (kept.has(t.id) || !TORRENT_FINISHED.includes(t.status)) continue;
    if (!rdDelete("/torrents/delete/" + encodeURIComponent(t.id), acct)) return n;
    n++;
  }
  return n;
};
