// wdd: the context menu sends links to wdd with the token of the user.
importScripts("common.js");

chrome.runtime.onInstalled.addListener((details) => {
  chrome.contextMenus.removeAll(() => {
    chrome.contextMenus.create({ id: "link", title: "Télécharger avec wdd", contexts: ["link"] });
    chrome.contextMenus.create({ id: "selection", title: "Télécharger les liens sélectionnés avec wdd", contexts: ["selection"] });
    chrome.contextMenus.create({ id: "page", title: "Télécharger cette page avec wdd", contexts: ["page"] });
  });
  // first install: the token is asked for at once
  if (details.reason === "install") chrome.runtime.openOptionsPage();
});

// the links of a text: http(s) and magnet, without the punctuation of the
// sentence after them
function linksOf(text) {
  const found = String(text || "").match(/(?:https?:\/\/|magnet:\?)[^\s"'<>]+/gi) || [];
  return [...new Set(found.map((u) => u.replace(/[.,;:!?)\]]+$/, "")))];
}

chrome.contextMenus.onClicked.addListener((info, tab) => {
  let urls = [];
  if (info.menuItemId === "link") urls = [info.linkUrl];
  else if (info.menuItemId === "selection") urls = linksOf(info.selectionText);
  else if (info.menuItemId === "page") urls = [(tab && tab.url) || info.pageUrl];
  send(urls.filter(Boolean));
});

chrome.action.onClicked.addListener(async () => {
  const { server } = await settings();
  chrome.tabs.create({ url: server + "/" });
});

function notify(title, message) {
  chrome.notifications.create({ type: "basic", iconUrl: "128.png", title, message: message || "" });
}

function badge(text, color) {
  chrome.action.setBadgeBackgroundColor({ color });
  chrome.action.setBadgeText({ text });
  setTimeout(() => chrome.action.setBadgeText({ text: "" }), 4000);
}

function shortName(u) {
  if (/^magnet:/i.test(u)) {
    const dn = /[?&]dn=([^&]+)/i.exec(u);
    try {
      return dn ? decodeURIComponent(dn[1].replace(/\+/g, " ")) : "lien magnet";
    } catch (e) {
      return "lien magnet";
    }
  }
  return u.length > 80 ? u.slice(0, 77) + "..." : u;
}

async function send(urls) {
  if (!urls.length) {
    notify("wdd", "Aucun lien dans la sélection.");
    return;
  }
  const { server, token } = await settings();
  if (!token) {
    notify("wdd", "Saisissez d'abord votre jeton.");
    chrome.runtime.openOptionsPage();
    return;
  }
  const r = await addJobs(server, token, urls);
  if (!r.ok) {
    badge("!", "#dc2626");
    notify("wdd : envoi refusé", r.error);
    if (r.status === 401) chrome.runtime.openOptionsPage();
    return;
  }
  const jobs = (r.data && r.data.jobs) || [];
  const invalid = (r.data && r.data.invalid) || [];
  if (!jobs.length) {
    badge("!", "#dc2626");
    notify("wdd : lien refusé", invalid.map(shortName).join("\n") || "Aucun lien accepté.");
    return;
  }
  badge(String(jobs.length), "#16a34a");
  const title = jobs.length === 1 ? "Envoyé à wdd" : jobs.length + " liens envoyés à wdd";
  let msg = jobs.length === 1 ? shortName(urls[0]) : "";
  if (invalid.length) msg += (msg ? "\n" : "") + invalid.length + " lien(s) refusé(s)";
  notify(title, msg);
}
