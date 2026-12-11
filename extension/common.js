// Settings of the extension, shared by the worker and the options page.

// default server: wdd writes its own address here when it serves the extension
const DEFAULT_SERVER = "";

// server is the address of wdd without a trailing slash.
function cleanServer(s) {
  return String(s || "").trim().replace(/\/+$/, "") || DEFAULT_SERVER;
}

async function settings() {
  const s = await chrome.storage.local.get({ server: DEFAULT_SERVER, token: "" });
  return { server: cleanServer(s.server), token: s.token || "" };
}

// addJobs sends links to wdd. It answers {ok, status, data, error}.
async function addJobs(server, token, urls) {
  let r;
  try {
    r = await fetch(server + "/api/jobs", {
      method: "POST",
      headers: { Authorization: "Bearer " + token, "Content-Type": "application/json" },
      body: JSON.stringify({ urls }),
    });
  } catch (e) {
    return { ok: false, status: 0, error: "wdd injoignable (" + server + ")" };
  }
  let data = null;
  try {
    data = await r.json();
  } catch (e) {
    // an HTML page: a proxy in front of wdd
  }
  if (r.ok) return { ok: true, status: r.status, data };
  let error = (data && data.error) || "HTTP " + r.status;
  if (r.status === 401) error = "Jeton refusé";
  else if (r.status === 403 && !data) error = "Accès à " + server + " refusé depuis cette adresse";
  return { ok: false, status: r.status, data, error };
}
