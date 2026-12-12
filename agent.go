package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"golang.org/x/crypto/ssh"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/store"
)

// Pairing of a wdd-client: the interface asks for a code, the client sends it
// with its public key and gets the key of wdd back. Then the client opens its
// tunnel on /agent, identified by the fingerprint of its key, which the SSH
// handshake inside the tunnel proves. A code has no expiry: it waits for its
// client, shown as pending, until it is used or the admin deletes it. Wrong
// codes are tried one at a time and slowed down.

const (
	pairAlphabet  = "ABCDEFGHJKMNPQRSTUVWXYZ23456789" // no 0/O, 1/I/L
	agentHeader   = "X-Wdd-Agent"
	maxPairingLen = 64 << 10
)

// loadAgentKey reads the key wdd signs in to the clients with, created on
// first use.
func loadAgentKey(file string) (ssh.Signer, error) {
	b, err := os.ReadFile(file)
	if errors.Is(err, os.ErrNotExist) {
		_, priv, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			return nil, err
		}
		blk, err := ssh.MarshalPrivateKey(priv, "wdd")
		if err != nil {
			return nil, err
		}
		b = pem.EncodeToMemory(blk)
		if err := os.WriteFile(file, b, 0o600); err != nil {
			return nil, err
		}
		log.Printf("agent key created: %s", file)
	} else if err != nil {
		return nil, err
	}
	return ssh.ParsePrivateKey(b)
}

func newPairCode() string {
	b := make([]byte, 8)
	rand.Read(b)
	for i := range b {
		b[i] = pairAlphabet[int(b[i])%len(pairAlphabet)]
	}
	return string(b[:4]) + "-" + string(b[4:])
}

func hashPairCode(code string) string {
	c := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	h := sha256.Sum256([]byte(c))
	return hex.EncodeToString(h[:])
}

// handleNewPairing makes a pairing code for a new client.
func (a *app) handleNewPairing(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		destLimits
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"name", "max_jobs", "rate_limit"}`})
		return
	}
	if msg := req.check(); msg != "" {
		writeJSON(w, http.StatusBadRequest, apiError{msg})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 64 {
		writeJSON(w, http.StatusBadRequest, apiError{"name: 1 to 64 characters"})
		return
	}
	if free, err := a.db.DestinationNameFree(r.Context(), a.admin.ID, req.Name); err != nil {
		serverError(w, err)
		return
	} else if !free {
		writeJSON(w, http.StatusConflict, apiError{"a destination already has this name"})
		return
	}
	if free, err := a.db.PairingNameFree(r.Context(), a.admin.ID, req.Name); err != nil {
		serverError(w, err)
		return
	} else if !free {
		writeJSON(w, http.StatusConflict, apiError{"a client waiting for its pairing already has this name"})
		return
	}
	code := newPairCode()
	p := &store.Pairing{UserID: a.admin.ID, Name: req.Name, MaxJobs: req.MaxJobs, RateLimit: req.RateLimit}
	if err := a.db.AddPairing(r.Context(), hashPairCode(code), p); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("pairing %d made by %s for %q", p.ID, me(r).Name, p.Name)
	a.events.publish("destinations", map[string]int64{"pairing": p.ID})
	writeJSON(w, http.StatusCreated, map[string]any{"id": p.ID, "code": code})
}

// handlePairings lists the clients given a code that have not used it yet.
func (a *app) handlePairings(w http.ResponseWriter, r *http.Request) {
	ps, err := a.db.Pairings(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ps)
}

// handleDeletePairing drops a pending client: its code pairs nothing anymore.
func (a *app) handleDeletePairing(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return
	}
	pairMu.Lock()
	err = a.db.DeletePairing(r.Context(), id)
	pairMu.Unlock()
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{"no such pairing (the client may have used it)"})
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("pairing %d deleted", id)
	a.events.publish("destinations", map[string]int64{"pairing": id})
	w.WriteHeader(http.StatusNoContent)
}

// pairMu makes the pairing attempts one at a time, failures slowed down.
var pairMu sync.Mutex

// handlePair is called by a client with its code and its public key.
func (a *app) handlePair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code    string `json:"code"`
		HostKey string `json:"host_key"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPairingLen)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	cfg := dest.AgentConfig{HostKey: strings.TrimSpace(req.HostKey)}
	key, err := cfg.PublicKey()
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	cfg.HostKey = strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))

	pairMu.Lock()
	defer pairMu.Unlock()
	p, err := a.db.TakePairing(r.Context(), hashPairCode(req.Code))
	if errors.Is(err, store.ErrNotFound) {
		time.Sleep(2 * time.Second)
		http.Error(w, "unknown pairing code (used, or deleted by the admin)", http.StatusForbidden)
		return
	}
	if err != nil {
		serverError(w, err)
		return
	}

	// a client paired again keeps its destination
	if d, _ := a.agentByFingerprint(r.Context(), ssh.FingerprintSHA256(key)); d != nil {
		log.Printf("agent %q paired again", d.Name)
		a.writePairResult(w, d.Name)
		return
	}
	name := p.Name
	for i := 2; ; i++ {
		free, err := a.db.DestinationNameFree(r.Context(), p.UserID, name)
		if err != nil {
			serverError(w, err)
			return
		}
		if free {
			break
		}
		name = fmt.Sprintf("%s (%d)", p.Name, i)
	}
	raw, _ := json.Marshal(cfg)
	d := &store.Destination{UserID: p.UserID, Name: name, Kind: "agent", Config: raw, MaxJobs: p.MaxJobs, RateLimit: p.RateLimit,
		// told to the client at its first connection
		Unpack: true}
	if err := a.db.AddDestination(r.Context(), d); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("agent %q paired (%s)", name, ssh.FingerprintSHA256(key))
	a.events.publish("destinations", map[string]int64{"id": d.ID})
	a.writePairResult(w, name)
}

