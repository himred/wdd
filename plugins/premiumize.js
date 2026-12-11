// Premiumize.me (https://www.premiumize.me), API of
// https://www.premiumize.me/api.
// Account: { token } = API key (https://www.premiumize.me/account).

exports.name = "Premiumize";
exports.site = "https://www.premiumize.me";
exports.fields = [
  {
    key: "token",
    label: "API key",
    secret: true,
    url: "https://www.premiumize.me/account",
    help: "The \u00ab Account \u00bb page of your Premiumize account.",
    i18n: { fr: { label: "Cl\u00e9 d'API", help: "Page \u00ab Account \u00bb de votre compte Premiumize." } },
  },
];

const API = "https://www.premiumize.me/api";

// The files of the cloud (torrents) are given as links to this page: their
// download link comes from the file id when the file is fetched.
const FILE = /^https:\/\/www\.premiumize\.me\/file\?id=([A-Za-z0-9_-]+)$/;
const FILE_PAGE = "https://www.premiumize.me/file?id=";

// No supports(): every link is tried, the service answers
// service_unsupported for the hosts it does not handle.

// Error codes of the API documentation, by kind. The HTTP status is 200
// for them all.
const KINDS = {
  link_generation_failed: "temporary",
  transient_error: "temporary",
  rate_limit_reached: "temporary",
  service_down: "hostDown",
  service_limit_reached: "quota",
  account_limit_reached: "quota",
  semi_permanent_error: "unknown",
  service_unsupported: "unsupported",
  invalid_request: "unsupported",
  permanent_error: "unsupported",
  not_found: "notFound",
  authentication_failed: "auth",
  permission_denied: "auth",
  unknown_error: "temporary",
};

