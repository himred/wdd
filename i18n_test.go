package main

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestTranslatePage(t *testing.T) {
	dict := map[string]json.RawMessage{
		"a":    json.RawMessage(`"Tom & Jerry"`),
		"h":    json.RawMessage(`"see <code>x</code>"`),
		"tip":  json.RawMessage(`"A \"tip\""`),
		"many": json.RawMessage(`{"one": "{n} file", "other": "{n} files"}`),
	}
	src := `<!DOCTYPE html><html lang="fr"><head><script data-i18n-dict></script></head><body>` +
		`<svg viewBox="0 0 24 24"><use href="#i"/></svg>` +
		`<p data-i18n="a">old <b>bold</b> text</p>` +
		`<div data-i18n-html="h"></div>` +
		`<button title="Vieux" data-i18n-attr="title:tip;aria-label:a"><span data-i18n="many"></span></button>` +
		`<input data-i18n-attr="placeholder:missing">` +
		`<p data-i18n="a"><br></p><i>kept</i></body></html>`
	got := string(translatePage([]byte(src), "en", dict, "i18n/en.js?v=1"))
	for _, want := range []string{
		`<html lang="en">`,
		`<script src="i18n/en.js?v=1"></script>`,
		`<svg viewBox="0 0 24 24"><use href="#i"/></svg>`,
		`<p data-i18n="a">Tom &amp; Jerry</p>`,
		`<div data-i18n-html="h">see <code>x</code></div>`,
		`title="A &#34;tip&#34;"`,
		`aria-label="Tom &amp; Jerry"`,
		`<span data-i18n="many">{n} files</span>`,
		`placeholder="missing"`,
		`<p data-i18n="a">Tom &amp; Jerry</p><i>kept</i>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in\n%s", want, got)
		}
	}
	if strings.Contains(got, "Vieux") || strings.Contains(got, "old <b>") {
		t.Errorf("old text kept:\n%s", got)
	}
}

func TestPageLanguage(t *testing.T) {
	web := t.TempDir()
	os.MkdirAll(filepath.Join(web, "i18n"), 0o755)
	os.WriteFile(filepath.Join(web, "i18n", "fr.json"), []byte(`{"_lang": {"name": "Fran\u00e7ais", "locale": "fr-FR"}, "t": "Connexion", "only": "fr seul"}`), 0o644)
	os.WriteFile(filepath.Join(web, "i18n", "en.json"), []byte(`{"_lang": {"name": "English", "locale": "en-US"}, "t": "Login"}`), 0o644)
	os.WriteFile(filepath.Join(web, "i18n", "de.json"), []byte(`{"_lang": {"name": "Deutsch", "locale": "de-DE"}}`), 0o644)
	os.WriteFile(filepath.Join(web, "login.html"), []byte(`<html lang="fr"><head><script data-i18n-dict></script></head><h1 data-i18n="t"></h1><p data-i18n="only"></p></html>`), 0o644)
	a := &app{i18n: newI18n(web)}
	srv := httptest.NewServer(a.pages(staticHandler(web)))
	defer srv.Close()
	get := func(path, accept, cookie string) (string, *http.Response) {
		req, _ := http.NewRequest("GET", srv.URL+path, nil)
		req.Header.Set("Accept-Language", accept)
		if cookie != "" {
			req.AddCookie(&http.Cookie{Name: langCookie, Value: cookie})
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var sb strings.Builder
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			sb.Write(buf[:n])
			if err != nil {
				break
			}
		}
		return sb.String(), resp
	}
	cases := []struct{ accept, cookie, want, lang string }{
		{"fr-FR,fr;q=0.9", "", "Connexion", "fr"},
		{"en-GB,en;q=0.8", "", "Login", "en"},
		{"ja", "", "Login", "en"},
		{"", "", "Login", "en"},
		{"fr", "en", "Login", "en"},
		// German has no text yet: English, then French
		{"de", "", "Login", "de"},
	}
	for _, c := range cases {
		b, _ := get("/login.html", c.accept, c.cookie)
		if !strings.Contains(b, ">"+c.want+"<") || !strings.Contains(b, `lang="`+c.lang+`"`) || !strings.Contains(b, `src="i18n/`+c.lang+`.js?v=`) {
			t.Errorf("%q %q: %s", c.accept, c.cookie, b)
		}
		if c.lang == "de" && !strings.Contains(b, ">fr seul<") {
			t.Errorf("no French fallback: %s", b)
		}
	}
	b, resp := get("/i18n/en.js", "", "")
	if !strings.HasPrefix(b, "window.WDD_I18N = ") || !strings.Contains(b, `"Fran\u00e7ais"`) || resp.Header.Get("Cache-Control") != "no-cache" {
		t.Errorf("script %q %v", b, resp.Header)
	}
	_, hash := a.i18n.script("en")
	if _, resp := get("/i18n/en.js?v="+hash, "", ""); !strings.Contains(resp.Header.Get("Cache-Control"), "immutable") {
		t.Errorf("versioned script not kept: %v", resp.Header)
	}
	if _, resp := get("/i18n/xx.js", "", ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown language: %d", resp.StatusCode)
	}
}

