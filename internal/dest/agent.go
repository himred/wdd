package dest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
)

// A wdd-client receives files on its own machine. It opens a tunnel to wdd
// (so nothing has to be opened on its side) and runs an SSH server with SFTP
// inside it; wdd is the SSH client. Each side knows the key of the other
// from the pairing.

// AgentConfig is the JSON config of a wdd-client destination.
type AgentConfig struct {
	// HostKey is the public key of the client (authorized_keys format),
	// recorded at pairing.
	HostKey string `json:"host_key"`
}

// PublicKey parses the client key.
func (c *AgentConfig) PublicKey() (ssh.PublicKey, error) {
	if c.HostKey == "" {
		return nil, errors.New("agent: host_key missing")
	}
	k, _, _, _, err := ssh.ParseAuthorizedKey([]byte(c.HostKey))
	if err != nil {
		return nil, fmt.Errorf("agent: host_key: %w", err)
	}
	return k, nil
}

// ErrOffline is returned while the client of a destination is not connected.
var ErrOffline = errors.New("client offline")

// AgentHub keeps the tunnels of the connected clients, by key fingerprint.
type AgentHub struct {
	mu    sync.Mutex
	conns map[string]*agentConn
	// OnChange is called when a client connects or disconnects.
	OnChange func(fingerprint string, online bool)
	// OnRequest answers the requests a client sends (kind ends in "@wdd");
	// the others are refused.
	OnRequest func(fingerprint, kind string, payload []byte) bool
}

type agentConn struct {
	ssh     *ssh.Client
	since   time.Time
	remote  string
	version string
	// beat: the last answer to a liveness check, in rtt (under the lock of
	// the hub)
	beat time.Time
	rtt  time.Duration
}

// AgentInfo describes the tunnel of a connected client.
type AgentInfo struct {
	Since   time.Time
	Remote  string
	Version string
	// Beat is the last answer to a liveness check (Since before the first),
	// RTT its round trip
	Beat time.Time
	RTT  time.Duration
}

// Agents is the hub used by the agent destinations.
var Agents = &AgentHub{conns: map[string]*agentConn{}}

// keepaliveEvery is the interval of the liveness checks of a tunnel.
var keepaliveEvery = 30 * time.Second

// Serve runs the SSH client over a tunnel opened by the client whose key is
// want, signing in with signer. It returns when the tunnel closes; a new
// tunnel of the same client replaces the previous one.
func (h *AgentHub) Serve(nc net.Conn, signer ssh.Signer, want ssh.PublicKey, remote string) error {
	fp := ssh.FingerprintSHA256(want)
	conf := &ssh.ClientConfig{
		User: "wdd",
		Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)},
		HostKeyCallback: func(_ string, _ net.Addr, key ssh.PublicKey) error {
			if bytes.Equal(key.Marshal(), want.Marshal()) {
				return nil
			}
			return fmt.Errorf("agent: unexpected key %s", ssh.FingerprintSHA256(key))
		},
		HostKeyAlgorithms: []string{want.Type()},
		Timeout:           20 * time.Second,
	}
	nc.SetDeadline(time.Now().Add(30 * time.Second))
	cc, chans, reqs, err := ssh.NewClientConn(nc, "wdd-client", conf)
	if err != nil {
		nc.Close()
		return fmt.Errorf("agent ssh: %w", err)
	}
	nc.SetDeadline(time.Time{})
	now := time.Now()
	c := &agentConn{ssh: ssh.NewClient(cc, chans, h.requests(fp, reqs)), since: now, remote: remote, beat: now,
		version: strings.TrimPrefix(string(cc.ServerVersion()), "SSH-2.0-wdd-client_")}

	h.mu.Lock()
	old := h.conns[fp]
	h.conns[fp] = c
	h.mu.Unlock()
	if old != nil {
		old.ssh.Close()
	}
	if h.OnChange != nil {
		h.OnChange(fp, true)
	}

	done := make(chan struct{})
	go keepalive(c.ssh, done, func(rtt time.Duration) {
		h.mu.Lock()
		c.beat, c.rtt = time.Now(), rtt
		h.mu.Unlock()
	})
	err = c.ssh.Wait()
	close(done)

	h.mu.Lock()
	current := h.conns[fp] == c
	if current {
		delete(h.conns, fp)
	}
	h.mu.Unlock()
	if current && h.OnChange != nil {
		h.OnChange(fp, false)
	}
	return err
}

// requests answers the requests of the client that are for wdd, and passes
// the others on to the SSH client, which refuses them.
func (h *AgentHub) requests(fp string, in <-chan *ssh.Request) <-chan *ssh.Request {
	out := make(chan *ssh.Request)
	go func() {
		defer close(out)
		for r := range in {
			if !strings.HasSuffix(r.Type, "@wdd") {
				out <- r
				continue
			}
			ok := h.OnRequest != nil && h.OnRequest(fp, r.Type, r.Payload)
			if r.WantReply {
				r.Reply(ok, nil)
			}
		}
	}()
	return out
}

