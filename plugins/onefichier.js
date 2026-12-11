// 1fichier (https://1fichier.com): a premium account of the file host itself,
// not a debrid service. It takes the links of 1fichier only, and gives a
// direct link through the API of the account.
// Account: { token } = API key of the account.
//
// The API locks the address that calls it too often ("Flood detected: IP
// Locked"): the calls of this plugin are spaced out, and a lock is a
// temporary error, retried later. The name and the size of a file come from
// the headers of its direct link, as the API gives only the link.

exports.name = "1fichier";
exports.site = "https://1fichier.com";
exports.fields = [
  {
    key: "token",
    label: "API key",
    secret: true,
    help: "In the settings of the 1fichier account, API section: the key of a premium account.",
    i18n: { fr: { label: "Cl\u00e9 d'API", help: "Dans les param\u00e8tres du compte 1fichier, rubrique API : la cl\u00e9 d'un compte premium." } },
  },
];

const API = "https://api.1fichier.com/v1";

// a file link: https://1fichier.com/?abcdef0123 (www. or not), on 1fichier.com
// or one of the other names of the same host; other parameters after the id
// (&af=... of the referral links) left out
const DOMAINS = ["1fichier.com", "alterupload.com", "cjoint.net", "desfichiers.net", "dfichiers.com",
  "megadl.fr", "mesfichiers.org", "piecejointe.net", "pjointe.com", "tenvoi.com", "dl4free.com"];
const LINK = new RegExp("^https?://(?:www\\.)?(?:" + DOMAINS.map((d) => d.replace(/\./g, "\\.")).join("|") +
  ")/\\?([a-z0-9]{5,20})(?:[&#].*)?$", "i");

// the least time between two calls to the API, all accounts together
const GAP = 3000;
let lastCall = 0;

// user/info answers once every few minutes only: its result is kept 10
// minutes by key, and the last good one stands in during a flood lock
const INFO_TTL = 600 * 1000;
const infos = {};

exports.supports = function (url) {
  return LINK.test(String(url).trim());
};

// fail turns an answer of the API into a typed error. Messages end with a
// number ("Resource not found #469"); "Flood detected: IP Locked" is a lock
// of a few minutes.
function fail(r, what) {
  const text = (r.json && (r.json.message || r.json.status)) || "HTTP " + r.status;
  const msg = what + ": " + text;
  const t = String(text).toLowerCase();
  if (r.status === 0 || r.status === 429 || r.status >= 500) return err.temporary(msg);
  if (/flood detected|ip locked|user locked|locations? allowed at a time/.test(t)) return err.temporary(msg);
  if (/not authenticated|no such user|owner locked|must be a customer/.test(t)) return err.auth(msg);
  if (/invalid password|password not provided/.test(t)) return err.unsupported(what + ": password-protected file");
  if (/resource not allowed/.test(t)) return err.unsupported(what + ": access to the file restricted by its owner");
  if (/resource not found/.test(t) || r.status === 404) return err.notFound(msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  return err.unknown(msg);
}

// call posts to the API with the key of the account, spaced out from the
// previous call
function call(path, body, acct) {
  if (!acct.token) throw err.auth("API key missing");
  const wait = lastCall + GAP - Date.now();
  if (wait > 0) sleep(wait / 1000);
  lastCall = Date.now();
  const r = http.post(API + path, body, { json: true, token: acct.token, timeout: 30 });
  lastCall = Date.now();
  return r;
}

// fileName reads the name of a Content-Disposition header: filename*=
// (RFC 5987, UTF-8) first, then filename=
function fileName(cd) {
  if (!cd) return "";
  let m = /filename\*\s*=\s*(?:utf-8|UTF-8)''([^;]+)/.exec(cd);
  if (m) {
    try {
      return decodeURIComponent(m[1].trim());
    } catch (e) {
      // badly encoded: the plain form below
    }
  }
  m = /filename\s*=\s*("([^"]*)"|[^;]+)/i.exec(cd);
  return m ? (m[2] !== undefined ? m[2] : m[1]).trim() : "";
}

exports.unrestrict = function (url, acct) {
  const m = LINK.exec(String(url).trim());
  if (!m) throw err.unsupported("not a 1fichier link");
  const link = "https://1fichier.com/?" + m[1].toLowerCase();
  const r = call("/download/get_token.cgi", { url: link }, acct);
  if (r.status !== 200 || !r.json || r.json.status === "KO" || !r.json.url) throw fail(r, "get_token");

  // the direct link tells the name and the size of the file
  let name = "", size = 0;
  const h = http.request("HEAD", r.json.url, null, { timeout: 20 });
  if (h.status >= 200 && h.status < 300) {
    name = fileName(h.headers["content-disposition"]);
    const n = Number(h.headers["content-length"]);
    if (Number.isFinite(n) && n > 0) size = n;
  } else if (h.status === 404 || h.status === 410) {
    throw err.notFound("direct link: HTTP " + h.status);
  }
  return { url: r.json.url, name: name, size: size };
};

// parisTime turns "2027-01-31 23:59:59", a time of Paris as the API writes
// it, into seconds since 1970: summer time from the last Sunday of March to
// the last Sunday of October, 01:00 UTC
function parisTime(s) {
  const m = /^(\d{4})-(\d{2})-(\d{2})[ T](\d{2}):(\d{2}):(\d{2})/.exec(String(s || ""));
  if (!m) return 0;
  const [y, mo, d, hh, mi, ss] = m.slice(1).map(Number);
  const local = Date.UTC(y, mo - 1, d, hh, mi, ss);
  const lastSunday = (month) => {
    const end = new Date(Date.UTC(y, month + 1, 0, 1));
    end.setUTCDate(end.getUTCDate() - end.getUTCDay());
    return end.getTime();
  };
  const utc = local - 3600 * 1000;
  const summer = utc >= lastSunday(2) && utc < lastSunday(9);
  return Math.floor((local - (summer ? 2 : 1) * 3600 * 1000) / 1000);
}

exports.account = function (acct) {
  const now = Date.now();
  const c = infos[acct.token];
  if (c && now - c.at < INFO_TTL) return c.info;
  const r = call("/user/info.cgi", {}, acct);
  if (r.status !== 200 || !r.json || r.json.status !== "OK") {
    const e = fail(r, "user/info");
    if (c && e.kind === "temporary") return c.info;
    throw e;
  }
  const d = r.json;
  const info = { quotas: [] };
  const end = parisTime(d.subscription_end);
  if (end) {
    info.expires = end;
    info.premium = end * 1000 > now;
  } else {
    info.premium = d.offer !== undefined && String(d.offer) !== "0";
  }
  info.plan = info.premium ? "premium" : "gratuit";
  infos[acct.token] = { at: now, info: info };
  return info;
};
