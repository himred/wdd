// Debrid-Link (https://debrid-link.com), API v2.
// Account: { token } = private API key (https://debrid-link.com/webapp/apikey).

exports.name = "Debrid-Link";
exports.site = "https://debrid-link.com";
exports.fields = [
  {
    key: "token",
    label: "Private API key",
    secret: true,
    url: "https://debrid-link.com/webapp/apikey",
    help: "The \u00ab API key \u00bb page of your Debrid-Link account.",
    i18n: { fr: { label: "Cl\u00e9 d'API priv\u00e9e", help: "Page \u00ab API key \u00bb de votre compte Debrid-Link." } },
  },
];

const API = "https://debrid-link.com/api/v2";

// No supports(): every link is tried, the service answers hostNotValid for
// the hosts it does not handle.

// Error codes of the API documentation, by kind.
const KINDS = {
  badToken: "auth",
  unverifiedEmail: "auth",
  accountLocked: "auth",
  // the address of the request refused (VPN, server)
  serverNotAllowed: "auth",
  maxLink: "quota",
  maxLinkHost: "quota",
  maxData: "quota",
  maxDataHost: "quota",
  hostNotValid: "unsupported",
  badFileUrl: "unsupported",
  notFreeHost: "unsupported",
  maintenanceHost: "hostDown",
  fileNotAvailable: "hostDown",
  fileNotFound: "notFound",
  infringingFile: "notFound",
  badFilePassword: "notFound",
  notDebrid: "temporary",
  internalError: "temporary",
  freeServerOverload: "temporary",
  floodDetected: "temporary",
  // too many files at once from this host: another account, or later
  maxSimultaneousFilesHost: "temporary",
  badId: "notFound",
  notAddTorrent: "unsupported",
  torrentTooBig: "unsupported",
  badTorrentFile: "unsupported",
  maxTorrent: "quota",
  maxTransfer: "quota",
};