// keepalive closes a tunnel that stops answering; alive gets the round trip
// of each answer.
func keepalive(c ssh.Conn, done <-chan struct{}, alive func(time.Duration)) {
	t := time.NewTicker(keepaliveEvery)
	defer t.Stop()
	for {
		select {
		case <-done:
			return
		case <-t.C:
		}
		res := make(chan error, 1)
		sent := time.Now()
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
			alive(time.Since(sent))
		case <-time.After(keepaliveEvery):
			c.Close()
			return
		case <-done:
			return
		}
	}
}

func (h *AgentHub) client(fp string) *ssh.Client {
	h.mu.Lock()
	defer h.mu.Unlock()
	if c := h.conns[fp]; c != nil {
		return c.ssh
	}
	return nil
}

// Online describes the tunnel of a client; false when it is not connected.
func (h *AgentHub) Online(fp string) (AgentInfo, bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	c := h.conns[fp]
	if c == nil {
		return AgentInfo{}, false
	}
	return AgentInfo{Since: c.since, Remote: c.remote, Version: c.version, Beat: c.beat, RTT: c.rtt}, true
}

// Drop closes the tunnel of a client.
func (h *AgentHub) Drop(fp string) {
	if c := h.client(fp); c != nil {
		c.Close()
	}
}

// CloseAll closes every tunnel.
func (h *AgentHub) CloseAll() {
	h.mu.Lock()
	cs := make([]*agentConn, 0, len(h.conns))
	for _, c := range h.conns {
		cs = append(cs, c)
	}
	h.mu.Unlock()
	for _, c := range cs {
		c.ssh.Close()
	}
}

// Agent is a destination served by a wdd-client. Paths are relative to the
// directory the client exposes.
type Agent struct {
	fp  string
	hub *AgentHub
}

// Fingerprint is the fingerprint of the client key.
func (a *Agent) Fingerprint() string { return a.fp }

func (a *Agent) Ready() error {
	if a.hub.client(a.fp) == nil {
		return ErrOffline
	}
	return nil
}

func (a *Agent) open() (*sftp.Client, error) {
	sc := a.hub.client(a.fp)
	if sc == nil {
		return nil, ErrOffline
	}
	cl, err := sftp.NewClient(sc, sftp.UseConcurrentWrites(true), sftp.MaxConcurrentRequestsPerFile(64))
	if err != nil {
		return nil, fmt.Errorf("agent sftp: %w", err)
	}
	return cl, nil
}

func (a *Agent) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	cl, err := a.open()
	if err != nil {
		return nil, err
	}
	// the tunnel is shared: only the SFTP session closes with the upload
	return begin(nil, cl, "/", name, tmp)
}

func (a *Agent) Stat(ctx context.Context, name string) (Entry, error) {
	cl, err := a.open()
	if err != nil {
		return Entry{}, err
	}
	defer cl.Close()
	return stat(cl, "/", name)
}

func (a *Agent) Status(ctx context.Context) Status {
	return a.statusIn(ctx, "/")
}

// StatusOf gives the free space of a folder at the top of the directory,
// an archive on its own disk (a client from 0.3.6; an older one answers for
// its directory).
func (a *Agent) StatusOf(ctx context.Context, dir string) Status {
	return a.statusIn(ctx, path.Join("/", path.Clean("/"+dir)))
}

// ErrNoAnswer: the client did not answer in time.
var ErrNoAnswer = errors.New("no answer")

// statusIn reads the free space of a folder, given up when ctx ends: the
// SSH session is then closed, which also ends the reading left waiting, so
// a client that hangs keeps nothing open.
func (a *Agent) statusIn(ctx context.Context, dir string) Status {
	sc := a.hub.client(a.fp)
	if sc == nil {
		return Status{Error: ErrOffline.Error()}
	}
	var mu sync.Mutex
	var sess *ssh.Session
	gaveUp := false
	done := make(chan Status, 1)
	go func() {
		s, err := sc.NewSession()
		if err != nil {
			done <- Status{Error: fmt.Sprintf("agent sftp: %v", err)}
			return
		}
		defer s.Close()
		mu.Lock()
		sess = s
		quit := gaveUp
		mu.Unlock()
		if quit {
			return
		}
		cl, err := sftpOver(s)
		if err != nil {
			done <- Status{Error: fmt.Sprintf("agent sftp: %v", err)}
			return
		}
		defer cl.Close()
		done <- status(cl, dir)
	}()
	select {
	case st := <-done:
		return st
	case <-ctx.Done():
		mu.Lock()
		gaveUp = true
		s := sess
		mu.Unlock()
		if s != nil {
			s.Close()
		}
		return Status{Error: ErrNoAnswer.Error()}
	}
}

// sftpOver starts SFTP in a session of the tunnel.
func sftpOver(s *ssh.Session) (*sftp.Client, error) {
	w, err := s.StdinPipe()
	if err != nil {
		return nil, err
	}
	r, err := s.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := s.RequestSubsystem("sftp"); err != nil {
		return nil, err
	}
	return sftp.NewClientPipe(r, w)
}

func (a *Agent) Remove(ctx context.Context, name string) error {
	cl, err := a.open()
	if err != nil {
		return err
	}
	defer cl.Close()
	return remove(cl, "/", name)
}

func (a *Agent) List(ctx context.Context, dir string) ([]Entry, error) {
	cl, err := a.open()
	if err != nil {
		return nil, err
	}
	defer cl.Close()
	return list(cl, "/", dir)
}
