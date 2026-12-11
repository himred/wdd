// Options: the address of wdd and the token of the user.

const $ = (id) => document.getElementById(id);

function status(text, kind) {
  const el = $("status");
  el.textContent = text;
  el.className = kind || "";
}

// access to a server other than the default one is asked for when it is
// saved (a click is needed for the question)
// (no await before the request: the click would be forgotten). Already
// granted, it answers at once.
function allow(server) {
  return chrome.permissions.request({ origins: [new URL(server).origin + "/*"] });
}

function read() {
  let server;
  try {
    server = cleanServer($("server").value);
    const u = new URL(server);
    if (u.protocol !== "https:" && u.protocol !== "http:") throw new Error();
  } catch (e) {
    status("Adresse invalide", "bad");
    return null;
  }
  return { server, token: $("token").value.trim() };
}

async function save() {
  const s = read();
  if (!s) return null;
  if (!(await allow(s.server))) {
    status("Accès à " + s.server + " non autorisé", "bad");
    return null;
  }
  await chrome.storage.local.set(s);
  return s;
}

$("form").addEventListener("submit", async (e) => {
  e.preventDefault();
  if (await save()) status("Enregistré", "ok");
});

// the test sends no link: an empty list is refused after the token is
// checked
$("test").addEventListener("click", async () => {
  const s = await save();
  if (!s) return;
  if (!s.token) {
    status("Jeton manquant", "bad");
    return;
  }
  $("test").disabled = true;
  status("Test...");
  const r = await addJobs(s.server, s.token, []);
  $("test").disabled = false;
  if (r.status === 400) status("Jeton accepté", "ok");
  else status(r.ok ? "Réponse inattendue" : r.error, "bad");
});

(async () => {
  const s = await settings();
  $("server").value = s.server;
  $("token").value = s.token;
  if (!s.token) $("token").focus();
})();
