package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	nethtml "golang.org/x/net/html"
	"golang.org/x/text/language"
)

// The languages of the interface: one JSON file per language in web/i18n
// (fr.json, en.json...), named by its code. A file maps keys to texts:
//
//	{"_lang": {"name": "English", "locale": "en-US"},
//	 "common.cancel": "Cancel",
//	 "jobs.count": {"one": "{n} download", "other": "{n} downloads"}}
//
// The server translates the pages: an element with data-i18n="key" gets the
// text, data-i18n-html="key" the text as HTML, and
// data-i18n-attr="title:key;placeholder:key2" attributes. The scripts get
// the dictionary from i18n/<code>.js. A key missing in a language takes the
// English text, then the French one: French is the reference.

const (
	refLang  = "fr"
	baseLang = "en"
	// langCookie keeps the chosen language for the login page
	langCookie = "wdd_lang"
)

type langFile struct {
	Code   string
	Name   string
	Locale string
	dict   map[string]json.RawMessage
}

type i18n struct {
	dir string

	mu    sync.Mutex
	stamp string // names, sizes and times of the files read
	langs map[string]*langFile
	codes []string // sorted, base language first
	// cache of what is built from the files, cleared when they change
	scripts map[string][]byte // code -> script
	hashes  map[string]string // code -> version of its script
	pages   map[string][]byte // code + "/" + page -> translated page
	match   language.Matcher
}

func newI18n(webDir string) *i18n {
	return &i18n{dir: webDir}
}

// load reads the language files again when one changed.
func (x *i18n) load() {
	ents, err := os.ReadDir(filepath.Join(x.dir, "i18n"))
	if err != nil {
		ents = nil
	}
	var sb strings.Builder
	for _, e := range ents {
		if fi, err := e.Info(); err == nil && strings.HasSuffix(e.Name(), ".json") {
			fmt.Fprintf(&sb, "%s:%d:%d;", e.Name(), fi.Size(), fi.ModTime().UnixNano())
		}
	}
	for _, p := range []string{"index.html", "login.html"} {
		if fi, err := os.Stat(filepath.Join(x.dir, p)); err == nil {
			fmt.Fprintf(&sb, "%s:%d:%d;", p, fi.Size(), fi.ModTime().UnixNano())
		}
	}
	if sb.String() == x.stamp && x.langs != nil {
		return
	}
	x.stamp = sb.String()
	x.langs = map[string]*langFile{}
	x.codes = nil
	x.scripts, x.hashes, x.pages = map[string][]byte{}, map[string]string{}, map[string][]byte{}
	for _, e := range ents {
		code, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok {
			continue
		}
		lf, err := readLang(filepath.Join(x.dir, "i18n", e.Name()), code)
		if err != nil {
			log.Printf("i18n: %v", err)
			continue
		}
		x.langs[code] = lf
		x.codes = append(x.codes, code)
	}
	slices.SortFunc(x.codes, func(a, b string) int {
		switch {
		case a == baseLang:
			return -1
		case b == baseLang:
			return 1
		}
		return strings.Compare(a, b)
	})
	tags := make([]language.Tag, 0, len(x.codes))
	for _, c := range x.codes {
		tags = append(tags, language.Make(c))
	}
	if len(tags) == 0 {
		tags = []language.Tag{language.Make(baseLang)}
	}
	x.match = language.NewMatcher(tags)
}

var langCode = regexp.MustCompile(`^[a-z]{2,3}(-[a-z0-9]{2,8})?$`)

