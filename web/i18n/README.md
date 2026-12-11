# Languages of the interface

One file per language, named by its code: `fr.json`, `en.json`, `de.json`,
`pt-br.json`... A new file is a new language: it shows in the language list
of the settings (General) as soon as wdd reads it, nothing else to declare.

## Adding a language

1. Copy `en.json` to `<code>.json` (an ISO 639 code, lower case, with a
   region if needed: `pt-br`).
2. Set its `_lang` entry: the name of the language in that language, and
   the locale used for dates and numbers.

   ```json
   "_lang": { "name": "Deutsch", "locale": "de-DE" },
   ```

3. Translate the texts, keep the keys. A key missing from your file shows
   the English text, then the French one: a partial file works.
4. Run the tests (`go test ./...`): they check that every key exists in
   French, that the `{placeholders}` match, and that the HTML texts only use
   the allowed tags.

## Writing the texts

- `{name}` is replaced by a value: keep every placeholder of the French
  text, in the place your grammar wants.
- A plural is an object, chosen by the rules of the language for `{n}`
  (`zero`, `one`, `two`, `few`, `many`, `other`; `other` is required):

  ```json
  "jobs.count": { "one": "{n} Download", "other": "{n} Downloads" }
  ```

- A few texts are HTML (they contain `<code>`, `<strong>`, `<a href>`...):
  keep their tags. Allowed: `code`, `b`, `strong`, `em`, `br`, `kbd`, `a`,
  `span`.
- The files are UTF-8: write the characters themselves (é, ß, 中).

## For the code

- The pages: `data-i18n="key"` fills an element with a text,
  `data-i18n-html="key"` with a HTML text, and
  `data-i18n-attr="title:key1;placeholder:key2"` sets attributes. The server
  translates the page before sending it.
- The scripts: `t("key")`, `t("key", { name })`, `t("key", { n })` (see
  `text.js`). The keys are always written out in full, never built from
  pieces: the tests find them so, and flag the keys no page uses.
- French (`fr.json`) is the reference: a new text goes there and in
  `en.json`.
- The fields of the debrid plugins carry their own translations: see
  `plugins/README.md`.
