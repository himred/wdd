"use strict";

// debrid accounts, their form, AI renaming, torrents, User-Agent

/* -- Debrid accounts ------------------------------------------------------ */

const acctFormDlg = $("#acct-form-dlg");
const acctTpl = $("#acct-tpl");
state.accounts = [];

async function loadAccounts() {
  try {
    state.accounts = await api("GET", "api/accounts");
  } catch (e) {
    return;
  }
  for (const a of state.accounts) {
    if (a.plugin_name) state.plugins[a.plugin] = a.plugin_name;
  }
  renderAccounts();
  renderUsers();
  // names may have arrived after the list
  state.jobs.forEach(renderJob);
}

let acctTimer = 0;
function loadAccountsSoon() {
  clearTimeout(acctTimer);
  acctTimer = setTimeout(loadAccounts, 400);
}

function renderAccounts() {
  const accts = state.accounts;

  // one pill in the top bar: the worst state of the accounts, the detail
  // in the state page
  // without accounts, the page still shows the destination and its log
  const pill = $("#state-pill");
  const dest = !!(state.me && state.me.destination_id);
  pill.hidden = accts.length === 0 && !dest;
  pill.className = "provider-pill icon-pill is-" + (accts.length ? worstLevel(accts) : "ok") + (pill.getAttribute("aria-current") ? " is-current" : "");
  pill.title = accts.length
    ? t("accounts.pill.title") + "\n" + accts.map((a) => t("accounts.pill.line", {
      name: acctName(a), state: acctState(a).short || (a.enabled ? t("accounts.in_service") : t("accounts.disabled")),
    })).join("\n")
    : t("accounts.pill.no_accounts");

  // list in the dialog
  const list = $("#acct-list");
  list.textContent = "";
  $("#acct-empty").hidden = accts.length > 0;
  updateAddAccount();
  accts.forEach((a, i) => {
    const st = acctState(a);
    const el = acctTpl.content.firstElementChild.cloneNode(true);
    el.classList.add("is-" + st.level);
    $(".dest-name", el).textContent = acctName(a);
    $(".dest-kind", el).textContent = a.label ? a.plugin_name || a.plugin : "";
    $(".badge-off", el).hidden = a.enabled;
    const stateEl = $(".acct-state", el);
    stateEl.textContent = a.enabled ? st.text : "";
    stateEl.classList.toggle("is-bad", st.expLevel === "bad");
    stateEl.classList.toggle("is-warn", st.expLevel === "warn");
    const quotasEl = $(".acct-quotas", el);
    const limit = a.max_jobs > 0 ? [t("accounts.max_jobs", { n: a.max_jobs })] : [];
    quotasEl.textContent = [...st.quotas, ...limit].join(SEP);
    quotasEl.classList.toggle("is-bad", st.quotaLevel === "bad");
    quotasEl.classList.toggle("is-warn", st.quotaLevel === "warn");
    if (st.tips.length) el.title = st.tips.join("\n");

    $(".acct-up", el).hidden = i === 0;
    $(".acct-down", el).hidden = i === accts.length - 1;
    $(".acct-up", el).addEventListener("click", () => moveAccount(i, -1));
    $(".acct-down", el).addEventListener("click", () => moveAccount(i, 1));
    const sw = $(".acct-enabled", el);
    sw.checked = a.enabled;
    sw.addEventListener("change", () => setAccountEnabled(a, sw.checked));
    const all = $(".acct-all", el);
    const missing = usersWithout(a);
    all.disabled = missing === 0;
    all.title = missing === 0 ? t("accounts.all.done") : t("accounts.all.give");
    all.addEventListener("click", () => giveToAll(a, all));
    $(".acct-edit", el).addEventListener("click", () => openAccountForm(a));
    $(".acct-delete", el).addEventListener("click", () => deleteAccount(a));
    list.append(el);
  });
}

// usersWithout counts the users (admins left out) who do not have an account
function usersWithout(a) {
  return (state.users || []).filter((u) => u.role !== "admin" && !(u.accounts || []).includes(a.id)).length;
}

async function giveToAll(a, btn) {
  btn.disabled = true;
  try {
    const res = await api("POST", `api/accounts/${a.id}/users`);
    const n = res.added;
    toast(n > 0 ? t("accounts.all.given", { name: acctName(a), n }) : t("accounts.all.already", { name: acctName(a) }), "ok");
    await loadUsers();
  } catch (e) {
    toast(e.message, "bad");
    btn.disabled = false;
  }
}

