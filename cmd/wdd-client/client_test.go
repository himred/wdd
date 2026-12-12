package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/unpack"
)

func signer(t *testing.T) ssh.Signer {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	s, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// tunnel connects a client serving dir to the agent hub of wdd, as the
// WebSocket tunnel does, and returns the destination.
func tunnel(t *testing.T, dir string, serverKey ssh.Signer, clientKey ssh.Signer) dest.Destination {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	fs := &fsys{root: root, dir: dir, hidden: ".wdd"}
	// "arc" is an archive, on another disk as far as the client knows
	os.MkdirAll(filepath.Join(dir, ".wdd"), 0o700)
	arc := newArchiver(fs, filepath.Join(dir, ".wdd"))
	arc.isArchive = func(n string) bool { return n == "arc" }
	arc.noRename = true
	arc.unpack = newUnpacker(fs, filepath.Join(dir, ".wdd"))
	arc.unpack.Quiet = 0
	fs.written = arc.unpack.Written
	stop := make(chan struct{})
	go arc.run(stop)
	go arc.unpack.Run(stop)
	go arc.unpack.send(stop)
	t.Cleanup(func() { close(stop) })
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	t.Cleanup(func() { ln.Close() })
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		serveTunnel(c, clientKey, serverKey.PublicKey(), fs, arc)
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	go dest.Agents.Serve(c, serverKey, clientKey.PublicKey(), "test")
	cfg, _ := json.Marshal(dest.AgentConfig{HostKey: string(ssh.MarshalAuthorizedKey(clientKey.PublicKey()))})
	d, err := dest.New("agent", cfg)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for d.(dest.Checker).Ready() != nil {
		if time.Now().After(deadline) {
			t.Fatal("client not connected")
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(func() { dest.Agents.Drop(d.(*dest.Agent).Fingerprint()) })
	return d
}

func write(t *testing.T, up dest.Upload, data []byte) {
	t.Helper()
	for off := up.Offset(); off < int64(len(data)); off += dest.BlockSize {
		end := min(off+dest.BlockSize, int64(len(data)))
		if _, err := up.WriteAt(data[off:end], off); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAgentEndToEnd(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, ".wdd"), 0o700)
	os.WriteFile(filepath.Join(dir, ".wdd", "client_ed25519"), []byte("secret"), 0o600)
	os.WriteFile(filepath.Join(filepath.Dir(dir), "outside.txt"), []byte("x"), 0o644)
	d := tunnel(t, dir, signer(t), signer(t))
	ctx := context.Background()

	data := make([]byte, 10<<20+123)
	rand.Read(data)

	// interrupted upload, then resumed one block before its end
	up, err := d.Begin(ctx, "film.mkv", "film.mkv.part")
	if err != nil {
		t.Fatal(err)
	}
	write(t, up, data[:6<<20])
	up.Abort()
	up, err = d.Begin(ctx, "film.mkv", "film.mkv.part")
	if err != nil {
		t.Fatal(err)
	}
	if up.Offset() != 6<<20-dest.BlockSize {
		t.Fatalf("resume at %d", up.Offset())
	}
	write(t, up, data)
	final, err := up.Finish(ctx, false)
	if err != nil || final != "/film.mkv" {
		t.Fatalf("finish %q %v", final, err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "film.mkv")); !bytes.Equal(got, data) {
		t.Fatal("content differs")
	}

	// same name again: never overwritten
	up, _ = d.Begin(ctx, "film.mkv", "film.mkv.part")
	up.WriteAt([]byte("other"), 0)
	if final, err = up.Finish(ctx, false); err != nil || final != "/film_1.mkv" {
		t.Fatalf("second file %q %v", final, err)
	}

	// listing hides the state of the client
	b := d.(dest.Browser)
	ents, err := b.List(ctx, "/")
	if err != nil || len(ents) != 2 {
		t.Fatalf("list %+v %v", ents, err)
	}
	if _, err := b.List(ctx, ".wdd"); err == nil {
		t.Fatal(".wdd listed")
	}
	if ents, _ := b.List(ctx, "../.."); len(ents) != 2 {
		t.Fatalf("list above root: %+v", ents)
	}
	if st := b.Status(ctx); !st.Online || st.Total <= 0 || st.Free <= 0 {
		t.Fatalf("status %+v", st)
	}

	// a file already there is seen, with its size; a missing one is not
	sd := d.(dest.Stater)
	if e, err := sd.Stat(ctx, "film_1.mkv"); err != nil || e.Size != 5 || e.Dir {
		t.Fatalf("stat %+v %v", e, err)
	}
	if _, err := sd.Stat(ctx, "nothing.mkv"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat missing: %v", err)
	}

	// deletion: a file, a directory with its content, never the root nor
	// the state of the client
	os.MkdirAll(filepath.Join(dir, "serie", "s1"), 0o755)
	os.WriteFile(filepath.Join(dir, "serie", "s1", "e1.mkv"), []byte("x"), 0o644)
	if err := b.Remove(ctx, "serie"); err != nil {
		t.Fatalf("remove dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "serie")); !os.IsNotExist(err) {
		t.Fatal("directory left")
	}
	if err := b.Remove(ctx, "../../film_1.mkv"); err != nil {
		t.Fatalf("remove file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "film_1.mkv")); !os.IsNotExist(err) {
		t.Fatal("file left")
	}
	if err := b.Remove(ctx, "/.."); !errors.Is(err, dest.ErrRoot) {
		t.Fatalf("remove root: %v", err)
	}
	if err := b.Remove(ctx, ".wdd"); err == nil {
		t.Fatal(".wdd removed")
	}
	if err := b.Remove(ctx, "nothing"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("remove missing: %v", err)
	}

	// a path going up stays inside the directory
	up, err = d.Begin(ctx, "../outside.txt", "../outside.txt.part")
	if err != nil {
		t.Fatal(err)
	}
	up.Remove()
	if _, err := os.Stat(filepath.Join(filepath.Dir(dir), "outside.txt.part")); err == nil {
		t.Fatal("written outside the directory")
	}
	// nothing in the state directory
	for _, name := range []string{".wdd/client_ed25519", ".wdd/x"} {
		if up, err := d.Begin(ctx, name, name+".part"); err == nil {
			up.Remove()
			t.Fatalf("%s opened", name)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, ".wdd", "client_ed25519")); string(b) != "secret" {
		t.Fatal("state changed")
	}

	// canceled upload: the .part goes away
	up, _ = d.Begin(ctx, "gone.bin", "gone.bin.part")
	up.WriteAt([]byte("abc"), 0)
	if err := up.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "gone.bin.part")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(".part left")
	}
}

func TestAgentWrongKeys(t *testing.T) {
	dir := t.TempDir()
	root, _ := os.OpenRoot(dir)
	fs := &fsys{root: root, dir: dir}
	serverKey, clientKey, other := signer(t), signer(t), signer(t)

	// the client knows another server key: wdd cannot sign in
	a, b := pipe(t)
	go serveTunnel(a, clientKey, other.PublicKey(), fs, nil)
	if err := dest.Agents.Serve(b, serverKey, clientKey.PublicKey(), "test"); err == nil {
		t.Fatal("accepted a server with an unknown key")
	}

	// another client claims the key of a paired one
	a, b = pipe(t)
	go serveTunnel(a, other, serverKey.PublicKey(), fs, nil)
	if err := dest.Agents.Serve(b, serverKey, clientKey.PublicKey(), "test"); err == nil {
		t.Fatal("accepted a client with an unknown key")
	}
}

// pipe returns the two ends of a local TCP connection.
func pipe(t *testing.T) (net.Conn, net.Conn) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	res := make(chan net.Conn, 1)
	go func() {
		c, _ := ln.Accept()
		res <- c
	}()
	c, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return c, <-res
}

func TestAgentArchive(t *testing.T) {
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "arc"), 0o755)
	os.MkdirAll(filepath.Join(dir, "A trier"), 0o755)
	os.WriteFile(filepath.Join(dir, "A trier", "f.mkv"), []byte("film"), 0o644)
	d := tunnel(t, dir, signer(t), signer(t))
	ar := d.(dest.Archiver)
	ctx := context.Background()
	st, err := ar.ArchiveStatus(ctx)
	if err != nil || len(st.Archives) != 1 || st.Archives[0] != "arc" {
		t.Fatalf("status %+v %v", st, err)
	}
	n, refused, err := ar.Archive(ctx, []string{"A trier/f.mkv", "A trier/none.mkv"}, "arc")
	if err != nil || n != 1 || len(refused) != 1 {
		t.Fatalf("archive: %d %v %v", n, refused, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err = ar.ArchiveStatus(ctx)
		if err == nil && st.Done == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not archived: %+v %v", st, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "arc", "f.mkv")); err != nil || string(b) != "film" {
		t.Fatalf("archived file: %q %v", b, err)
	}
}

// The server turns unpacking on; an archive it writes is then extracted.
func TestAgentUnpack(t *testing.T) {
	// what the client tells the server
	var mu sync.Mutex
	var told []string
	dest.Agents.OnRequest = func(_, kind string, payload []byte) bool {
		var in struct{ Events []unpack.Event }
		json.Unmarshal(payload, &in)
		mu.Lock()
		for _, e := range in.Events {
			told = append(told, kind+" "+strings.Join(e.Files, ",")+" "+e.State)
		}
		mu.Unlock()
		return true
	}
	defer func() { dest.Agents.OnRequest = nil }()
	dir := t.TempDir()
	d := tunnel(t, dir, signer(t), signer(t))
	ag := d.(*dest.Agent)
	ctx := context.Background()
	if err := ag.SetUnpack(ctx, true); err != nil {
		t.Fatal(err)
	}
	zp := filepath.Join(t.TempDir(), "s.zip")
	makeZip(t, zp, map[string]string{"e1.mkv": "1", "e2.mkv": "2"})
	data, err := os.ReadFile(zp)
	if err != nil {
		t.Fatal(err)
	}
	up, err := d.Begin(ctx, "Show.zip", ".down-123")
	if err != nil {
		t.Fatal(err)
	}
	write(t, up, data)
	if _, err := up.Finish(ctx, false); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := ag.ArchiveStatus(ctx)
		if err == nil && st.Unpack != nil && st.Unpack.Enabled && st.Unpack.Done == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("not extracted: %+v %v", st, err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if got := tree(t, dir); got != "Show/ Show/e1.mkv Show/e2.mkv" {
		t.Errorf("tree %s", got)
	}
	want := "unpack-events@wdd Show.zip waiting|unpack-events@wdd Show.zip running|unpack-events@wdd Show.zip done"
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		mu.Lock()
		got := strings.Join(told, "|")
		mu.Unlock()
		if got == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("told:\n got %s\nwant %s", got, want)
		}
	}
}

