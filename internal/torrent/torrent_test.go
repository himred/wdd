package torrent

import (
	"crypto/sha1"
	"encoding/hex"
	"strings"
	"testing"
)

func TestParseMagnet(t *testing.T) {
	m, err := ParseMagnet("magnet:?xt=urn:btih:C12FE1C06BBA254A9DC9F519B335AA7C1367A88A&dn=Big+Buck+Bunny&tr=udp%3A%2F%2Ftracker.example.org%3A1337&tr=javascript:x&tr=udp%3A%2F%2Ftracker.example.org%3A1337")
	if err != nil {
		t.Fatal(err)
	}
	if m.Hash != "c12fe1c06bba254a9dc9f519b335aa7c1367a88a" || m.Name != "Big Buck Bunny" || len(m.Trackers) != 1 {
		t.Fatalf("got %+v", m)
	}
	if s := m.String(); s != "magnet:?xt=urn:btih:c12fe1c06bba254a9dc9f519b335aa7c1367a88a&dn=Big+Buck+Bunny&tr=udp%3A%2F%2Ftracker.example.org%3A1337" {
		t.Fatalf("String = %s", s)
	}
	// base32 hash
	m, err = ParseMagnet("magnet:?xt=urn:btih:YEX6DQDLXISUVHOJ6UM3GNNKPQJWPKEK")
	if err != nil || m.Hash != "c12fe1c06bba254a9dc9f519b335aa7c1367a88a" {
		t.Fatalf("base32: %+v %v", m, err)
	}
	for _, bad := range []string{"https://x.org/a", "magnet:?dn=x", "magnet:?xt=urn:btih:1234", "magnet:?xt=urn:sha1:C12FE1C06BBA254A9DC9F519B335AA7C1367A88A"} {
		if _, err := ParseMagnet(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}

func TestFromFile(t *testing.T) {
	info := "d6:lengthi1048576e4:name10:Film.2026112:piece lengthi262144e6:pieces20:aaaaaaaaaaaaaaaaaaaae"
	data := "d8:announce30:udp://tracker.example.org:13377:comment3:abc13:announce-listll30:udp://tracker.example.org:1337el22:http://t2.org/announceee4:info" + info + "e"
	m, err := FromFile([]byte(data))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum([]byte(info))
	if m.Hash != hex.EncodeToString(sum[:]) {
		t.Fatalf("hash %s", m.Hash)
	}
	if m.Name != "Film.20261" || len(m.Trackers) != 2 || m.Trackers[1] != "http://t2.org/announce" {
		t.Fatalf("got %+v", m)
	}
	for _, bad := range []string{"", "d4:infoi1ee", "d4:info" + info, "d4:info" + info + "ex", "l" + strings.Repeat("l", 100) + "e"} {
		if _, err := FromFile([]byte(bad)); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestPick(t *testing.T) {
	files := []File{
		{ID: "1", Path: "/Show/Show.S01E01.mkv", Size: 700 << 20},
		{ID: "2", Path: "/Show/Show.S01E01.srt", Size: 40 << 10},
		{ID: "3", Path: "/Show/Sample/sample.mkv", Size: 30 << 20},
		{ID: "4", Path: "/Show/info.nfo", Size: 2 << 10},
		{ID: "5", Path: "/Show/extra.mp4", Size: 100 << 10},
	}
	got := Pick(files, DefaultExtensions)
	if len(got) != 2 || got[0].ID != "1" || got[1].ID != "2" {
		t.Fatalf("Pick = %+v", got)
	}
	got = Pick([]File{{ID: "a", Path: "/x.nfo", Size: 10}, {ID: "b", Path: "/y.bin", Size: 99}}, DefaultExtensions)
	if len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("fallback = %+v", got)
	}
}

func TestPickExtensions(t *testing.T) {
	files := []File{{ID: "1", Path: "/a.mkv", Size: 9 << 20}, {ID: "2", Path: "/a.MOV", Size: 9 << 20}, {ID: "3", Path: "/a.vtt", Size: 10}}
	got := Pick(files, []string{"mov", "vtt"})
	if len(got) != 2 || got[0].ID != "2" || got[1].ID != "3" {
		t.Fatalf("Pick = %+v", got)
	}
}

func TestExtensions(t *testing.T) {
	got, bad := Extensions(" .MKV, mp4;*.avi\nmkv  srt ")
	if bad != "" || strings.Join(got, " ") != "mkv mp4 avi srt" {
		t.Fatalf("%v %q", got, bad)
	}
	if _, bad := Extensions("mkv m/p4"); bad != "m/p4" {
		t.Fatalf("bad = %q", bad)
	}
	if got, _ := Extensions(""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}
