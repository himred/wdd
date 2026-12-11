package main

import (
	"strings"
	"testing"
)

func TestParseFavorites(t *testing.T) {
	groups, text, fe := parseFavorites("  Livres:ZL:https://z-lib.example/ \r\n\n# comment\nTorrents:137:https://1337x.example/?a=b:c\nlivres:EB:http://eb.example\n")
	if fe != nil {
		t.Fatal(fe)
	}
	if text != "Livres:ZL:https://z-lib.example/\n\n# comment\nTorrents:137:https://1337x.example/?a=b:c\nlivres:EB:http://eb.example" {
		t.Fatalf("text %q", text)
	}
	if len(groups) != 2 || groups[0].Name != "Livres" || len(groups[0].Links) != 2 || groups[0].Links[1].Name != "EB" ||
		groups[1].Links[0].URL != "https://1337x.example/?a=b:c" {
		t.Fatalf("groups %+v", groups)
	}
	for in, want := range map[string]favError{
		"A:B:https://x\nZT:https://x.org":       {Line: 2, Kind: "format"},
		"A:B":                                   {Line: 1, Kind: "format"},
		"A::https://x":                          {Line: 1, Kind: "label"},
		"A:B:javascript:alert(1)":               {Line: 1, Kind: "url"},
		"A:B:ftp://x":                           {Line: 1, Kind: "url"},
		"A:B:https://":                          {Line: 1, Kind: "url"},
		"A:0123456789012345678901234:https://x": {Line: 1, Kind: "label"},
	} {
		_, _, fe := parseFavorites(in)
		if fe == nil || fe.Line != want.Line || fe.Kind != want.Kind {
			t.Errorf("%q: %+v, want %+v", in, fe, want)
		}
	}
	if g, text, fe := parseFavorites(""); fe != nil || len(g) != 0 || text != "" {
		t.Fatalf("empty: %v %q %v", g, text, fe)
	}
}

func TestMergeFavorites(t *testing.T) {
	shared, _, _ := parseFavorites("Torrents:137:https://a/\nAnnuaires:ZT:https://zt/")
	own, _, _ := parseFavorites("torrents:CPB:https://c/\nPerso:X:https://x/\nTorrents:dup:https://a/\nVide:Z:https://zt/")
	got := mergeFavorites(shared, own)
	var b strings.Builder
	for _, g := range got {
		b.WriteString(g.Name + "=")
		for _, l := range g.Links {
			b.WriteString(l.Name + ",")
		}
		b.WriteString(" ")
	}
	if b.String() != "Torrents=137,CPB, Annuaires=ZT, Perso=X, " {
		t.Fatalf("merged %q", b.String())
	}
}
