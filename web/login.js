"use strict";

(function () {
  const form = document.getElementById("login-form");
  const btn = document.getElementById("login-submit");
  const error = document.getElementById("login-error");
  // ?add=1: login of a second account, the current one is kept for the switch
  const add = new URLSearchParams(location.search).get("add") === "1";
  if (add) {
    document.getElementById("login-title").textContent = t("login.other_account");
    document.getElementById("login-back").hidden = false;
  }

  form.addEventListener("submit", async (e) => {
    e.preventDefault();
    btn.disabled = true;
    error.hidden = true;
    try {
      const r = await fetch("api/login", {
        method: "POST",
        headers: { "Content-Type": "application/json" },
        body: JSON.stringify({
          name: document.getElementById("login-name").value,
          password: document.getElementById("login-password").value,
          add: add,
        }),
      });
      if (r.ok) {
        // the page of the account starts with its theme
        try { localStorage.setItem("wdd-uid", String((await r.json()).id)); } catch (err) { /* it comes with the page */ }
        location.replace("./");
        return;
      }
      error.textContent = r.status === 401 ? t("login.bad_credentials") : t("login.server_error", { status: r.status });
    } catch (err) {
      error.textContent = t("login.unreachable");
    }
    error.hidden = false;
    btn.disabled = false;
    const pw = document.getElementById("login-password");
    pw.select();
    pw.focus();
  });
})();
