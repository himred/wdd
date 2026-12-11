// World-Debrid (https://world-debrid.com), API v1, the one of its
// JDownloader plugin. An access token (one hour) is obtained from the link
// token of the account, with the client key of the application.
// Account: { link_token, client }.

exports.name = "World-Debrid";
exports.site = "https://world-debrid.com";
exports.fields = [
  {
    key: "link_token",
    label: "Link token",
    secret: true,
    help: "Token that links your World-Debrid account to an application.",
    i18n: { fr: { label: "Jeton de liaison", help: "Jeton qui relie votre compte World-Debrid \u00e0 une application." } },
  },
  {
    key: "client",
    label: "Client key of the application",
    secret: true,
    help: "Key of the client application (the one of the JDownloader plugin).",
    i18n: { fr: { label: "Cl\u00e9 client de l'application", help: "Cl\u00e9 de l'application cliente (celle du plugin JDownloader)." } },
  },
];

const API = "https://world-debrid.com/api/v1";

// The API expects the requests of the JDownloader plugin.
const HEADERS = {
  "User-Agent": "JDownloader:53530",
  "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
  "Accept-Language": "de,en-gb;q=0.7,en;q=0.3",
  "Cache-Control": "no-cache",
};

// access tokens by account, kept until one minute before they expire
const tokens = {};

function message(r) {
  if (r.json) return r.json.error || r.json.message || "HTTP " + r.status;
  // an HTML page instead of JSON: Cloudflare challenge or error page
  return "HTTP " + r.status + (/<html/i.test(r.body || "") ? " (HTML page)" : "");
}

function fail(r, what) {
  const text = message(r);
  const msg = what + ": " + text;
  const t = String(text).toLowerCase();
  if (r.status === 0) return err.temporary(msg);
  // no JSON: an error page (server down, anti-bot page on a 403)
  if (!r.json && (r.status >= 500 || r.status === 403 || r.status === 429)) return err.temporary(msg);
  // a 429 is a rate limit only when it says so: it also comes with
  // "Hoster temporarily unavailable", its answer for a host it does not handle
  if (r.status === 429 && /too many|rate.?limit|slow down|retry/.test(t)) return err.temporary(msg);
  if (r.status === 401 || r.status === 403) return err.auth(msg);
  // other answers of the API, even on a 429 or a 5xx, say why
  if (/not.?found|offline|deleted|removed|does not exist|no longer/.test(t)) return err.notFound(msg);
  if (/not supported|unsupported|invalid host|host not|hoster not/.test(t)) return err.unsupported(msg);
  if (/quota|limit|exceeded|traffic/.test(t)) return err.quota(msg);
  if (/maintenance|temporarily|unavailable|down/.test(t)) return err.hostDown(msg);
  if (/token|unauthori[sz]ed|forbidden|banned|expired account/.test(t)) return err.auth(msg);
  if (r.status >= 500 || r.status === 429) return err.temporary(msg);
  return err.unknown(msg);
}

function accessToken(acct, force) {
  if (!acct.link_token || !acct.client) throw err.auth("link token or client key missing");
  const key = acct.client + "|" + acct.link_token;
  const now = Date.now();
  const c = tokens[key];
  if (!force && c && c.exp > now + 60000) return c.tok;
  const r = http.post(API + "/auth/token", { link_token: acct.link_token },
    { json: true, token: acct.client, headers: HEADERS, timeout: 20 });
  const d = r.json && r.json.data;
  if (r.status !== 200 || !d || !d.access_token) throw fail(r, "auth/token");
  tokens[key] = { tok: d.access_token, exp: now + (d.expires_in || 3600) * 1000 };
  return d.access_token;
}

// call sends a request with the access token; a refused token is renewed once.
function call(method, path, body, acct, timeout) {
  let r;
  for (let attempt = 0; attempt < 2; attempt++) {
    const tok = accessToken(acct, attempt > 0);
    r = http.request(method, API + path, body, { json: true, token: tok, headers: HEADERS, timeout: timeout });
    if (r.status !== 401) break;
  }
  return r;
}

exports.unrestrict = function (url, acct) {
  const r = call("POST", "/links/resolve", { link: url }, acct, 60);
  const d = r.json && r.json.data;
  if (r.status !== 200 || !r.json.success || !d || !d.url) throw fail(r, "links/resolve");
  // the size is not always given: 0 = unknown, read from the download.
  // The file is fetched under the same User-Agent as the API calls.
  return {
    url: d.url,
    name: d.filename,
    size: typeof d.size === "number" ? d.size : 0,
    headers: { "User-Agent": HEADERS["User-Agent"] },
  };
};

exports.account = function (acct) {
  const r = call("GET", "/account", null, acct, 20);
  const d = r.json && r.json.data;
  if (r.status !== 200 || !r.json.success || !d) throw fail(r, "account");
  const info = { plan: d.plan || undefined, quotas: [] };
  if (d.premium_until) {
    info.expires = d.premium_until;
    info.premium = new Date(d.premium_until).getTime() > Date.now();
  }
  const q = d.quota;
  if (q) {
    // two limits on all the hosts together
    if (q.daily_gb_limit > 0) info.quotas.push({ label: "Global", used: q.daily_gb_used, limit: q.daily_gb_limit, unit: "GB", period: "day" });
    if (q.monthly_gb_limit > 0) info.quotas.push({ label: "Global", used: q.monthly_gb_used, limit: q.monthly_gb_limit, unit: "GB", period: "month" });
  }
  return info;
};
