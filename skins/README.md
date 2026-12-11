# Skins

One CSS file per theme, `<id>.css` (lower case letters, digits, `-`),
dropped in this directory (`-skins` or `WDD_SKINS`, default `./skins`).
The list is read at each page load: adding, changing or removing a skin
needs no restart. Auto, Clair and Sombre are the base of the interface, in
`web/app.css`; the skins come on top of them.

## Header

The file starts with a comment that names the skin:

```css
/* wdd skin
name: Nuit
scheme: dark
preview-bar: #0a1430
preview-page: radial-gradient(ellipse at 50% 0, #0d1a3d, #03050f)
preview-card: #111a33
preview-accent: #4fc3f7
*/
```

- `name`: shown in the theme choice (default: the id).
- `scheme`: `light` or `dark`; the base rules of that scheme apply under
  the skin (stats colors, form controls).
- `preview-*`: colors or gradients of the miniature in the theme choice
  (top bar, page, cards, accent).

A file without this header is not a skin.

## Rules

Every rule starts with `:root[data-skin]`, set while a skin is active: it
then wins over the base rules. The skin mostly redefines the tokens of
`web/app.css` (public skin API, version 1: `--surface`, `--text`, `--accent`,
`--progress-down`...), and may restyle any element of the pages.
`--page-bg` is the background of the page when it is more than
`--surface` (a gradient, `fixed`): the bars that stay on screen over the
page wear it too.