func (a *app) writePairResult(w http.ResponseWriter, name string) {
	writeJSON(w, http.StatusOK, map[string]string{
		"name":       name,
		"server_key": strings.TrimSpace(string(ssh.MarshalAuthorizedKey(a.agentKey.PublicKey()))),
	})
}

// agentByFingerprint finds the agent destination of a client key.
func (a *app) agentByFingerprint(ctx context.Context, fp string) (*store.Destination, ssh.PublicKey) {
	ds, err := a.db.DestinationsByKind(ctx, "agent")
	if err != nil {
		return nil, nil
	}
	for _, d := range ds {
		var c dest.AgentConfig
		if json.Unmarshal(d.Config, &c) != nil {
			continue
		}
		if k, err := c.PublicKey(); err == nil && ssh.FingerprintSHA256(k) == fp {
			return d, k
		}
	}
	return nil, nil
}

// handleAgent takes the tunnel of a paired client.
func (a *app) handleAgent(w http.ResponseWriter, r *http.Request) {
	fp := r.Header.Get(agentHeader)
	d, key := a.agentByFingerprint(r.Context(), fp)
	if d == nil {
		time.Sleep(2 * time.Second)
		http.Error(w, "unknown client: pair it again", http.StatusForbidden)
		return
	}
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	remote := r.Header.Get("X-Real-IP")
	if remote == "" {
		remote = r.RemoteAddr
	}
	nc := websocket.NetConn(r.Context(), c, websocket.MessageBinary)
	log.Printf("agent %q connected from %s", d.Name, remote)
	err = dest.Agents.Serve(nc, a.agentKey, key, remote)
	log.Printf("agent %q disconnected: %v", d.Name, err)
}

// agentRequest answers the requests of a client: "unpack-events@wdd", what
// becomes of the archives it extracts, shown on the jobs that wrote them.
func (a *app) agentRequest(fp, kind string, payload []byte) bool {
	if kind != "unpack-events@wdd" {
		return false
	}
	var in struct {
		Events []struct {
			Files []string `json:"files"`
			State string   `json:"state"`
			Error string   `json:"error"`
		} `json:"events"`
	}
	if json.Unmarshal(payload, &in) != nil || len(in.Events) > 100 {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, _ := a.agentByFingerprint(ctx, fp)
	if d == nil {
		return false
	}
	changed := map[int64]bool{}
	for _, ev := range in.Events {
		if !slices.Contains(store.UnpackStates, ev.State) || len(ev.Files) > 1000 {
			continue
		}
		msg := ev.Error
		if len(msg) > 300 {
			msg = msg[:300]
		}
		ids, err := a.db.SetUnpack(ctx, d.ID, ev.Files, ev.State, msg)
		if err != nil {
			log.Printf("agent %q: unpack: %v", d.Name, err)
			return false
		}
		for _, id := range ids {
			changed[id] = true
		}
	}
	for id := range changed {
		a.notify(id)
	}
	return true
}

// agentChanged follows the connections of the clients: jobs waiting for a
// client start when it connects.
func (a *app) agentChanged(fp string, online bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	d, _ := a.agentByFingerprint(ctx, fp)
	if d == nil {
		return
	}
	a.events.publish("destinations", map[string]any{"id": d.ID, "online": online})
	if !online {
		return
	}
	go a.pushUnpack(d)
	ids, err := a.db.WakePostponed(ctx, "offline")
	if err != nil {
		log.Printf("wake jobs: %v", err)
		return
	}
	for _, id := range ids {
		a.notify(id)
	}
	a.engine.Wake()
}
