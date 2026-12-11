// wdd-client receives the files downloaded by a wdd server, on the machine it
// runs on. It opens a tunnel to the server (no port to open, any address) and
// serves SFTP inside it, confined to one directory.
//
// Settings (environment):
//
//	WDD_URL    address of the wdd server, e.g. https://wdd.example.org
//	WDD_PAIR   pairing code shown by wdd (first start, or to pair again)
//	WDD_DIR    directory receiving the files (default /downloads)
//	WDD_STATE  keys of the client (default <WDD_DIR>/.wdd, hidden from wdd)
//
// A folder at the top of WDD_DIR mounted from elsewhere (another disk, e.g.
// -v /mnt/archive/alice:/downloads/alice) is an archive: wdd can ask the
// client to move files there, which it does in the background.
//
// When wdd turns it on for the destination, the archives received (zip,
// rar, 7z) are extracted once complete, then removed.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

const version = "1.0.1"

type config struct {
	url   string
	pair  string
	dir   string
	state string
}

func main() {
	log.SetFlags(log.LstdFlags)
	cfg := config{
		url:  strings.TrimRight(os.Getenv("WDD_URL"), "/"),
		pair: strings.TrimSpace(os.Getenv("WDD_PAIR")),
		dir:  envOr("WDD_DIR", "/downloads"),
	}
	cfg.state = envOr("WDD_STATE", filepath.Join(cfg.dir, ".wdd"))
	if u, err := url.Parse(cfg.url); err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		fail("WDD_URL must be the address of the wdd server (https://...)")
	}

	root, err := os.OpenRoot(cfg.dir)
	if err != nil {
		fail("directory %s: %v", cfg.dir, err)
	}
	if err := os.MkdirAll(cfg.state, 0o700); err != nil {
		fail("state %s: %v", cfg.state, err)
	}
	hostKey, err := loadKey(filepath.Join(cfg.state, "client_ed25519"))
	if err != nil {
		fail("key: %v", err)
	}
	serverKey, err := paired(cfg, hostKey)
	if err != nil {
		fail("%v", err)
	}

	fs := &fsys{root: root, dir: cfg.dir}
	if rel, err := filepath.Rel(cfg.dir, cfg.state); err == nil && filepath.IsLocal(rel) {
		fs.hidden = filepath.ToSlash(rel)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	log.Printf("wdd-client %s: %s -> %s (key %s)", version, cfg.url, cfg.dir, ssh.FingerprintSHA256(hostKey.PublicKey()))

	arc := newArchiver(fs, cfg.state)
	arc.load()
	if a := arc.archives(); len(a) > 0 {
		log.Printf("archives: %s", strings.Join(a, ", "))
	}
	arcDone := make(chan struct{})
	go func() { arc.run(ctx.Done()); close(arcDone) }()
	defer func() { <-arcDone }()

	unp := newUnpacker(fs, cfg.state)
	unp.load()
	fs.written = unp.written
	arc.unpack = unp
	unpDone := make(chan struct{})
	go func() { unp.run(ctx.Done()); close(unpDone) }()
	go unp.send(ctx.Done())
	defer func() { <-unpDone }()

	wait := time.Second
	for ctx.Err() == nil {
		start := time.Now()
		err := session(ctx, cfg, hostKey, serverKey, fs, arc)
		if ctx.Err() != nil {
			break
		}
		if time.Since(start) > time.Minute {
			wait = time.Second
		}
		var re *refused
		if errors.As(err, &re) {
			wait = 5 * time.Minute
		}
		log.Printf("tunnel closed: %v; again in %s", err, wait)
		select {
		case <-ctx.Done():
		case <-time.After(wait):
		}
		wait = min(wait*2, time.Minute)
	}
	log.Print("stopped")
}

func fail(format string, a ...any) {
	log.Printf("error: "+format, a...)
	// a restart policy would start again at once: slow it down
	time.Sleep(30 * time.Second)
	os.Exit(1)
}

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

// loadKey reads the key of the client, created on first start.
func loadKey(file string) (ssh.Signer, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		blk, err := ssh.MarshalPrivateKey(priv, "wdd-client")
		if err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(blk)
		if err := os.WriteFile(file, b, 0o600); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}