func readLang(path, code string) (*langFile, error) {
	if !langCode.MatchString(code) {
		return nil, fmt.Errorf("%s: the name must be a language code, e.g. de.json or pt-br.json", filepath.Base(path))
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var dict map[string]json.RawMessage
	if err := json.Unmarshal(b, &dict); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	var meta struct{ Name, Locale string }
	if err := json.Unmarshal(dict["_lang"], &meta); err != nil || meta.Name == "" {
		return nil, fmt.Errorf(`%s: "_lang": {"name": ..., "locale": ...} missing`, filepath.Base(path))
	}
	delete(dict, "_lang")
	if meta.Locale == "" {
		meta.Locale = code
	}
	return &langFile{Code: code, Name: meta.Name, Locale: meta.Locale, dict: dict}, nil
}

// has tells whether code is a language of the interface.
func (x *i18n) has(code string) bool {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.load()
	return x.langs[code] != nil
}

// best is the language of the interface closest to an Accept-Language
// header, the base language when none is close.
func (x *i18n) best(accept string) string {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.load()
	if len(x.codes) == 0 {
		return baseLang
	}
	tags, _, _ := language.ParseAcceptLanguage(accept)
	_, i, conf := x.match.Match(tags...)
	if conf == language.No {
		return x.codes[0]
	}
	return x.codes[i]
}

// merged is the dictionary of code with its fallbacks; x.mu held.
func (x *i18n) merged(code string) map[string]json.RawMessage {
	out := map[string]json.RawMessage{}
	for _, c := range []string{refLang, baseLang, code} {
		if lf := x.langs[c]; lf != nil {
			for k, v := range lf.dict {
				out[k] = v
			}
		}
	}
	return out
}

// text is the text of key, as a string (the "other" form of a plural).
func text(dict map[string]json.RawMessage, key string) (string, bool) {
	raw, ok := dict[key]
	if !ok {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	var forms map[string]string
	if json.Unmarshal(raw, &forms) == nil {
		return forms["other"], true
	}
	return "", false
}

// script is the dictionary of a language for the scripts, and its version.
func (x *i18n) script(code string) ([]byte, string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.load()
	if b, ok := x.scripts[code]; ok {
		return b, x.hashes[code]
	}
	type langView struct {
		Code string `json:"code"`
		Name string `json:"name"`
	}
	v := struct {
		Lang   string                     `json:"lang"`
		Locale string                     `json:"locale"`
		Langs  []langView                 `json:"langs"`
		Dict   map[string]json.RawMessage `json:"dict"`
	}{Lang: code, Locale: code, Dict: x.merged(code)}
	if lf := x.langs[code]; lf != nil {
		v.Locale = lf.Locale
	}
	for _, c := range x.codes {
		v.Langs = append(v.Langs, langView{c, x.langs[c].Name})
	}
	slices.SortFunc(v.Langs, func(a, b langView) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	b, _ := json.Marshal(v)
	b = append(append([]byte("window.WDD_I18N = "), asciiJSON(b)...), ";\n"...)
	h := sha256.Sum256(b)
	x.scripts[code], x.hashes[code] = b, hex.EncodeToString(h[:6])
	return b, x.hashes[code]
}

// asciiJSON escapes what is not ASCII: the scripts are served as ASCII.
func asciiJSON(b []byte) []byte {
	var out bytes.Buffer
	for _, r := range string(b) {
		switch {
		case r < 0x80:
			out.WriteRune(r)
		case r > 0xffff:
			r -= 0x10000
			fmt.Fprintf(&out, `\u%04x\u%04x`, 0xd800+(r>>10), 0xdc00+(r&0x3ff))
		default:
			fmt.Fprintf(&out, `\u%04x`, r)
		}
	}
	return out.Bytes()
}

// page is a page of the interface translated in code.
func (x *i18n) page(code, name string) ([]byte, error) {
	_, hash := x.script(code)
	x.mu.Lock()
	defer x.mu.Unlock()
	if b, ok := x.pages[code+"/"+name]; ok {
		return b, nil
	}
	src, err := os.ReadFile(filepath.Join(x.dir, name))
	if err != nil {
		return nil, err
	}
	b := translatePage(src, code, x.merged(code), "i18n/"+code+".js?v="+hash)
	x.pages[code+"/"+name] = b
	return b, nil
}

var voidTags = map[string]bool{"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true,
	"img": true, "input": true, "link": true, "meta": true, "source": true, "track": true, "wbr": true}

// translatePage fills the elements marked with data-i18n attributes; the
// rest of the page is kept byte for byte. A missing key shows itself.
func translatePage(src []byte, code string, dict map[string]json.RawMessage, scriptSrc string) []byte {
	get := func(key string) string {
		if s, ok := text(dict, key); ok {
			return s
		}
		return key
	}
	z := nethtml.NewTokenizer(bytes.NewReader(src))
	var out bytes.Buffer
	skip := 0
	for {
		tt := z.Next()
		if tt == nethtml.ErrorToken {
			break
		}
		raw := z.Raw()
		if skip > 0 {
			switch tt {
			case nethtml.StartTagToken:
				name, _ := z.TagName()
				if !voidTags[string(name)] {
					skip++
				}
			case nethtml.EndTagToken:
				skip--
				if skip == 0 {
					out.Write(raw)
				}
			}
			continue
		}
		if tt != nethtml.StartTagToken && tt != nethtml.SelfClosingTagToken {
			out.Write(raw)
			continue
		}
		raw = slices.Clone(raw)
		tok := z.Token()
		var content *string
		changed := false
		attrs := tok.Attr[:0:0]
		for _, a := range tok.Attr {
			switch a.Key {
			case "data-i18n":
				s := html.EscapeString(get(a.Val))
				content, changed = &s, true
			case "data-i18n-html":
				s := get(a.Val)
				content, changed = &s, true
			case "data-i18n-attr":
				changed = true
				for _, pair := range strings.Split(a.Val, ";") {
					name, key, ok := strings.Cut(strings.TrimSpace(pair), ":")
					if !ok {
						continue
					}
					name = strings.TrimSpace(name)
					attrs = slices.DeleteFunc(attrs, func(x nethtml.Attribute) bool { return x.Key == name })
					attrs = append(attrs, nethtml.Attribute{Key: name, Val: get(strings.TrimSpace(key))})
				}
				continue
			case "data-i18n-dict":
				changed = true
				attrs = append(attrs, nethtml.Attribute{Key: "src", Val: scriptSrc})
				continue
			}
			if tok.Data == "html" && a.Key == "lang" {
				a.Val, changed = code, true
			}
			if slices.ContainsFunc(attrs, func(x nethtml.Attribute) bool { return x.Key == a.Key }) {
				continue
			}
			attrs = append(attrs, a)
		}
		if !changed {
			out.Write(raw)
			continue
		}
		tok.Attr = attrs
		out.WriteString(tok.String())
		if content != nil && tt == nethtml.StartTagToken && !voidTags[tok.Data] {
			out.WriteString(*content)
			skip = 1
		}
	}
	return out.Bytes()
}

// pageLang is the language of the pages for a request: the choice of the
// user, the one kept by the browser, then the one of the browser.
func (a *app) pageLang(r *http.Request) string {
	if s, _, _ := a.session(r); s != nil && s.User != nil {
		if l := s.User.Prefs["lang"]; l != "" && a.i18n.has(l) {
			return l
		}
		return a.i18n.best(r.Header.Get("Accept-Language"))
	}
	if c, err := r.Cookie(langCookie); err == nil && a.i18n.has(c.Value) {
		return c.Value
	}
	return a.i18n.best(r.Header.Get("Accept-Language"))
}

// servePage sends a page translated in the language of the request.
func (a *app) servePage(w http.ResponseWriter, r *http.Request, name string) {
	b, err := a.i18n.page(a.pageLang(r), name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Vary", "Cookie, Accept-Language")
	w.Write(b)
}

// handleLangScript serves i18n/<code>.js, the dictionary of a language. With
// its version in the address, the browser keeps it.
func (a *app) handleLangScript(w http.ResponseWriter, r *http.Request) {
	code, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/i18n/"), ".js")
	if !ok || !a.i18n.has(code) {
		http.NotFound(w, r)
		return
	}
	b, hash := a.i18n.script(code)
	w.Header().Set("Content-Type", staticTypes[".js"])
	if r.URL.Query().Get("v") == hash {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}

// setLangCookie keeps the language a user chose for the login page; "" or
// "auto" forgets it.
func setLangCookie(w http.ResponseWriter, r *http.Request, code string) {
	if code == "" || code == "auto" {
		clearCookie(w, r, langCookie)
		return
	}
	setCookie(w, r, langCookie, code, time.Now().AddDate(1, 0, 0))
}