function fail(r, what) {
  const j = r.json || {};
  const msg = what + ": " + (j.code || j.message ? (j.code || "error") + (j.message ? " (" + j.message + ")" : "") : "HTTP " + r.status);
  const kind = KINDS[j.code];
  if (kind) return err[kind](msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  if (r.status === 429 || r.status >= 500 || r.status === 0) return err.temporary(msg);
  return err.unknown(msg);
}

function ok(r) {
  return r.status === 200 && r.json && r.json.status === "success";
}

function get(path, query, acct, timeout) {
  if (!acct.token) throw err.auth("no token");
  return http.get(API + path, { token: acct.token, query: query, timeout: timeout || 30 });
}

function post(path, body, acct, timeout) {
  if (!acct.token) throw err.auth("no token");
  return http.post(API + path, body, { token: acct.token, timeout: timeout || 30 });
}

function baseName(p) {
  return String(p || "").split("/").pop();
}

exports.unrestrict = function (url, acct) {
  const m = FILE.exec(url);
  if (m) {
    const r = get("/item/details", { id: m[1] }, acct);
    if (!ok(r)) throw fail(r, "item/details");
    if (!r.json.link) throw err.notFound("item/details: no link");
    return { url: r.json.link, name: r.json.name, size: r.json.size || 0 };
  }
  const r = post("/transfer/directdl", { src: url }, acct, 60);
  if (!ok(r)) throw fail(r, "transfer/directdl");
  const c = Array.isArray(r.json.content) ? r.json.content : [];
  // a folder link gives several files: one job is one file
  if (c.length !== 1) throw err.unsupported(c.length ? "folder link (" + c.length + " files)" : "transfer/directdl: no file");
  if (!c[0].link) throw err.unknown("transfer/directdl: no download link");
  return { url: c[0].link, name: baseName(c[0].path), size: c[0].size || 0 };
};

exports.account = function (acct) {
  const r = get("/account/info", null, acct, 20);
  if (!ok(r)) throw fail(r, "account/info");
  const until = r.json.premium_until || 0;
  const info = { premium: until * 1000 > Date.now(), quotas: [] };
  info.plan = info.premium ? "premium" : "free";
  if (until > 0) info.expires = until;
  // fair use: the share of the points used, in [0, 1]
  if (typeof r.json.limit_used === "number") {
    info.quotas.push({ label: "Fair use", used: Math.round(r.json.limit_used * 1000) / 10, limit: 100, unit: "%" });
  }
  return info;
};

// -- Torrents --------------------------------------------------------------
// A transfer downloads the whole torrent into the cloud (no choice): wdd
// chooses among the files once done. The files stay in the cloud until the
// torrent is removed (torrentDelete, cleanup).

function transfers(acct) {
  const r = get("/transfer/list", null, acct);
  if (!ok(r)) throw fail(r, "transfer/list");
  return Array.isArray(r.json.transfers) ? r.json.transfers : [];
}

function transfer(id, acct) {
  const t = transfers(acct).find((x) => String(x.id) === String(id));
  if (!t) throw err.notFound("torrent " + id + " not found");
  return t;
}

// folderFiles lists the files of a folder and its sub-folders.
function folderFiles(id, dir, acct, out, depth) {
  const r = get("/folder/list", { id: id }, acct);
  if (!ok(r)) throw fail(r, "folder/list");
  for (const it of r.json.content || []) {
    if (out.length >= 1000) break;
    if (it.type === "folder") {
      if (depth < 8) folderFiles(it.id, dir + it.name + "/", acct, out, depth + 1);
    } else if (it.id) {
      out.push({ url: FILE_PAGE + it.id, name: it.name, path: dir + it.name, size: it.size || 0 });
    }
  }
  return out;
}

// root is the id of the root folder of the account, never removed with a
// torrent.
const roots = {};
function root(acct) {
  if (!roots[acct.token]) {
    const r = get("/folder/list", null, acct);
    if (!ok(r) || !r.json.folder_id) throw fail(r, "folder/list");
    roots[acct.token] = r.json.folder_id;
  }
  return roots[acct.token];
}

// removeTransfer removes a transfer and what it put in the cloud: its file,
// or its own folder (never the root).
function removeTransfer(t, acct) {
  if (t.file_id) {
    const r = post("/item/delete", { id: t.file_id }, acct);
    if (!ok(r) && !(r.json && r.json.code === "not_found")) throw fail(r, "item/delete");
  } else if (t.folder_id && t.folder_id !== root(acct)) {
    const r = post("/folder/delete", { id: t.folder_id }, acct);
    if (!ok(r) && !(r.json && r.json.code === "not_found")) throw fail(r, "folder/delete");
  }
  const r = post("/transfer/delete", { id: t.id }, acct);
  if (!ok(r) && !(r.json && r.json.code === "not_found")) throw fail(r, "transfer/delete");
}

exports.torrentAdd = function (uri, acct) {
  const r = post("/transfer/create", { src: uri }, acct, 60);
  if (!ok(r)) throw fail(r, "transfer/create");
  if (!r.json.id) throw err.unknown("transfer/create: no id");
  return String(r.json.id);
};

exports.torrentInfo = function (id, acct) {
  const t = transfer(id, acct);
  const out = { name: t.name, progress: (t.progress || 0) * 100 };
  switch (t.status) {
    case "queued":
      out.status = "queued";
      break;
    case "running":
      out.status = "downloading";
      break;
    case "finished":
    case "seeding":
      out.status = "done";
      break;
    default:
      out.status = "error";
      out.message = "Premiumize: " + (t.message || t.status || "error");
      return out;
  }
  if (out.status === "done") {
    out.progress = 100;
    if (t.file_id) {
      const r = get("/item/details", { id: t.file_id }, acct);
      if (!ok(r)) throw fail(r, "item/details");
      out.links = [{ url: FILE_PAGE + t.file_id, name: r.json.name, path: r.json.name, size: r.json.size || 0 }];
    } else if (t.folder_id) {
      out.links = folderFiles(t.folder_id, "", acct, [], 0);
    } else {
      out.links = [];
    }
    if (!out.links.length) {
      out.status = "error";
      out.message = "Premiumize: no file in the cloud";
    }
    out.size = out.links.reduce((s, l) => s + l.size, 0);
  }
  return out;
};

exports.torrentDelete = function (id, acct) {
  const t = transfers(acct).find((x) => String(x.id) === String(id));
  if (t) removeTransfer(t, acct);
};

// -- Cleanup ---------------------------------------------------------------
// After a download: the finished or failed transfers, with their files in
// the cloud, but those wdd still needs. Bounded per call: the rest goes the
// next time.

const CLEANUP_MAX = 50;

exports.cleanup = function (acct, keep) {
  const kept = new Set(((keep && keep.torrents) || []).map(String));
  let n = 0;
  for (const t of transfers(acct)) {
    if (n >= CLEANUP_MAX) break;
    if (kept.has(String(t.id)) || t.status === "queued" || t.status === "running") continue;
    removeTransfer(t, acct);
    n++;
  }
  return n;
};
