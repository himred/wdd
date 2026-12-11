// AllDebrid (https://alldebrid.com), API v4 (v4.1 where it replaces v4).
// Account: { token } = API key (https://alldebrid.com/apikeys/).

exports.name = "AllDebrid";
exports.site = "https://alldebrid.com";
exports.fields = [
  {
    key: "token",
    label: "API key",
    secret: true,
    url: "https://alldebrid.com/apikeys/",
    help: "The \u00ab API keys \u00bb page of your AllDebrid account.",
    i18n: { fr: { label: "Cl\u00e9 d'API", help: "Page \u00ab Cl\u00e9s API \u00bb de votre compte AllDebrid." } },
  },
];

const API = "https://api.alldebrid.com";

// No supports(): every link is tried, the service answers
// LINK_HOST_NOT_SUPPORTED for the hosts it does not handle.

// Error codes of the API documentation, by kind.
const KINDS = {
  AUTH_MISSING_APIKEY: "auth",
  AUTH_BAD_APIKEY: "auth",
  AUTH_BLOCKED: "auth",
  AUTH_USER_BANNED: "auth",
  ACCOUNT_INVALID: "auth",
  MAINTENANCE: "temporary",
  // servers and VPN are refused for some features: another service may do
  NO_SERVER: "unsupported",
  LINK_IS_MISSING: "unsupported",
  BAD_LINK: "unsupported",
  LINK_HOST_NOT_SUPPORTED: "unsupported",
  LINK_NOT_SUPPORTED: "unsupported",
  LINK_PASS_PROTECTED: "unsupported",
  REDIRECTOR_NOT_SUPPORTED: "unsupported",
  LINK_DOWN: "notFound",
  LINK_HOST_UNAVAILABLE: "hostDown",
  LINK_TEMPORARY_UNAVAILABLE: "hostDown",
  LINK_TOO_MANY_DOWNLOADS: "temporary",
  LINK_HOST_FULL: "temporary",
  LINK_HOST_LIMIT_REACHED: "quota",
  FREE_TRIAL_LIMIT_REACHED: "quota",
  MUST_BE_PREMIUM: "quota",
  LINK_ERROR: "unknown",
  REDIRECTOR_ERROR: "unknown",
  STREAM_INVALID_GEN_ID: "temporary",
  STREAM_INVALID_STREAM_ID: "temporary",
  DELAYED_INVALID_ID: "temporary",
  MAGNET_INVALID_ID: "notFound",
  MAGNET_INVALID_URI: "unsupported",
  MAGNET_INVALID_FILE: "unsupported",
  MAGNET_NO_URI: "unsupported",
  MAGNET_TOO_LARGE: "unsupported",
  MAGNET_MAGNET_TOO_BIG: "unsupported",
  MAGNET_TOO_MANY_ACTIVE: "quota",
  MAGNET_TOO_MANY: "quota",
  MAGNET_MUST_BE_PREMIUM: "quota",
  MAGNET_PROCESSING: "temporary",
  MAGNET_UPLOAD_FAILED: "temporary",
  MAGNET_FILE_UPLOAD_FAILED: "temporary",
  MAGNET_INTERNAL_ERROR: "temporary",
};

function errCode(r) {
  return r.json && r.json.error && r.json.error.code;
}

