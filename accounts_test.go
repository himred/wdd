package main

import (
	"testing"

	"github.com/himred/wdd/internal/plugin"
)

func TestCredentials(t *testing.T) {
	fields := []plugin.Field{{Key: "user", Label: "User"}, {Key: "pass", Label: "Password", Secret: true}, {Key: "otp", Optional: true}}
	if _, _, missing := credentials(fields, nil, map[string]string{"user": "a"}); missing != "Password" {
		t.Fatalf("missing %q", missing)
	}
	c, changed, missing := credentials(fields, nil, map[string]string{"user": " a ", "pass": "b", "junk": "x"})
	if missing != "" || !changed || c["user"] != "a" || c["pass"] != "b" || len(c) != 2 {
		t.Fatalf("%v %v %q", c, changed, missing)
	}
	// an empty secret keeps the stored one
	c2, changed, _ := credentials(fields, c, map[string]string{"user": "a", "pass": ""})
	if changed || c2["pass"] != "b" {
		t.Fatalf("%v %v", c2, changed)
	}
	if c3, changed, _ := credentials(fields, c, map[string]string{"pass": "new"}); !changed || c3["pass"] != "new" || c3["user"] != "a" {
		t.Fatalf("%v %v", c3, changed)
	}
}
