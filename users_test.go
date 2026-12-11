package main

import "testing"

func TestCheckPassword(t *testing.T) {
	for pw, ok := range map[string]bool{
		"Abcdefgh1!":                     true,
		"Motdepasse 9":                   true,  // a space is a sign
		"\u00c9t\u00e9-2026-xyz":         true,  // accented upper case
		"Abcdef1!":                       false, // too short
		"abcdefgh1!":                     false, // no upper case
		"Abcdefghi!":                     false, // no digit
		"Abcdefghi1":                     false, // no sign
		"A1!" + string(make([]byte, 70)): false,
	} {
		if got := checkPassword(pw) == nil; got != ok {
			t.Errorf("checkPassword(%q) ok = %v, want %v", pw, got, ok)
		}
	}
}