// the add button stays only while a loaded service has no account
async function updateAddAccount() {
  // the services are the admin's business
  if (!isAdmin()) return;
  if (!pluginList.length) {
    try { pluginList = await api("GET", "api/plugins"); } catch (e) { return; }
  }
  const taken = new Set(state.accounts.map((x) => x.plugin));
  const left = pluginList.some((p) => !p.error && !taken.has(p.id));
  const btn = $("#acct-add-btn");
  btn.disabled = !left;
  btn.title = left ? "" : t("accounts.all_configured");
}

/* -- Account form --------------------------------------------------------- */

let acctEditing = null; // account being edited, null when adding
let pluginList = [];

// fieldText: a text of a plugin field in the language of the page, English
// when the plugin does not have it
function fieldText(f, name) {
  const tr = (f.i18n || {})[I18N.lang] || (f.i18n || {})[I18N.lang.split("-")[0]] || {};
  return tr[name] || f[name] || "";
}

function fieldInput(f, a) {
  const wrap = document.createElement("div");
  const label = document.createElement("label");
  label.className = "field";
  const title = document.createElement("span");
  title.textContent = fieldText(f, "label");
  if (f.optional) {
    const em = document.createElement("em");
    em.textContent = " " + t("accounts.field.optional");
    title.append(em);
  }
  const input = document.createElement("input");
  input.type = f.secret ? "password" : "text";
  input.dataset.key = f.key;
  input.autocomplete = f.secret ? "new-password" : "off";
  input.spellcheck = false;
  const isSet = a && a.set.includes(f.key);
  input.placeholder = isSet ? t("accounts.field.unchanged") : fieldText(f, "placeholder");
  input.required = !f.optional && !isSet;
  label.append(title, input);
  wrap.append(label);
  if (f.help || f.url) {
    const help = document.createElement("p");
    help.className = "field-help";
    if (f.help) help.append(fieldText(f, "help") + " ");
    if (f.url) {
      const link = document.createElement("a");
      link.href = f.url;
      link.target = "_blank";
      link.rel = "noopener noreferrer";
      link.textContent = f.help ? t("accounts.field.open") : t("accounts.field.where");
      help.append(link);
    }
    wrap.append(help);
  }
  return wrap;
}

