package main

import (
	"archive/zip"
	"bytes"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strings"
)

// The Chrome extension (directory extension/) sends links to wdd from the
// context menu, with the token of the user. It is given as a zip, made from
// the directory at each request, with the address of the server that gives
// it as its default server.

func extensionHandler(dir string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := extensionOrigin(r)
		root := os.DirFS(dir)
		if _, err := fs.Stat(root, "manifest.json"); err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("Content-Disposition", `attachment; filename="wdd-chrome.zip"`)
		w.Header().Set("Cache-Control", "no-store")
		zw := zip.NewWriter(w)
		err := fs.WalkDir(root, ".", func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || strings.HasPrefix(path.Base(p), ".") {
				return err
			}
			b, err := fs.ReadFile(root, p)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			hdr, err := zip.FileInfoHeader(info)
			if err != nil {
				return err
			}
			b = personalize(p, b, origin)
			hdr.Name, hdr.Method = "wdd/"+p, zip.Deflate
			f, err := zw.CreateHeader(hdr)
			if err != nil {
				return err
			}
			_, err = f.Write(b)
			return err
		})
		if err == nil {
			err = zw.Close()
		}
		if err != nil {
			log.Printf("extension: %v", err)
			panic(http.ErrAbortHandler)
		}
	}
}

// extensionOrigin is the address the browser used to reach wdd, "" when the
// host holds anything but a host name, an address and a port.
func extensionOrigin(r *http.Request) string {
	host := r.Host
	if host == "" || strings.Trim(host, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789.-:[]") != "" {
		return ""
	}
	if secure(r) {
		return "https://" + host
	}
	return "http://" + host
}

// personalize writes origin in the extension as its default server, which
// then needs no permission asked for.
func personalize(name string, b []byte, origin string) []byte {
	if origin == "" {
		return b
	}
	switch name {
	case "common.js":
		return bytes.Replace(b, []byte(`const DEFAULT_SERVER = "";`), []byte(`const DEFAULT_SERVER = "`+origin+`";`), 1)
	case "manifest.json":
		return bytes.Replace(b, []byte(`"host_permissions": []`), []byte(`"host_permissions": ["`+origin+`/*"]`), 1)
	}
	return b
}

// crossOrigin refuses the requests a page of another origin makes with the
// cookie of a user. A request with a token is not one: a page cannot add the
// header, and the extension sends it from its own origin.
func crossOrigin(h http.Handler) http.Handler {
	protected := http.NewCrossOriginProtection().Handler(h)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			h.ServeHTTP(w, r)
			return
		}
		protected.ServeHTTP(w, r)
	})
}
