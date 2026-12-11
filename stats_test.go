package main

import "testing"

func TestSiteOf(t *testing.T) {
	for in, want := range map[string]string{
		"https://1fichier.com/?abc":       "1fichier.com",
		"https://a-12.1fichier.com/x":     "1fichier.com",
		"https://www.example.co.uk/f":     "example.co.uk",
		"https://uploady.to/he20aj1hbv7r": "uploady.to",
		"magnet:?xt=urn:btih:abc":         "?",
		"https://localhost/x":             "localhost",
	} {
		if got := siteOf(in); got != want {
			t.Errorf("siteOf(%q) = %q, want %q", in, got, want)
		}
	}
}
