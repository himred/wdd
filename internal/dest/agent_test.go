package dest

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"io"
	"net"
	"testing"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// testAgent connects a client whose sessions are given to serve.
func testAgent(t *testing.T, serve func(ssh.Channel)) (*Agent, *AgentHub) {
	t.Helper()
	_, hostPriv, _ := ed25519.GenerateKey(rand.Reader)
	hostKey, err := ssh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	_, wddPriv, _ := ed25519.GenerateKey(rand.Reader)
	wddKey, err := ssh.NewSignerFromKey(wddPriv)
	if err != nil {
		t.Fatal(err)
	}
	// a real socket: both sides of a handshake write at once
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	cli, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	srv, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		conf := &ssh.ServerConfig{
			PublicKeyCallback: func(ssh.ConnMetadata, ssh.PublicKey) (*ssh.Permissions, error) { return nil, nil },
			ServerVersion:     "SSH-2.0-wdd-client_0.3.6",
		}
		conf.AddHostKey(hostKey)
		_, chans, reqs, err := ssh.NewServerConn(srv, conf)
		if err != nil {
			return
		}
		go ssh.DiscardRequests(reqs)
		for nc := range chans {
			ch, chReqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				for r := range chReqs {
					r.Reply(r.Type == "subsystem", nil)
				}
			}()
			go serve(ch)
		}
	}()

	hub := &AgentHub{conns: map[string]*agentConn{}}
	serveErr := make(chan error, 1)
	go func() { serveErr <- hub.Serve(cli, wddKey, hostKey.PublicKey(), "test") }()
	fp := ssh.FingerprintSHA256(hostKey.PublicKey())
	for i := 0; hub.client(fp) == nil; i++ {
		if i > 200 {
			t.Fatal("tunnel not up", <-serveErr)
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Cleanup(hub.CloseAll)
	return &Agent{fp: fp, hub: hub}, hub
}

// TestStatusAnswer: the free space read through the tunnel.
func TestStatusAnswer(t *testing.T) {
	a, _ := testAgent(t, func(ch ssh.Channel) {
		s, err := sftp.NewServer(ch, sftp.WithServerWorkingDirectory(t.TempDir()))
		if err != nil {
			return
		}
		s.Serve()
		s.Close()
	})
	st := a.Status(context.Background())
	if st.Error != "" || !st.Online || st.Total <= 0 {
		t.Fatalf("status %+v", st)
	}
	if st := a.StatusOf(context.Background(), "x"); !st.Online {
		t.Fatalf("status of a folder %+v", st)
	}
}

// TestStatusNoAnswer: a client whose SFTP never answers gives "no answer"
// once the context ends, and its session is closed.
func TestStatusNoAnswer(t *testing.T) {
	closed := make(chan struct{})
	a, _ := testAgent(t, func(ch ssh.Channel) {
		// the subsystem starts, then nothing ever answers
		io.Copy(io.Discard, ch)
		close(closed)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	start := time.Now()
	st := a.Status(ctx)
	if st.Error != ErrNoAnswer.Error() {
		t.Fatalf("status %+v, want %q", st, ErrNoAnswer)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("answered after %v", d)
	}
	select {
	case <-closed:
	case <-time.After(3 * time.Second):
		t.Fatal("the session of the client stays open")
	}
}