// paired returns the key of the server, pairing first when a new code is
// given.
func paired(cfg config, hostKey ssh.Signer) (ssh.PublicKey, error) {
	keyFile := filepath.Join(cfg.state, "server.pub")
	usedFile := filepath.Join(cfg.state, "pair.used")
	if cfg.pair != "" {
		sum := sha256.Sum256([]byte(cfg.pair))
		used := hex.EncodeToString(sum[:])
		if b, _ := os.ReadFile(usedFile); string(b) != used {
			name, key, err := pair(cfg, hostKey)
			if err != nil {
				return nil, err
			}
			if err := os.WriteFile(keyFile, ssh.MarshalAuthorizedKey(key), 0o600); err != nil {
				return nil, err
			}
			os.WriteFile(usedFile, []byte(used), 0o600)
			log.Printf("paired: destination %q", name)
			return key, nil
		}
	}
	b, err := os.ReadFile(keyFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, errors.New("not paired: start with WDD_PAIR=<code shown by wdd>")
	}
	if err != nil {
		return nil, err
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey(b)
	return key, err
}

func pair(cfg config, hostKey ssh.Signer) (string, ssh.PublicKey, error) {
	body, _ := json.Marshal(map[string]string{
		"code":     cfg.pair,
		"host_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey.PublicKey()))),
	})
	req, _ := http.NewRequest("POST", cfg.url+"/agent/pair", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "wdd-client/"+version)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return "", nil, fmt.Errorf("pairing: %w", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK {
		return "", nil, fmt.Errorf("pairing refused (%s): %s", resp.Status, strings.TrimSpace(string(b)))
	}
	var res struct {
		Name      string `json:"name"`
		ServerKey string `json:"server_key"`
	}
	if err := json.Unmarshal(b, &res); err != nil {
		return "", nil, fmt.Errorf("pairing: %w", err)
	}
	key, _, _, _, err := ssh.ParseAuthorizedKey([]byte(res.ServerKey))
	if err != nil {
		return "", nil, fmt.Errorf("pairing: server key: %w", err)
	}
	return res.Name, key, nil
}

// refused is a tunnel the server does not accept (client unknown).
type refused struct{ msg string }

func (r *refused) Error() string { return r.msg }

// session opens one tunnel and serves it until it closes.
func session(ctx context.Context, cfg config, hostKey ssh.Signer, serverKey ssh.PublicKey, fs *fsys, arc *archiver) error {
	h := http.Header{}
	h.Set("X-Wdd-Agent", ssh.FingerprintSHA256(hostKey.PublicKey()))
	h.Set("User-Agent", "wdd-client/"+version)
	dctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	c, resp, err := websocket.Dial(dctx, cfg.url+"/agent", &websocket.DialOptions{HTTPHeader: h})
	cancel()
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusForbidden {
			return &refused{"server refuses this client (removed from wdd?): pair it again with a new WDD_PAIR"}
		}
		return err
	}
	nc := websocket.NetConn(ctx, c, websocket.MessageBinary)
	defer nc.Close()
	return serveTunnel(nc, hostKey, serverKey, fs, arc)
}

// serveTunnel runs the SSH server of the client over an open tunnel.
func serveTunnel(nc net.Conn, hostKey ssh.Signer, serverKey ssh.PublicKey, fs *fsys, arc *archiver) error {
	conf := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			if bytes.Equal(key.Marshal(), serverKey.Marshal()) {
				return &ssh.Permissions{}, nil
			}
			return nil, errors.New("unknown key")
		},
		ServerVersion: "SSH-2.0-wdd-client_" + version,
	}
	conf.AddHostKey(hostKey)
	nc.SetDeadline(time.Now().Add(30 * time.Second))
	sc, chans, reqs, err := ssh.NewServerConn(nc, conf)
	if err != nil {
		return fmt.Errorf("ssh: %w", err)
	}
	nc.SetDeadline(time.Time{})
	log.Print("connected")
	if arc != nil && arc.unpack != nil {
		arc.unpack.connected(sc)
		defer arc.unpack.connected(nil)
	}
	go serveRequests(reqs, arc)
	done := make(chan struct{})
	defer close(done)
	go keepalive(sc, done)
	for nch := range chans {
		go serveChannel(nch, fs)
	}
	return sc.Wait()
}

// serveRequests answers the global requests of the server: archiving and
// unpacking, the others are refused.
func serveRequests(reqs <-chan *ssh.Request, arc *archiver) {
	for req := range reqs {
		var reply []byte
		ok := false
		if arc != nil {
			reply, ok = arc.archiveRequest(req.Type, req.Payload)
			if !ok && arc.unpack != nil {
				reply, ok = arc.unpack.unpackRequest(req.Type, req.Payload)
			}
		}
		if req.WantReply {
			req.Reply(ok, reply)
		}
	}
}

// keepalive closes a tunnel that stops answering.
func keepalive(c ssh.Conn, done <-chan struct{}) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		res := make(chan error, 1)
		go func() {
			_, _, err := c.SendRequest("keepalive@openssh.com", true, nil)
			res <- err
		}()
		select {
		case err := <-res:
			if err != nil {
				c.Close()
				return
			}
		case <-time.After(30 * time.Second):
			c.Close()
			return
		case <-done:
			return
		}
	}
}

// serveChannel accepts the SFTP subsystem, and the speed tests.
func serveChannel(nch ssh.NewChannel, fs *fsys) {
	if nch.ChannelType() == discardChannel {
		serveDiscard(nch)
		return
	}
	if nch.ChannelType() != "session" {
		nch.Reject(ssh.UnknownChannelType, "sessions only")
		return
	}
	ch, reqs, err := nch.Accept()
	if err != nil {
		return
	}
	for req := range reqs {
		ok := req.Type == "subsystem" && len(req.Payload) > 4 && string(req.Payload[4:]) == "sftp"
		req.Reply(ok, nil)
		if !ok {
			continue
		}
		go func() {
			srv := sftp.NewRequestServer(ch, fs.handlers())
			if err := srv.Serve(); err != nil && !errors.Is(err, io.EOF) {
				log.Printf("sftp: %v", err)
			}
			srv.Close()
			ch.Close()
		}()
	}
}

// discardChannel is the speed test of the server: what it sends is read
// and thrown away, nothing touches the disk.
const discardChannel = "discard@wdd"

// serveDiscard reads the channel to its end, then answers the number of
// bytes received (8 bytes, big endian).
func serveDiscard(nch ssh.NewChannel) {
	ch, reqs, err := nch.Accept()
	if err != nil {
		return
	}
	defer ch.Close()
	go ssh.DiscardRequests(reqs)
	n, err := io.Copy(io.Discard, ch)
	if err != nil {
		return
	}
	var b [8]byte
	binary.BigEndian.PutUint64(b[:], uint64(n))
	ch.Write(b[:])
	ch.CloseWrite()
}