function fail(r, what) {
  const code = r.json && r.json.error;
  const msg = what + ": " + (code || "HTTP " + r.status);
  const kind = KINDS[code];
  if (kind) return err[kind](msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  if (r.status === 429 || r.status >= 500 || r.status === 0) return err.temporary(msg);
  return err.unknown(msg);
}

function ok(r) {
  return r.status === 200 && r.json && r.json.success === true;
}

// SEED: the links of the files of a torrent, direct already.
const SEED = /^https:\/\/[a-z0-9.-]+\.debrid\.link\//i;

exports.unrestrict = function (url, acct) {
  if (!acct.token) throw err.auth("no token");
  // a file of a torrent of the seedbox: its name comes from the torrent
  if (SEED.test(url)) return { url: url };
  const r = http.post(API + "/downloader/add", { url: url }, { token: acct.token });
  if (!ok(r)) throw fail(r, "downloader/add");
  let v = r.json.value;
  // a folder link gives several files: one job is one file
  if (Array.isArray(v)) {
    if (v.length !== 1) throw err.unsupported("folder link (" + v.length + " files)");
    v = v[0];
  }
  if (!v || !v.downloadUrl) throw err.unknown("downloader/add: no download link");
  // size may be an estimation: the size served by the download wins
  return { url: v.downloadUrl, name: v.name, size: v.size || 0 };
};

const PLANS = ["free", "premium", "lifetime"];

exports.account = function (acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.get(API + "/account/infos", { token: acct.token, timeout: 20 });
  if (!ok(r)) throw fail(r, "account/infos");
  const v = r.json.value;
  const info = {
    premium: v.accountType >= 1,
    plan: PLANS[v.accountType] || "account " + v.accountType,
  };
  // premiumLeft: seconds; a lifetime account has no end
  if (v.accountType === 1 && v.premiumLeft > 0) {
    info.expires = Math.floor(Date.now() / 1000) + v.premiumLeft;
  }

  const quotas = [];
  const l = http.get(API + "/downloader/limits", { token: acct.token, timeout: 20 });
  if (ok(l) && l.json.value) {
    const lv = l.json.value;
    // every limit is daily; nextResetSeconds.value: seconds before the next
    // start from zero
    const next = lv.nextResetSeconds && lv.nextResetSeconds.value > 0
      ? Math.floor(Date.now() / 1000) + lv.nextResetSeconds.value : undefined;
    const day = (q) => Object.assign(q, { period: "day", reset: next });
    if (lv.usagePercent && lv.usagePercent.value > 0) {
      quotas.push(day({ label: "Global", used: lv.usagePercent.current, limit: lv.usagePercent.value, unit: "%" }));
    }
    for (const h of lv.hosters || []) {
      if (h.daySize && h.daySize.value > 0) {
        quotas.push(day({ label: h.name, used: Math.round(h.daySize.current / 1073741824 * 10) / 10,
          limit: Math.round(h.daySize.value / 1073741824 * 10) / 10, unit: "GB" }));
      }
      if (h.dayCount && h.dayCount.value > 0) {
        quotas.push(day({ label: h.name, used: h.dayCount.current, limit: h.dayCount.value, unit: "links" }));
      }
    }
  }
  info.quotas = quotas;
  return info;
};

// -- Torrents --------------------------------------------------------------
// The seedbox downloads the torrent. It is added waiting (wait), the files
// are chosen by giving the unwanted ones, then each file has a direct link.

// seedbox status: 0 paused, 1 queued, 2 verifying, 4 downloading,
// 8 seeding, 100 finished
const SEED_DONE = [8, 100];

function seedTorrent(id, acct) {
  const r = http.get(API + "/seedbox/list", { token: acct.token, query: { ids: id }, timeout: 20 });
  if (!ok(r)) {
    if (r.json && r.json.error === "badId") throw err.notFound("torrent " + id + " not found");
    throw fail(r, "seedbox/list");
  }
  const t = (Array.isArray(r.json.value) ? r.json.value : []).find((x) => x.id === id);
  if (!t) throw err.notFound("torrent " + id + " not found");
  return t;
}

function baseName(p) {
  return String(p || "").split("/").pop();
}

exports.torrentAdd = function (magnet, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.post(API + "/seedbox/add", { url: magnet, wait: true }, { token: acct.token, timeout: 60 });
  if (!ok(r) || !r.json.value || !r.json.value.id) throw fail(r, "seedbox/add");
  return r.json.value.id;
};

exports.torrentInfo = function (id, acct) {
  if (!acct.token) throw err.auth("no token");
  const t = seedTorrent(id, acct);
  const files = (t.files || []).map((f) => ({ id: f.id, path: f.name, size: f.size }));
  let status;
  if (t.wait) status = files.length ? "select" : "metadata";
  else if (SEED_DONE.includes(t.status) || t.downloadPercent >= 100) status = "done";
  else if (t.status === 0 || t.status === 1) status = "queued";
  else status = "downloading";
  const out = {
    status: status,
    name: t.name,
    size: t.totalSize,
    progress: t.downloadPercent,
    speed: t.downloadSpeed,
    seeders: t.peersConnected,
    files: files,
  };
  if (status === "done") {
    // the unwanted files never reach 100
    out.links = (t.files || []).filter((f) => f.downloadPercent >= 100 && f.downloadUrl)
      .map((f) => ({ url: f.downloadUrl, name: baseName(f.name), size: f.size }));
    if (!out.links.length) {
      out.status = "error";
      out.message = "Debrid-Link: no file downloaded";
    }
  }
  return out;
};

exports.torrentSelect = function (id, fileIds, acct) {
  if (!acct.token) throw err.auth("no token");
  const t = seedTorrent(id, acct);
  const wanted = new Set(fileIds.map(String));
  const unwanted = (t.files || []).map((f) => f.id).filter((f) => !wanted.has(String(f)));
  const r = http.post(API + "/seedbox/" + encodeURIComponent(id) + "/config",
    { "files-unwanted": JSON.stringify(unwanted) }, { token: acct.token });
  if (!ok(r)) throw fail(r, "seedbox/config");
};

exports.torrentDelete = function (id, acct) {
  if (!acct.token) throw err.auth("no token");
  const r = http.request("DELETE", API + "/seedbox/" + encodeURIComponent(id) + "/remove", null, { token: acct.token });
  if (ok(r) || r.status === 404 || (r.json && r.json.error === "badId")) return;
  throw fail(r, "seedbox/remove");
};

// -- Cleanup ---------------------------------------------------------------
// After a download: the history of the links (downloader list), a page at a
// time, then the finished torrents of the seedbox but those wdd still needs.
// Bounded per call: the rest goes the next time.

const CLEANUP_MAX = 200;

exports.cleanup = function (acct, keep) {
  if (!acct.token) throw err.auth("no token");
  let n = 0;
  while (n < CLEANUP_MAX) {
    const r = http.get(API + "/downloader/list", { token: acct.token, timeout: 30 });
    if (!ok(r)) throw fail(r, "downloader/list");
    const list = Array.isArray(r.json.value) ? r.json.value : [];
    let removed = 0;
    for (const d of list) {
      if (n >= CLEANUP_MAX) break;
      const x = http.request("DELETE", API + "/downloader/" + encodeURIComponent(d.id) + "/remove", null, { token: acct.token });
      if (x.status === 429) return n;
      if (x.status >= 300 && x.status !== 404) throw fail(x, "downloader/remove");
      n++;
      removed++;
    }
    if (!removed) break;
  }
  const kept = new Set((keep && keep.torrents) || []);
  const done = [];
  for (let page = 0; page < 10 && n + done.length < CLEANUP_MAX; page++) {
    const r = http.get(API + "/seedbox/list", { token: acct.token, query: { page: String(page), perPage: "100" }, timeout: 30 });
    if (!ok(r)) throw fail(r, "seedbox/list");
    for (const t of Array.isArray(r.json.value) ? r.json.value : []) {
      if (n + done.length >= CLEANUP_MAX) break;
      if (!kept.has(t.id) && !t.wait && (SEED_DONE.includes(t.status) || t.downloadPercent >= 100)) done.push(t.id);
    }
    if (!r.json.pagination || r.json.pagination.next < 0) break;
  }
  // at most 100 ids a call
  for (let i = 0; i < done.length; i += 100) {
    const ids = done.slice(i, i + 100);
    const x = http.request("DELETE", API + "/seedbox/" + ids.join(",") + "/remove", null, { token: acct.token });
    if (x.status === 429) return n;
    if (!ok(x)) throw fail(x, "seedbox/remove");
    n += ids.length;
  }
  return n;
};
