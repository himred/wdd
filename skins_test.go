package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestSkins(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("night.css", "/* wdd skin\nname: Nuit\nscheme: dark\npreview-bar: #0a1430\npreview-page: url(http://x)\npreview-card: red;}\n*/\n:root[data-skin] { --text: #fff; }\n")
	write("plain.css", ":root { --text: red; }\n")
	write("dark.css", "/* wdd skin\nname: Built in\n*/\n")
	write("Bad_Name.css", "/* wdd skin\n*/\n")
	write("zz.css", "/* wdd skin\nscheme: purple\n*/\n")
	a := &app{skinsDir: dir}

	list := readSkins(dir)
	if len(list) != 2 || list[0].ID != "night" || list[1].ID != "zz" {
		t.Fatalf("skins %+v", list)
	}
	n := list[0]
	if n.Name != "Nuit" || n.Scheme != "dark" || n.Preview["bar"] != "#0a1430" || len(n.Preview) != 1 || n.Version == 0 {
		t.Fatalf("night %+v", n)
	}
	if list[1].Name != "zz" || list[1].Scheme != "light" {
		t.Fatalf("zz %+v", list[1])
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /skins/{file}", a.handleSkinFile)
	for path, want := range map[string]int{
		"/skins/night.css": 200, "/skins/plain.css": 404, "/skins/dark.css": 404,
		"/skins/missing.css": 404, "/skins/night.txt": 404, "/skins/..%2fmain.go": 404,
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != want {
			t.Errorf("%s: %d, want %d", path, rec.Code, want)
		}
		if want == 200 && rec.Header().Get("Content-Type") != "text/css" {
			t.Errorf("%s: type %q", path, rec.Header().Get("Content-Type"))
		}
	}
}
