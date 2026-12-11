# Debrid plugins

One JavaScript file per debrid service, dropped in this directory. Files are
reloaded on change, without restarting wdd. Plugins are trusted code installed
by the administrator.

## Contract

```js
exports.name = "Display name";
exports.site = "https://example.com";   // optional: home page of the service

// optional: credentials asked for when adding an account
// (default: one secret field "token")
exports.fields = [
  { key: "token", label: "API token", secret: true,
    url: "https://example.com/apitoken", help: "Where to find it" },
];

// optional: does this service handle the link? (default: yes)
exports.supports = function (url) { return true; };

// required: return the direct link
exports.unrestrict = function (url, account) {
  return { url: "https://...", name: "file.bin", size: 1234, headers: {} };
};

// optional: account state
exports.account = function (account) {
  return {
    premium: true,
    plan: "premium",
    expires: "2027-01-01T00:00:00Z",   // ISO 8601 string or Unix seconds
    // period: "day", "week" or "month" when known; reset: when the quota
    // starts again from zero (ISO 8601 or Unix seconds), when known
    quotas: [{ label: "host", used: 1.5, limit: 10, unit: "GB", period: "day", reset: 1767225600 }],
  };
};

// optional: torrents (torrentAdd and torrentInfo go together; torrentSelect
// when the service lets choose the files)
exports.torrentAdd = function (magnet, account) { return "id"; };
exports.torrentInfo = function (id, account) {
  return {
    status: "downloading",   // metadata, select, queued, downloading, done, error
    message: "",             // why, for an error
    name: "Torrent name", size: 1234, progress: 42, speed: 1000, seeders: 5,
    files: [{ id: 1, path: "/dir/file.mkv", size: 1234, selected: false }],
    links: [{ url: "https://...", name: "file.mkv", path: "/dir/file.mkv", size: 1234 }],  // when done
  };
};
exports.torrentSelect = function (id, fileIds, account) {};
exports.torrentDelete = function (id, account) {};

// optional: remove what the service keeps (history of the links, finished
// torrents), the torrents of keep.torrents (ids) aside; returns how many went
exports.cleanup = function (account, keep) { return 0; };
```

A torrent (magnet link, or a .torrent file turned into one) goes to the first
account whose plugin has `torrentAdd`. wdd looks at it with `torrentInfo`
every few seconds; at `select` it chooses the files (videos, archives, books
of 1 MiB at least, subtitles, no samples; otherwise the biggest file) and
calls `torrentSelect`. A service that downloads every file has no
`torrentSelect` and never answers `select`: the same choice is made among
`links` at `done` (by `path`, or `name`, and `size`). At `done`, each chosen
link becomes a job of its own, unrestricted by `unrestrict` with the same
account. `torrentDelete` removes
a torrent that failed or was canceled.

When the admin ticks the cleanup of an account, wdd calls `cleanup` after a
download done with it, once no job is using the account (a link being
transferred must not leave the history). A call is cut after 5 minutes:
bound the work of one call, the rest goes the next time.

`account` holds the credentials configured for this plugin, one entry per
field (for instance `{ token: "..." }`). A field has a `key` (lower case,
digits, `_`), a `label`, and optionally `help`, `url`, `placeholder`,
`secret` (hidden input, never sent back to the browser) and `optional`.
`label`, `help` and `placeholder` are in English; `i18n` gives them in other
languages, by language code:
`i18n: { fr: { label: "Cl\u00e9 d'API", help: "..." } }`. A language without
its texts shows the English ones.
When an account is added or its credentials change, wdd calls `account()`
to check them: `err.auth` refuses them.

## Runtime

- `http.get(url, opts)`, `http.post(url, body, opts)`,
  `http.request(method, url, body, opts)`: synchronous, return
  `{ status, headers, body, json }` (`json` is `null` when the body is not JSON;
  header names are lower case). `body` is an object, sent as a form (an
  array repeats the field), or as JSON with `opts.json`, or a string. `opts`: `token` (Bearer), `headers`, `query`,
  `timeout` (seconds), `json`. A network failure throws `err.temporary`.
- `err.auth`, `err.quota`, `err.hostDown`, `err.notFound`, `err.unsupported`,
  `err.temporary`, `err.unknown`: typed errors, thrown with a message. wdd
  decides what to do: retry, switch to the next service, or give up. Any other
  exception is reported as a plugin bug.
- `log(...)`: write to the wdd log.
- `sleep(seconds)`: wait, 10 seconds at most. The plugin serves no other
  call meanwhile: for a short wait only (a link being prepared), otherwise
  throw `err.temporary` and wdd tries again later.

A call is interrupted after 60 seconds. Globals persist between calls (caches).