function fail(r, what, e) {
  e = e || (r.json && r.json.error) || {};
  const code = e.code;
  const msg = what + ": " + (code ? code + (e.message ? " (" + e.message + ")" : "") : "HTTP " + r.status);
  const kind = KINDS[code];
  if (kind) return err[kind](msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  if (r.status === 429 || r.status >= 500 || r.status === 0) return err.temporary(msg);
  return err.unknown(msg);
}

function ok(r) {
  return r.status === 200 && r.json && r.json.status === "success" && r.json.data;
}

function post(path, body, acct, timeout) {
  if (!acct.token) throw err.auth("no token");
  return http.post(API + path, body, { token: acct.token, timeout: timeout || 30 });
}

// delayed waits for a link the service prepares (some hosts, streams): it
// asks to poll every 5 seconds; past a few looks, the next attempt asks again.
function delayed(id, acct) {
  for (let i = 0; i < 2; i++) {
    sleep(5);
    const r = post("/v4/link/delayed", { id: String(id) }, acct);
    if (!ok(r)) throw fail(r, "link/delayed");
    const d = r.json.data;
    if (d.status === 2 && d.link) return d.link;
    if (d.status === 3) throw err.unknown("link/delayed: the link could not be generated");
  }
  throw err.temporary("AllDebrid prepares the link");
}

exports.unrestrict = function (url, acct) {
  const r = post("/v4/link/unlock", { link: url }, acct, 60);
  if (!ok(r)) throw fail(r, "link/unlock");
  const d = r.json.data;
  let link = d.link;
  let name = d.filename;
  let size = d.filesize || 0;
  if (!link && d.delayed) link = delayed(d.delayed, acct);
  // a video site: several qualities, the biggest file is the best one
  if (!link && Array.isArray(d.streams) && d.streams.length && d.id) {
    let best = d.streams[0];
    for (const s of d.streams) if ((s.filesize || 0) > (best.filesize || 0)) best = s;
    const s = post("/v4/link/streaming", { id: String(d.id), stream: String(best.id) }, acct, 60);
    if (!ok(s)) throw fail(s, "link/streaming");
    const sd = s.json.data;
    name = sd.filename || name;
    size = sd.filesize || size;
    link = sd.link || (sd.delayed ? delayed(sd.delayed, acct) : "");
  }
  if (!link) throw err.unknown("link/unlock: no download link");
  // size may be an estimation: the size served by the download wins
  return { url: link, name: name, size: size };
};

exports.account = function (acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.get(API + "/v4/user", { token: acct.token, timeout: 20 });
  if (!ok(r) || !r.json.data.user) throw fail(r, "user");
  const u = r.json.data.user;
  const info = {
    premium: !!u.isPremium,
    plan: u.isTrial ? "trial" : u.isPremium ? "premium" : "free",
    quotas: [],
  };
  if (u.premiumUntil > 0) info.expires = u.premiumUntil;
  return info;
};

// -- Torrents --------------------------------------------------------------
// The service downloads every file of the torrent (no choice): wdd chooses
// among the links once done. A file link (alldebrid.com/f/...) is unlocked
// like any link.

// status codes: 0 queued, 1 downloading, 2 compressing, 3 uploading,
// 4 ready, 5 and more an error
function magnet(id, acct) {
  const r = post("/v4.1/magnet/status", { id: String(id) }, acct);
  if (!ok(r)) throw fail(r, "magnet/status");
  let m = r.json.data.magnets;
  if (Array.isArray(m)) m = m.find((x) => String(x.id) === String(id)) || (m.length === 1 ? m[0] : null);
  if (!m || typeof m !== "object") throw err.notFound("torrent " + id + " not found");
  return m;
}

// files flattens the tree of the files: {n, s, l} files, {n, e} folders.
function files(nodes, dir, out) {
  for (const f of nodes || []) {
    if (!f || !f.n) continue;
    if (Array.isArray(f.e)) {
      files(f.e, dir + f.n + "/", out);
    } else if (f.l) {
      out.push({ url: f.l, name: f.n, path: dir + f.n, size: f.s || 0 });
    }
  }
  return out;
}

exports.torrentAdd = function (uri, acct) {
  const r = post("/v4/magnet/upload", { "magnets[]": uri }, acct, 60);
  if (!ok(r)) throw fail(r, "magnet/upload");
  const m = (r.json.data.magnets || [])[0];
  if (!m) throw err.unknown("magnet/upload: no answer");
  if (m.error) throw fail(r, "magnet/upload", m.error);
  if (!m.id) throw err.unknown("magnet/upload: no id");
  return String(m.id);
};

exports.torrentInfo = function (id, acct) {
  const m = magnet(id, acct);
  const c = m.statusCode;
  const out = {
    name: m.filename,
    size: m.size || 0,
    progress: m.size > 0 ? (m.downloaded || 0) / m.size * 100 : 0,
    speed: m.downloadSpeed || 0,
    seeders: m.seeders || 0,
  };
  if (c === 0) out.status = "queued";
  else if (c >= 1 && c <= 3) out.status = "downloading";
  else if (c === 4) out.status = "done";
  else {
    out.status = "error";
    out.message = "AllDebrid: " + (m.status || "error " + c);
    return out;
  }
  if (out.status === "done") {
    out.progress = 100;
    const r = post("/v4/magnet/files", { "id[]": String(id) }, acct);
    if (!ok(r)) throw fail(r, "magnet/files");
    const list = r.json.data.magnets || [];
    const f = list.find((x) => String(x.id) === String(id)) || (list.length === 1 ? list[0] : null);
    if (f && f.error) throw fail(r, "magnet/files", f.error);
    out.links = files(f && f.files, "", []);
    if (!out.links.length) {
      out.status = "error";
      out.message = "AllDebrid: no file in the torrent";
    }
  }
  return out;
};

exports.torrentDelete = function (id, acct) {
  const r = post("/v4/magnet/delete", { id: String(id) }, acct);
  if (ok(r) || errCode(r) === "MAGNET_INVALID_ID") return;
  throw fail(r, "magnet/delete");
};

// -- Cleanup ---------------------------------------------------------------
// After a download: the finished or failed torrents but those wdd still
// needs, then the recent links (kept only when the history is on in the
// account settings). Bounded per call: the rest goes the next time.

const CLEANUP_MAX = 100;

exports.cleanup = function (acct, keep) {
  const kept = new Set(((keep && keep.torrents) || []).map(String));
  let n = 0;
  for (const status of ["ready", "error", "expired"]) {
    const r = post("/v4.1/magnet/status", { status: status }, acct);
    if (!ok(r)) throw fail(r, "magnet/status");
    const list = Array.isArray(r.json.data.magnets) ? r.json.data.magnets : [];
    for (const m of list) {
      if (n >= CLEANUP_MAX) return n;
      if (kept.has(String(m.id))) continue;
      const x = post("/v4/magnet/delete", { id: String(m.id) }, acct);
      if (x.status === 429) return n;
      if (!ok(x) && errCode(x) !== "MAGNET_INVALID_ID") throw fail(x, "magnet/delete");
      n++;
    }
  }
  const h = http.get(API + "/v4/user/history", { token: acct.token, timeout: 30 });
  if (ok(h) && Array.isArray(h.json.data.links) && h.json.data.links.length) {
    const x = post("/v4/user/history/delete", {}, acct);
    if (!ok(x)) throw fail(x, "user/history/delete");
    n += h.json.data.links.length;
  }
  return n;
};