function renderFields() {
  const box = $("#acct-fields");
  box.textContent = "";
  const id = acctEditing ? acctEditing.plugin : $("#acct-plugin").value;
  const p = pluginList.find((x) => x.id === id);
  const site = $("#acct-site-line");
  site.hidden = !(p && p.site);
  if (p && p.site) {
    $("#acct-site").href = p.site;
    $("#acct-site").textContent = p.site.replace(/^https?:\/\//, "");
  }
  for (const f of (p && p.fields) || []) box.append(fieldInput(f, acctEditing));
  // only the services whose plugin knows how to clean
  $("#acct-cleanup-line").hidden = !(p && p.cleanup);
}

async function openAccountForm(a) {
  acctEditing = a || null;
  try {
    pluginList = await api("GET", "api/plugins");
  } catch (e) {
    toast(e.message, "bad");
    return;
  }
  // a service already configured is not offered again (enable it instead)
  const taken = new Set(state.accounts.map((x) => x.plugin));
  const offered = pluginList.filter((p) => !taken.has(p.id));
  if (!a && !offered.length) {
    toast(t("accounts.all_configured"), "bad");
    return;
  }
  const sel = $("#acct-plugin");
  sel.textContent = "";
  for (const p of offered) {
    const o = document.createElement("option");
    o.value = p.id;
    o.textContent = p.error ? t("accounts.plugin.load_error", { name: p.name || p.id }) : p.name || p.id;
    o.disabled = !!p.error;
    sel.append(o);
  }
  $("#acct-plugin-field").hidden = !!a;
  $("#acct-form-title").textContent = a ? t("accounts.form.edit_title", { name: acctName(a) }) : t("accounts.form.add_title");
  $("#acct-submit").textContent = a ? t("common.save") : t("common.add");
  $("#acct-submit").disabled = false;
  $("#acct-label").value = a ? a.label : "";
  $("#acct-enabled-input").checked = a ? a.enabled : true;
  $("#acct-cleanup-input").checked = a ? !!a.cleanup : false;
  const mj = $("#acct-max-jobs");
  mj.textContent = "";
  mj.append(new Option(t("common.unlimited"), "0"));
  for (let n = 1; n <= 20; n++) mj.append(new Option(String(n), String(n)));
  const cur = a ? a.max_jobs || 0 : 0;
  if (cur > 20) mj.append(new Option(String(cur), String(cur)));
  mj.value = String(cur);
  $("#acct-error").hidden = true;
  if (!a) {
    const first = offered.find((p) => !p.error);
    if (first) sel.value = first.id;
  }
  renderFields();
  acctFormDlg.showModal();
  const firstInput = a ? $("#acct-label") : $("#acct-fields input") || $("#acct-label");
  firstInput.focus();
}

async function submitAccount() {
  const creds = {};
  for (const input of $$("#acct-fields input")) creds[input.dataset.key] = input.value;
  const body = {
    label: $("#acct-label").value,
    enabled: $("#acct-enabled-input").checked,
    cleanup: !$("#acct-cleanup-line").hidden && $("#acct-cleanup-input").checked,
    max_jobs: Number($("#acct-max-jobs").value),
    credentials: creds,
  };
  const btn = $("#acct-submit");
  const label = btn.textContent;
  btn.disabled = true;
  btn.textContent = t("accounts.form.checking");
  $("#acct-error").hidden = true;
  try {
    let res;
    if (acctEditing) {
      res = await api("PATCH", `api/accounts/${acctEditing.id}`, body);
    } else {
      body.plugin = $("#acct-plugin").value;
      res = await api("POST", "api/accounts", body);
    }
    acctFormDlg.close();
    toast(acctEditing ? t("accounts.saved", { name: acctName(res) }) : t("accounts.added", { name: acctName(res) }), "ok");
    if (res.error) toast(t("accounts.name_error", { name: acctName(res), error: res.error.message || res.error.kind }), "bad");
    loadAccounts();
  } catch (e) {
    const err = $("#acct-error");
    err.textContent = e.kind === "auth" ? t("accounts.form.auth_refused", { error: e.message }) : e.message;
    err.hidden = false;
  } finally {
    btn.disabled = false;
    btn.textContent = label;
  }
}

$("#acct-plugin").addEventListener("change", renderFields);
$("#acct-form").addEventListener("submit", (e) => { e.preventDefault(); submitAccount(); });
$("#acct-add-btn").addEventListener("click", () => openAccountForm(null));

/* -- AI renaming ---------------------------------------------------------- */

const RENAME_MISSING = {
  url: t("accounts.rename.missing_url"),
  model: t("accounts.rename.missing_model"),
  key: t("accounts.rename.missing_key"),
  prompt: t("accounts.rename.missing_prompt"),
};
let renameDefault = "";
let renameKeySet = false;

function renameInput() {
  return {
    enabled: $("#rename-enabled").checked,
    url: $("#rename-url").value,
    model: $("#rename-model").value,
    prompt: $("#rename-prompt").value,
    key: $("#rename-key").value,
  };
}

function renderRenameStatus() {
  const v = renameInput();
  let missing = "";
  if (!v.url.trim()) missing = "url";
  else if (!v.model.trim()) missing = "model";
  else if (!v.key.trim() && !renameKeySet) missing = "key";
  else if (!v.prompt.trim()) missing = "prompt";
  const st = $("#rename-status");
  st.classList.toggle("is-warn", v.enabled && !!missing);
  if (!v.enabled) st.textContent = t("accounts.rename.off");
  else if (missing) st.textContent = t("accounts.rename.incomplete", { missing: RENAME_MISSING[missing] });
  else st.textContent = t("accounts.rename.on");
}

function fillRename(c) {
  $("#rename-enabled").checked = c.enabled;
  $("#rename-url").value = c.url || "";
  $("#rename-model").value = c.model || "";
  $("#rename-prompt").value = c.prompt || "";
  $("#rename-key").value = "";
  $("#rename-key").placeholder = c.key_set ? t("accounts.rename.key_set") : "";
  renameKeySet = c.key_set;
  renameDefault = c.default_prompt;
  $("#rename-error").hidden = true;
  renderRenameStatus();
}

async function loadRename() {
  try {
    fillRename(await api("GET", "api/rename"));
  } catch (e) {
    toast(t("accounts.setting_unavailable", { error: e.message }), "bad");
  }
}

async function testRename() {
  const sample = $("#rename-sample");
  const name = sample.value.trim() || sample.placeholder;
  const out = $("#rename-result");
  const btn = $("#rename-test");
  btn.disabled = true;
  out.hidden = false;
  out.className = "field-help rename-result";
  out.textContent = t("accounts.rename.asking");
  try {
    const r = await api("POST", "api/rename/test", { ...renameInput(), name });
    if (r.error) {
      out.classList.add("is-bad");
      out.textContent = r.answer ? t("accounts.rename.kept_answer", { error: r.error, answer: r.answer }) : t("accounts.rename.kept", { error: r.error });
    } else {
      out.classList.add("is-ok");
      out.textContent = r.name + "   (" + r.ms + " ms)";
    }
  } catch (e) {
    out.classList.add("is-bad");
    out.textContent = e.message;
  } finally {
    btn.disabled = false;
  }
}

$("#rename-form").addEventListener("input", renderRenameStatus);
$("#rename-default").addEventListener("click", () => {
  $("#rename-prompt").value = renameDefault;
  renderRenameStatus();
});
$("#rename-test").addEventListener("click", testRename);
$("#rename-sample").addEventListener("keydown", (e) => {
  if (e.key === "Enter") {
    e.preventDefault();
    testRename();
  }
});
$("#rename-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#rename-save");
  btn.disabled = true;
  try {
    fillRename(await api("PUT", "api/rename", renameInput()));
    toast(t("accounts.rename.saved"), "ok");
  } catch (err) {
    $("#rename-error").textContent = err.message;
    $("#rename-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
});

/* -- Torrents settings ---------------------------------------------------- */

let torDefault = [];

function renderTorStatus() {
  $("#tor-status").textContent = $("#tor-enabled").checked
    ? t("accounts.tor.on")
    : t("accounts.tor.off");
}

function fillTorrents(c) {
  $("#tor-enabled").checked = c.enabled;
  $("#tor-exts").value = (c.extensions || []).join(" ");
  $("#tor-delete").checked = c.delete_done;
  torDefault = c.default_extensions || [];
  $("#tor-error").hidden = true;
  renderTorStatus();
}

async function loadTorrents() {
  try {
    fillTorrents(await api("GET", "api/torrents"));
  } catch (e) {
    toast(t("accounts.setting_unavailable", { error: e.message }), "bad");
  }
}

$("#tor-enabled").addEventListener("change", renderTorStatus);
$("#tor-default").addEventListener("click", () => { $("#tor-exts").value = torDefault.join(" "); });
$("#tor-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#tor-save");
  btn.disabled = true;
  try {
    fillTorrents(await api("PUT", "api/torrents", {
      enabled: $("#tor-enabled").checked,
      extensions: $("#tor-exts").value,
      delete_done: $("#tor-delete").checked,
    }));
    toast(t("accounts.tor.saved"), "ok");
  } catch (err) {
    $("#tor-error").textContent = err.message;
    $("#tor-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
});

/* -- User-Agent of the requests to the debrid services ------------------- */

function fillUserAgent(v) {
  $("#ua-value").value = v.user_agent;
  $("#ua-value").placeholder = v.default;
  $("#ua-error").hidden = true;
}

async function loadUserAgent() {
  try {
    fillUserAgent(await api("GET", "api/useragent"));
  } catch (e) {
    toast(t("accounts.setting_unavailable", { error: e.message }), "bad");
  }
}

$("#ua-form").addEventListener("submit", async (e) => {
  e.preventDefault();
  const btn = $("#ua-save");
  btn.disabled = true;
  try {
    const v = await api("PUT", "api/useragent", { user_agent: $("#ua-value").value });
    fillUserAgent(v);
    toast(t("accounts.ua.saved", { ua: v.user_agent || v.default }), "ok");
  } catch (err) {
    $("#ua-error").textContent = err.status === 400
      ? t("accounts.ua.invalid")
      : err.message;
    $("#ua-error").hidden = false;
  } finally {
    btn.disabled = false;
  }
});