// The language files of the interface, and their use by the pages.
func TestLanguageFiles(t *testing.T) {
	files, _ := filepath.Glob("web/i18n/*.json")
	dicts := map[string]map[string]json.RawMessage{}
	for _, f := range files {
		code := strings.TrimSuffix(filepath.Base(f), ".json")
		lf, err := readLang(f, code)
		if err != nil {
			t.Fatal(err)
		}
		dicts[code] = lf.dict
	}
	fr, en := dicts[refLang], dicts[baseLang]
	if len(fr) == 0 || len(en) == 0 {
		t.Fatal("fr.json and en.json are needed")
	}
	holes := regexp.MustCompile(`\{(\w+)\}`)
	tag := regexp.MustCompile(`<\s*/?\s*([a-zA-Z0-9]+)`)
	allowed := map[string]bool{"code": true, "b": true, "strong": true, "em": true, "br": true, "kbd": true, "a": true, "span": true}
	forms := func(raw json.RawMessage) ([]string, bool) {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return []string{s}, true
		}
		var m map[string]string
		if json.Unmarshal(raw, &m) == nil && m["other"] != "" {
			return slices.Collect(maps.Values(m)), true
		}
		return nil, false
	}
	vars := func(texts []string) string {
		set := map[string]bool{}
		for _, s := range texts {
			for _, m := range holes.FindAllStringSubmatch(s, -1) {
				set[m[1]] = true
			}
		}
		return strings.Join(slices.Sorted(maps.Keys(set)), ",")
	}
	for code, d := range dicts {
		for k, raw := range d {
			texts, ok := forms(raw)
			if !ok {
				t.Errorf("%s.json %s: a text or a plural object with \"other\"", code, k)
				continue
			}
			ref, ok := fr[k]
			if !ok {
				t.Errorf("%s.json %s: not a key of fr.json", code, k)
				continue
			}
			rt, _ := forms(ref)
			if vars(texts) != vars(rt) {
				t.Errorf("%s.json %s: placeholders {%s}, fr.json has {%s}", code, k, vars(texts), vars(rt))
			}
			for _, s := range texts {
				for _, m := range tag.FindAllStringSubmatch(s, -1) {
					if !allowed[strings.ToLower(m[1])] {
						t.Errorf("%s.json %s: tag <%s> not allowed", code, k, m[1])
					}
				}
			}
		}
	}
	for k := range fr {
		if _, ok := en[k]; !ok {
			t.Errorf("en.json: %s missing", k)
		}
	}

	// the keys the pages use, written out in full
	used := map[string]bool{}
	call := regexp.MustCompile(`(?:^|[^\w.$])t\(\s*"([^"]+)"`)
	anyCall := regexp.MustCompile(`(?:^|[^\w.$])t\(\s*([^\s"])`)
	shadow := regexp.MustCompile(`(?:const|let|var)\s+t\b|\(\s*t\s*[,)]|\bt\s*=>|,\s*t\s*\)`)
	french := regexp.MustCompile(`\\u00[c-fC-F][0-9a-fA-F]|\\u015[23]`)
	scripts, _ := filepath.Glob("web/*.js")
	for _, f := range scripts {
		b, _ := os.ReadFile(f)
		if filepath.Base(f) == "text.js" {
			continue
		}
		for _, m := range call.FindAllSubmatch(b, -1) {
			used[string(m[1])] = true
		}
		if m := anyCall.Find(b); m != nil {
			t.Errorf("%s: t(%s...: the key must be a literal string", f, m)
		}
		if m := shadow.Find(b); m != nil {
			t.Errorf("%s: %q hides t()", f, m)
		}
		if m := french.Find(b); m != nil {
			t.Errorf("%s: %s: a French text left in the script", f, m)
		}
	}
	attr := regexp.MustCompile(`data-i18n(?:-html)?="([^"]+)"`)
	attrs := regexp.MustCompile(`data-i18n-attr="([^"]+)"`)
	entity := regexp.MustCompile(`&#x?[cCeE][0-9a-fA-F];|&[a-zA-Z]+(?:acute|grave|circ|uml|cedil);`)
	for _, f := range []string{"web/index.html", "web/login.html"} {
		b, _ := os.ReadFile(f)
		for _, m := range attr.FindAllSubmatch(b, -1) {
			used[string(m[1])] = true
		}
		for _, m := range attrs.FindAllSubmatch(b, -1) {
			for _, pair := range strings.Split(string(m[1]), ";") {
				if _, k, ok := strings.Cut(pair, ":"); ok {
					used[strings.TrimSpace(k)] = true
				}
			}
		}
		if m := entity.Find(b); m != nil {
			t.Errorf("%s: %s: a French text left in the page", f, m)
		}
	}
	for k := range used {
		if _, ok := fr[k]; !ok {
			t.Errorf("key %s used, missing in fr.json", k)
		}
	}
	for k := range fr {
		if !used[k] {
			t.Errorf("key %s of fr.json used nowhere", k)
		}
	}
}