// The speed test: the client counts what it receives and keeps nothing.
func TestAgentDiscard(t *testing.T) {
	dir := t.TempDir()
	d := tunnel(t, dir, signer(t), signer(t))
	ds, ok := d.(dest.Discarder)
	if !ok {
		t.Fatal("an agent is a Discarder")
	}
	block := make([]byte, 1<<20)
	n, err := ds.Discard(context.Background(), time.Minute, 5<<20, block)
	if err != nil || n != 5<<20 {
		t.Fatalf("received %d, %v", n, err)
	}
	// the time stops it too
	n, err = ds.Discard(context.Background(), 50*time.Millisecond, 1<<40, block)
	if err != nil || n == 0 || n%(1<<20) != 0 {
		t.Fatalf("received %d, %v", n, err)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 || ents[0].Name() != ".wdd" {
		t.Fatalf("written to the directory: %v", ents)
	}
}

// The tunnel tells the version of the client and its last sign of life;
// the space of an archive is that of its disk.
func TestAgentInfo(t *testing.T) {
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "arc"), 0o755)
	d := tunnel(t, dir, signer(t), signer(t))
	ag := d.(*dest.Agent)
	in, ok := dest.Agents.Online(ag.Fingerprint())
	if !ok || in.Version != version || in.Remote != "test" || in.Beat.Before(in.Since) || time.Since(in.Beat) > time.Minute {
		t.Fatalf("info %+v %v", in, ok)
	}
	// not mounted elsewhere here: the space of the directory
	main := ag.Status(context.Background())
	st := ag.StatusOf(context.Background(), "arc")
	if !st.Online || st.Total <= 0 || st.Total != main.Total {
		t.Fatalf("archive %+v, directory %+v", st, main)
	}
	if st := ag.StatusOf(context.Background(), "../.."); !st.Online || st.Total != main.Total {
		t.Fatalf("outside %+v", st)
	}
}
