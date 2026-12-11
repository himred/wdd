package dest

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
	"testing"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// sshServer serves SFTP on a local port, for the password "pw" or the key
// allowed; it returns its address and the fingerprint of its key.
func sshServer(t *testing.T, allowed ssh.PublicKey) (string, int, string) {
	_, hk, _ := ed25519.GenerateKey(rand.Reader)
	signer, _ := ssh.NewSignerFromKey(hk)
	conf := &ssh.ServerConfig{
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if string(pw) == "pw" {
				return nil, nil
			}
			return nil, errors.New("bad password")
		},
		PublicKeyCallback: func(_ ssh.ConnMetadata, k ssh.PublicKey) (*ssh.Permissions, error) {
			if allowed != nil && bytes.Equal(k.Marshal(), allowed.Marshal()) {
				return nil, nil
			}
			return nil, errors.New("bad key")
		},
	}
	conf.AddHostKey(signer)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			nc, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				_, chans, reqs, err := ssh.NewServerConn(nc, conf)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nch := range chans {
					ch, in, err := nch.Accept()
					if err != nil {
						continue
					}
					go func() {
						for req := range in {
							ok := req.Type == "subsystem" && string(req.Payload[4:]) == "sftp"
							req.Reply(ok, nil)
							if ok {
								srv, _ := sftp.NewServer(ch)
								srv.Serve()
								ch.Close()
							}
						}
					}()
				}
			}()
		}
	}()
	addr := ln.Addr().(*net.TCPAddr)
	return addr.IP.String(), addr.Port, ssh.FingerprintSHA256(signer.PublicKey())
}

func TestSFTPSetup(t *testing.T) {
	ctx := context.Background()
	priv, pub, err := NewSSHKey("wdd@test")
	if err != nil {
		t.Fatal(err)
	}
	allowed, _, _, _, err := ssh.ParseAuthorizedKey([]byte(pub))
	if err != nil {
		t.Fatal(err)
	}
	host, port, fp := sshServer(t, allowed)
	dir := filepath.Join(t.TempDir(), "in")

	got, err := SFTPHostKey(ctx, SFTPConfig{Host: host, Port: port})
	if err != nil || got != fp {
		t.Fatalf("host key %q %v, want %q", got, err, fp)
	}

	// by key: the directory is made, the test file removed
	c := SFTPConfig{Host: host, Port: port, User: "u", Dir: dir, PrivateKey: priv, HostKeys: []string{fp}}
	if err := SFTPCheck(ctx, c); err != nil {
		t.Fatal(err)
	}
	if ents, err := os.ReadDir(dir); err != nil || len(ents) != 0 {
		t.Fatalf("dir %v %v", ents, err)
	}
	// by password
	c2 := SFTPConfig{Host: host, Port: port, User: "u", Dir: dir, Password: "pw", HostKeys: []string{fp}}
	if err := SFTPCheck(ctx, c2); err != nil {
		t.Fatal(err)
	}
	c2.Password = "no"
	if err := SFTPCheck(ctx, c2); err == nil {
		t.Fatal("bad password accepted")
	}
	// another server key: refused before logging in
	c.HostKeys = []string{"SHA256:other"}
	var he *HostKeyError
	if err := SFTPCheck(ctx, c); !errors.As(err, &he) || he.Fingerprint != fp {
		t.Fatalf("other host key: %v", err)
	}

	// the pages see neither the password nor the private key
	pc := SFTPConfig{Host: host, Port: port, User: "u", Dir: dir, PrivateKey: priv, Password: "pw"}.Public()
	if _, ok := pc["password"]; ok {
		t.Fatal("password shown")
	}
	if _, ok := pc["private_key"]; ok {
		t.Fatal("private key shown")
	}
	pc = SFTPConfig{Host: host, User: "u", Dir: dir, PrivateKey: priv}.Public()
	if pc["public_key"] == "" || pc["auth"] != "key" {
		t.Fatalf("public %v", pc)
	}

	// a destination built from the config writes files
	d, err := New(KindSFTP, mustJSON(t, SFTPConfig{Host: host, Port: port, User: "u", Dir: dir, PrivateKey: priv, HostKeys: []string{fp}}))
	if err != nil {
		t.Fatal(err)
	}
	if st := d.(*SFTP).Status(ctx); !st.Online {
		t.Fatalf("status %+v", st)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
