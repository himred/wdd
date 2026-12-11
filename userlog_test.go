package main

import (
	"testing"

	"github.com/himred/wdd/internal/store"
)

// The log of an admin change names only what changed, in readable units.
func TestUserChanges(t *testing.T) {
	old := &store.User{Name: "alice", Enabled: true, Accounts: []int64{1, 2, 3, 4}, QuotaMonth: 0}
	cur := *old
	cur.Accounts = []int64{4, 2, 3, 1}
	cur.QuotaMonth = 150 << 30
	cur.RateLimit = 5 << 20
	if got, want := userChanges(old, &cur, false), "quota per month 150 GB, rate limit 5 MB/s"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	cur.Accounts = []int64{4, 2}
	cur.QuotaMonth = 0
	cur.RateLimit = 0
	if got, want := userChanges(old, &cur, true), "accounts [2 4], password"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	for n, want := range map[int64]string{0: "unlimited", 500: "500 bytes", 1536: "1.5 KB", 161061273600: "150 GB", 1 << 40: "1 TB"} {
		if got := limitText(n, ""); got != want {
			t.Errorf("%d: %q, want %q", n, got, want)
		}
	}
}
