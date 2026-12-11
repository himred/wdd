package dest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

func TestFTPConfig(t *testing.T) {
	c := FTPConfig{Host: " nas ", Dir: "/srv/../dl/"}.Clean()
	if c.TLS != "explicit" || c.Dir != "/dl" || c.User != "anonymous" || c.addr() != "nas:21" {
		t.Fatalf("%+v %s", c, c.addr())
	}
	c = FTPConfig{Host: "nas", TLS: "implicit", Dir: "a/b"}.Clean()
	if c.addr() != "nas:990" || c.Dir != "a/b" {
		t.Fatalf("%+v", c)
	}
	f, _ := newFTP(c)
	if f.Place() != "ftps://nas:990/~/a/b" || f.at("x/y") != "a/b/x/y" || f.at(".") != "a/b" {
		t.Fatal(f.Place(), f.at("x/y"))
	}
	f, _ = newFTP(FTPConfig{Host: "nas", TLS: "none"})
	if f.Place() != "ftp://nas:21" || f.at("x") != "x" || f.at("") != "." {
		t.Fatal(f.Place(), f.at("x"))
	}
	if (FTPConfig{Password: "pw"}).Public().Password != "" {
		t.Fatal("password shown")
	}
	if _, err := newFTP(FTPConfig{}); err == nil {
		t.Fatal("no host accepted")
	}
	b, _ := json.Marshal(FTPConfig{Host: "nas"})
	if d, err := New(KindFTP, b); err != nil || d.(*FTP).cfg.TLS != "explicit" {
		t.Fatal(err)
	}
}

// TestFTPServer runs against a real server:
// WDD_FTP_TEST=host,user,password; its certificate may be self-signed.
func TestFTPServer(t *testing.T) {
	env := os.Getenv("WDD_FTP_TEST")
	if env == "" {
		t.Skip("WDD_FTP_TEST not set")
	}
	f := strings.SplitN(env, ",", 3)
	for _, mode := range []string{"none", "explicit", "implicit"} {
		t.Run(mode, func(t *testing.T) {
			ftpServer(t, FTPConfig{Host: f[0], User: f[1], Password: f[2], TLS: mode, Dir: "wdd-test/in"})
		})
	}
}

func ftpServer(t *testing.T, cfg FTPConfig) {
	ctx := context.Background()
	err := FTPCheck(ctx, cfg)
	if cfg.TLS != "none" {
		var ce *CertError
		if !errors.As(err, &ce) || len(ce.Fingerprint) != 64 {
			t.Fatalf("self-signed: %v", err)
		}
		cfg.TLSFingerprint = ce.Fingerprint
		err = FTPCheck(ctx, cfg)
	}
	if err != nil {
		t.Fatal(err)
	}
	bad := cfg
	bad.Password = "no"
	if err := FTPCheck(ctx, bad); err == nil || !strings.HasPrefix(err.Error(), "ftp login:") {
		t.Fatalf("bad password: %v", err)
	}
	d, _ := newFTP(cfg)
	data := bytes.Repeat([]byte("0123456789abcdef"), (12<<20)/16)
	// cut, then resumed one block before what arrived
	u, err := d.Begin(ctx, "big.bin", ".down-big")
	if err != nil {
		t.Fatal(err)
	}
	if u.Offset() != 0 {
		t.Fatalf("offset %d", u.Offset())
	}
	if _, err := u.WriteAt(data[:10<<20], 0); err != nil {
		t.Fatal(err)
	}
	u.Abort()
	u, err = d.Begin(ctx, "big.bin", ".down-big")
	if err != nil {
		t.Fatal(err)
	}
	off := u.Offset()
	if off <= 0 || off > 10<<20-BlockSize {
		t.Fatalf("resume at %d", off)
	}
	if _, err := u.WriteAt(data[off:], off); err != nil {
		t.Fatal(err)
	}
	if p, err := u.Finish(ctx, false); err != nil || !strings.HasSuffix(p, "/wdd-test/in/big.bin") {
		t.Fatal(p, err)
	}
	if e, err := d.Stat(ctx, "big.bin"); err != nil || e.Size != int64(len(data)) {
		t.Fatalf("stat %+v %v", e, err)
	}
	// the content, read back
	c, done, _, err := d.open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	r, err := c.Retr(d.at("big.bin"))
	if err != nil {
		t.Fatal(err)
	}
	var got bytes.Buffer
	got.ReadFrom(r)
	r.Close()
	done()
	if !bytes.Equal(got.Bytes(), data) {
		t.Fatalf("content differs: %d bytes", got.Len())
	}
	// an empty file, a taken name, overwrite
	u, _ = d.Begin(ctx, "big.bin", ".down-e")
	if p, err := u.Finish(ctx, false); err != nil || !strings.HasSuffix(p, "/big_1.bin") {
		t.Fatal(p, err)
	}
	u, _ = d.Begin(ctx, "big.bin", ".down-o")
	u.WriteAt([]byte("xy"), 0)
	if _, err := u.Finish(ctx, true); err != nil {
		t.Fatal(err)
	}
	if e, _ := d.Stat(ctx, "big.bin"); e.Size != 2 {
		t.Fatalf("overwrite %+v", e)
	}
	// a canceled job: the context ends while data flows
	cctx, cancel := context.WithCancel(ctx)
	u, _ = d.Begin(cctx, "c.bin", ".down-c")
	u.WriteAt(data[:1<<20], 0)
	cancel()
	start := time.Now()
	for i := 0; i < 100; i++ {
		if _, err := u.WriteAt(data[:1<<16], u.(*ftpUpload).written); err != nil {
			break
		}
	}
	u.Abort()
	if time.Since(start) > 5*time.Second {
		t.Fatalf("cancel took %s", time.Since(start))
	}
	if err := u.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Stat(ctx, ".down-c"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("temp left: %v", err)
	}
	if st := d.Status(ctx); !st.Online {
		t.Fatal(st.Error)
	}
	ents, _ := d.List(ctx, ".")
	if len(ents) != 2 {
		t.Fatalf("list %+v", ents)
	}
	tr, _ := d.OpenTree(ctx)
	if err := tr.MkdirAll("sub/x"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Move("big.bin", "big_1.bin"); !errors.Is(err, os.ErrExist) {
		t.Fatalf("move onto a file: %v", err)
	}
	if err := tr.Move("big.bin", "sub/x/big.bin"); err != nil {
		t.Fatal(err)
	}
	if err := tr.Remove("."); !errors.Is(err, ErrRoot) {
		t.Fatal(err)
	}
	tr.Close()
	root, _ := newFTP(FTPConfig{Host: cfg.Host, User: cfg.User, Password: cfg.Password, TLS: cfg.TLS, TLSFingerprint: cfg.TLSFingerprint})
	if err := root.Remove(ctx, "wdd-test"); err != nil {
		t.Fatal(err)
	}
	if ents, _ := root.List(ctx, "."); len(ents) != 0 {
		t.Fatalf("left %+v", ents)
	}
}
