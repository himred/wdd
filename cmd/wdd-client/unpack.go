package main

import (
	"encoding/json"
	"path/filepath"
	"sync"

	"github.com/himred/wdd/internal/unpack"
	"golang.org/x/crypto/ssh"
)

// Unpacking: once the server has written an archive, the client extracts
// it (internal/unpack). The admin turns it on per destination; the server
// tells the client at each connection, the client keeps it. What becomes of
// each archive goes back to the server, shown on the jobs that wrote it.

// tempPrefix starts the names of the files the server is writing: renamed
// from one, a file is complete.
const tempPrefix = ".down-"

// maxOutbox bounds the events kept while the server is away.
const maxOutbox = 500

type unpacker struct {
	*unpack.Unpacker

	// the events for the server, sent while connected
	outMu  sync.Mutex
	outbox []unpack.Event
	conn   ssh.Conn
	flush  chan struct{}
}

func newUnpacker(f *fsys, stateDir string) *unpacker {
	u := &unpacker{flush: make(chan struct{}, 1)}
	u.Unpacker = unpack.New(f.root, f.dir, filepath.Join(stateDir, "unpack.json"), u.tell)
	return u
}

// tell queues an event for the server; the outbox has its own lock.
func (u *unpacker) tell(e unpack.Event) {
	u.outMu.Lock()
	u.outbox = append(u.outbox, e)
	if len(u.outbox) > maxOutbox {
		u.outbox = u.outbox[len(u.outbox)-maxOutbox:]
	}
	u.outMu.Unlock()
	select {
	case u.flush <- struct{}{}:
	default:
	}
}

// connected gives the tunnel to the server (nil once closed): the events
// waiting are sent.
func (u *unpacker) connected(c ssh.Conn) {
	u.outMu.Lock()
	u.conn = c
	u.outMu.Unlock()
	select {
	case u.flush <- struct{}{}:
	default:
	}
}

// send gives the events to the server, until stop closes. A server too old
// to know them drops them; a closed tunnel keeps them for the next one.
func (u *unpacker) send(stop <-chan struct{}) {
	for {
		select {
		case <-stop:
			return
		case <-u.flush:
		}
		for {
			u.outMu.Lock()
			c, batch := u.conn, append([]unpack.Event{}, u.outbox[:min(len(u.outbox), 50)]...)
			u.outMu.Unlock()
			if c == nil || len(batch) == 0 {
				break
			}
			b, _ := json.Marshal(map[string]any{"events": batch})
			if _, _, err := c.SendRequest("unpack-events@wdd", true, b); err != nil {
				break
			}
			u.outMu.Lock()
			u.outbox = u.outbox[min(len(batch), len(u.outbox)):]
			u.outMu.Unlock()
		}
	}
}

// unpackRequest answers "unpack@wdd": {"enabled": bool}; false for any other
// request.
func (u *unpacker) unpackRequest(kind string, payload []byte) (reply []byte, ok bool) {
	if kind != "unpack@wdd" {
		return nil, false
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if json.Unmarshal(payload, &in) == nil && in.Enabled != nil {
		u.SetEnabled(*in.Enabled)
	}
	b, _ := json.Marshal(u.Status())
	return b, true
}
