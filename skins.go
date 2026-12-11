package main

import (
	"bufio"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Skins are themes kept apart from the code: one CSS file per skin in the
// skins directory, <id>.css, read at each request (adding, changing or
// removing a file needs no restart). The file starts with a header:
//
//	/* wdd skin
//	name: Nuit
//	scheme: dark
//	preview-bar: #0a1430
//	preview-page: #03050f
//	preview-card: #111a33
//	preview-accent: #4fc3f7
//	*/
//
// scheme (light or dark) gives the base rules of that scheme under the skin;
// the previews draw its miniature in the theme choice. Every rule of the file
// starts with :root[data-skin], set while a skin is active.

type skinInfo struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Scheme  string            `json:"scheme"`
	Preview map[string]string `json:"preview"`
	Version int64             `json:"version"` // modification time, for the caches
}

var skinIDRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`)

// builtinThemes are the themes of app.css, not skins.
var builtinThemes = map[string]bool{"auto": true, "light": true, "dark": true}

// readSkin reads the header of a skin file; false when it is not one.
func readSkin(file string) (skinInfo, bool) {
	id := strings.TrimSuffix(filepath.Base(file), ".css")
	if !skinIDRe.MatchString(id) || builtinThemes[id] {
		return skinInfo{}, false
	}
	f, err := os.Open(file)
	if err != nil {
		return skinInfo{}, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return skinInfo{}, false
	}
	s := skinInfo{ID: id, Name: id, Scheme: "light", Preview: map[string]string{}, Version: st.ModTime().Unix()}
	sc := bufio.NewScanner(f)
	if !sc.Scan() || strings.TrimSpace(sc.Text()) != "/* wdd skin" {
		return skinInfo{}, false
	}
	for n := 0; sc.Scan() && n < 50; n++ {
		line := strings.TrimSpace(sc.Text())
		if strings.HasPrefix(line, "*/") || line == "" {
			break
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		switch {
		case k == "name" && v != "":
			s.Name = string([]rune(v)[:min(len([]rune(v)), 40)])
		case k == "scheme" && (v == "light" || v == "dark"):
			s.Scheme = v
		case strings.HasPrefix(k, "preview-") && safePreview(v):
			switch p := strings.TrimPrefix(k, "preview-"); p {
			case "bar", "page", "card", "accent":
				s.Preview[p] = v
			}
		}
	}
	return s, true
}

// safePreview keeps the values that are colors or gradients, nothing that
// would load or escape.
func safePreview(v string) bool {
	return v != "" && len(v) <= 200 && !strings.ContainsAny(v, ";{}<>\"'\\") && !strings.Contains(strings.ToLower(v), "url(")
}

func readSkins(dir string) []skinInfo {
	files, _ := filepath.Glob(filepath.Join(dir, "*.css"))
	out := []skinInfo{}
	for _, f := range files {
		if s, ok := readSkin(f); ok {
			out = append(out, s)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// handleSkins lists the skins; public: the login page has its theme too.
func (a *app) handleSkins(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-cache")
	writeJSON(w, http.StatusOK, readSkins(a.skinsDir))
}

// handleSkinFile serves skins/<id>.css.
func (a *app) handleSkinFile(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	id, ok := strings.CutSuffix(name, ".css")
	if !ok || !skinIDRe.MatchString(id) || builtinThemes[id] {
		http.NotFound(w, r)
		return
	}
	file := filepath.Join(a.skinsDir, name)
	if _, ok := readSkin(file); !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", staticTypes[".css"])
	// the list gives the version of each skin to put in its address
	if r.URL.Query().Get("v") == "" {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFile(w, r, file)
}
