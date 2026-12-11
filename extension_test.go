package main

import (
	"archive/zip"
	"bytes"
	"io"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExtensionDefaultServer(t *testing.T) {
	for host, want := range map[string]string{
		"wdd.example.org":  "https://wdd.example.org",
		"192.168.1.5:8080": "http://192.168.1.5:8080",
		`evil";alert(1);"`: "",
	} {
		r := httptest.NewRequest("GET", "/extension.zip", nil)
		r.Host = host
		if host == "wdd.example.org" {
			r.Header.Set("X-Forwarded-Proto", "https")
		}
		if got := extensionOrigin(r); got != want {
			t.Errorf("%s: origin %q, want %q", host, got, want)
		}
	}

	r := httptest.NewRequest("GET", "/extension.zip", nil)
	r.Host = "wdd.example.org"
	r.Header.Set("X-Forwarded-Proto", "https")
	w := httptest.NewRecorder()
	extensionHandler("extension")(w, r)
	zr, err := zip.NewReader(bytes.NewReader(w.Body.Bytes()), int64(w.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		switch f.Name {
		case "wdd/common.js":
			found++
			if !strings.Contains(string(b), `const DEFAULT_SERVER = "https://wdd.example.org";`) {
				t.Error("common.js: default server not written")
			}
		case "wdd/manifest.json":
			found++
			if !strings.Contains(string(b), `"host_permissions": ["https://wdd.example.org/*"]`) {
				t.Error("manifest.json: host permission not written")
			}
		}
	}
	if found != 2 {
		t.Fatalf("%d of the 2 files found in the zip", found)
	}
}
