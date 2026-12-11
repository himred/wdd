package dest

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
)

func TestSMBConfig(t *testing.T) {
	c := SMBConfig{Host: " nas ", Share: `\\share\`, User: "u", Dir: `/a\b/../c/`}.Clean()
	if c.Host != "nas" || c.Share != "share" || c.Dir != "a/c" {
		t.Fatalf("clean %+v", c)
	}
	for _, bad := range []SMBConfig{{Share: "s", User: "u"}, {Host: "h", User: "u"}, {Host: "h", Share: "a/b", User: "u"}, {Host: "h", Share: "s"}} {
		if _, err := newSMB(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if (SMBConfig{Password: "pw"}).Public().Password != "" {
		t.Fatal("password shown")
	}
	s, _ := newSMB(SMBConfig{Host: "nas", Share: "s", User: "u", Dir: "dl"})
	if s.Place() != "//nas/s/dl" {
		t.Fatal(s.Place())
	}
	c2 := &smbConn{dir: "dl"}
	if c2.p(".") != "dl" || c2.p("/x/../../y") != "dl/y" {
		t.Fatal(c2.p("."), c2.p("/x/../../y"))
	}
	c2.dir = ""
	if c2.p(".") != "" || c2.p("a") != "a" {
		t.Fatal(c2.p("."))
	}
}

// TestSMBServer runs against a real server: WDD_SMB_TEST=host,share,user,password
func TestSMBServer(t *testing.T) {
	env := os.Getenv("WDD_SMB_TEST")
	if env == "" {
		t.Skip("WDD_SMB_TEST not set")
	}
	f := strings.Split(env, ",")
	ctx := context.Background()
	cfg := SMBConfig{Host: f[0], Share: f[1], User: f[2], Password: f[3], Dir: "wdd-test/in"}
	if err := SMBCheck(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Password = "no"
	if err := SMBCheck(ctx, bad); err == nil {
		t.Fatal("bad password accepted")
	}
	b, _ := json.Marshal(cfg)
	d, err := New(KindSMB, b)
	if err != nil {
		t.Fatal(err)
	}
	s := d.(*SMB)
	put := func(overwrite bool, data string) string {
		u, err := s.Begin(ctx, "f.txt", ".down-test")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := u.WriteAt([]byte(data), 0); err != nil {
			t.Fatal(err)
		}
		p, err := u.Finish(ctx, overwrite)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	if p := put(false, "one"); !strings.HasSuffix(p, "/wdd-test/in/f.txt") {
		t.Fatal(p)
	}
	if p := put(false, "two"); !strings.HasSuffix(p, "/f_1.txt") {
		t.Fatal(p)
	}
	put(true, "three!")
	if e, err := s.Stat(ctx, "f.txt"); err != nil || e.Size != 6 {
		t.Fatalf("stat %+v %v", e, err)
	}
	if _, err := s.Stat(ctx, "nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stat missing: %v", err)
	}
	if st := s.Status(ctx); !st.Online || st.Total <= 0 {
		t.Fatalf("status %+v", st)
	}
	// a partial file resumes one block before its end, 0 when smaller
	u, _ := s.Begin(ctx, "g.bin", ".down-g")
	u.WriteAt(make([]byte, 100), 0)
	u.Abort()
	u, _ = s.Begin(ctx, "g.bin", ".down-g")
	if u.Offset() != 0 {
		t.Fatalf("offset %d", u.Offset())
	}
	if err := u.Remove(); err != nil {
		t.Fatal(err)
	}
	ents, err := s.List(ctx, ".")
	if err != nil || len(ents) != 2 {
		t.Fatalf("list %v %v", ents, err)
	}
	tr, _ := s.OpenTree(ctx)
	if err := tr.MkdirAll("sub/x"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("f.txt", "f_1.txt"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto a file: %v", err)
	}
	if err := tr.Move("f.txt", "sub/x/f.txt"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Remove("."); !errors.Is(err, ErrRoot) {
		t.Fatal(err)
	}
	tr.Close()
	for _, n := range []string{"sub", "f_1.txt"} {
		if err := s.Remove(ctx, n); err != nil {
			t.Fatal(err)
		}
	}
	if ents, _ := s.List(ctx, "."); len(ents) != 0 {
		t.Fatalf("left %v", ents)
	}
}
