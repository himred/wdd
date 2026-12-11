package main

import (
	"strings"
	"testing"
)

func TestVersionBefore(t *testing.T) {
	for _, c := range []struct {
		v, than string
		want    bool
	}{
		{"0.3.5", "0.3.6", true},
		{"0.3.6", "0.3.6", false},
		{"0.3.10", "0.3.6", false},
		{"0.4.0", "0.3.6", false},
		{"1.0.0", "0.3.6", false},
		{"0.2.9", "0.3.6", true},
		{"", "0.3.6", true},
		{"dev", "0.3.6", true},
	} {
		if got := versionBefore(c.v, c.than); got != c.want {
			t.Errorf("versionBefore(%q, %q) = %v", c.v, c.than, got)
		}
	}
}

// relPath refuses every path that goes up, around or out of the destination,
// instead of cleaning it.
func TestRelPath(t *testing.T) {
	ok := map[string]string{
		"":              "",
		"/":             "",
		"Films":         "Films",
		"Films/2026":    "Films/2026",
		".cache":        ".cache",
		"a..b/c...":     "a..b/c...",
		"Vus/ten (2).x": "Vus/ten (2).x",
	}
	for in, want := range ok {
		if got, good := relPath(in); !good || got != want {
			t.Errorf("relPath(%q) = %q %v, want %q", in, got, good, want)
		}
	}
	for _, in := range []string{
		"..", "../etc", "a/../../etc", "a/..", "./a", "a/./b", ".",
		"/etc", "/../etc", "a/", "a//b", "//a",
		`a\b`, `..\..\etc`, "a\x00b", "a\nb", "a\x7fb", "\xff\xfe",
		strings.Repeat("a", 1001),
	} {
		if got, good := relPath(in); good {
			t.Errorf("relPath(%q) accepted as %q", in, got)
		}
	}
}
