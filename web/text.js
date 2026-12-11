"use strict";

/* The texts of the interface, in the language of the page. The server
   loads the dictionary before this file (window.WDD_I18N, from
   i18n/<code>.js) and translates the page itself; the scripts take their
   texts here:

     t("key")                  a text
     t("key", { name: "x" })   {name} replaced in the text
     t("key", { n: 3 })        the plural form for 3, and {n} replaced

   The keys are always written out in full, never built: the tests find
   them in the scripts this way. */

const I18N = window.WDD_I18N || { lang: "fr", locale: "fr-FR", langs: [], dict: {} };

// the locale of the browser when it speaks the language of the page (en-GB
// for an English page in a British browser), else the one of the language
const LOCALE = (navigator.languages || []).find((l) => l.split("-")[0].toLowerCase() === I18N.lang.split("-")[0]) || I18N.locale;

const pluralRules = new Intl.PluralRules(LOCALE);
const missingTexts = new Set();
const countFormat = new Intl.NumberFormat(LOCALE, { maximumFractionDigits: 1 });

function t(key, vars) {
  let v = I18N.dict[key];
  if (v === undefined) {
    if (!missingTexts.has(key)) {
      missingTexts.add(key);
      console.warn("missing text: " + key);
    }
    return key;
  }
  if (typeof v === "object") v = v[pluralRules.select(Number(vars && vars.n))] ?? v.other;
  if (!vars) return v;
  // the count in the way of the language (1 234, 1,234)
  return v.replace(/\{(\w+)\}/g, (m, k) => (!(k in vars) ? m : k === "n" && typeof vars.n === "number" ? countFormat.format(vars.n) : String(vars[k])));
}
