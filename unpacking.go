package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/unpack"
)

// The local destinations that extract the archives: the server does it as a
// wdd-client does, with the same code (internal/unpack), one unpacker per
// destination. What becomes of each archive is shown on the jobs that wrote
// it.

type localUnpacker struct {
	u    *unpack.Unpacker
	root *os.Root
	dir  string
	stop chan struct{}
	done chan struct{}
}

// unpackEvent is an event of the unpacker of a destination.
type unpackEvent struct {
	destID int64
	dir    string
	ev     unpack.Event
}

type unpackers struct {
	mu     sync.Mutex
	byID   map[int64]*localUnpacker
	dir    string // their state files
	events chan unpackEvent
}

func newUnpackers(stateDir string) *unpackers {
	return &unpackers{byID: map[int64]*localUnpacker{}, dir: filepath.Join(stateDir, "unpack"),
		events: make(chan unpackEvent, 1000)}
}

func (p *unpackers) stateFile(id int64) string {
	return filepath.Join(p.dir, fmt.Sprintf("local-%d.json", id))
}

// syncUnpack starts the unpackers of the local destinations that extract
// and stops the others; a destination gone loses its state.
func (a *app) syncUnpack(ctx context.Context) {
	ds, err := a.db.DestinationsByKind(ctx, dest.KindLocal)
	if err != nil {
		log.Printf("unpack: %v", err)
		return
	}
	p := a.unpack
	p.mu.Lock()
	defer p.mu.Unlock()
	want := map[int64]*store.Destination{}
	for _, d := range ds {
		if d.Unpack {
			want[d.ID] = d
		}
	}
	for id, lu := range p.byID {
		if want[id] != nil {
			continue
		}
		// off: the archives waiting stay as they are
		lu.u.SetEnabled(false)
		close(lu.stop)
		<-lu.done
		lu.root.Close()
		delete(p.byID, id)
	}
	for id, d := range want {
		if p.byID[id] != nil {
			continue
		}
		dst, err := dest.New(d.Kind, d.Config)
		l, ok := dst.(*dest.Local)
		if err != nil || !ok {
			continue
		}
		root, err := l.OpenRoot()
		if err != nil {
			log.Printf("destination %q: unpack: %v", d.Name, err)
			continue
		}
		if err := os.MkdirAll(p.dir, 0o700); err != nil {
			root.Close()
			log.Printf("unpack: %v", err)
			continue
		}
		lu := &localUnpacker{root: root, dir: l.Dir(), stop: make(chan struct{}), done: make(chan struct{})}
		id, dir := d.ID, l.Dir()
		lu.u = unpack.New(root, dir, p.stateFile(id), func(ev unpack.Event) {
			select {
			case p.events <- unpackEvent{destID: id, dir: dir, ev: ev}:
			default:
				log.Printf("unpack: too many events, one lost")
			}
		})
		lu.u.Load()
		lu.u.SetEnabled(true)
		go func() { lu.u.Run(lu.stop); close(lu.done) }()
		p.byID[id] = lu
	}
	// the state of a destination gone
	ents, _ := os.ReadDir(p.dir)
	for _, e := range ents {
		var id int64
		if _, err := fmt.Sscanf(e.Name(), "local-%d.json", &id); err != nil || p.byID[id] != nil {
			continue
		}
		if !destListed(ds, id) {
			os.Remove(filepath.Join(p.dir, e.Name()))
		}
	}
}

func destListed(ds []*store.Destination, id int64) bool {
	for _, d := range ds {
		if d.ID == id {
			return true
		}
	}
	return false
}

// stopUnpack stops every unpacker, at the end: an extraction cut short
// starts again at the next start.
func (a *app) stopUnpack() {
	p := a.unpack
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, lu := range p.byID {
		close(lu.stop)
		<-lu.done
		lu.root.Close()
		delete(p.byID, id)
	}
}

// unpackWritten tells the unpacker of its destination the file of a job
// just written.
func (a *app) unpackWritten(j *store.Job, path string) {
	p := a.unpack
	p.mu.Lock()
	lu := p.byID[j.DestinationID]
	p.mu.Unlock()
	if lu == nil {
		return
	}
	rel, err := filepath.Rel(lu.dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return
	}
	lu.u.Written(filepath.ToSlash(rel))
}

// recordUnpack shows the events of the unpackers on the jobs, until ctx
// ends.
func (a *app) recordUnpack(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-a.unpack.events:
			files := make([]string, len(e.ev.Files))
			for i, f := range e.ev.Files {
				files[i] = filepath.Join(e.dir, filepath.FromSlash(f))
			}
			c, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			ids, err := a.db.SetUnpack(c, e.destID, files, e.ev.State, e.ev.Error)
			cancel()
			if err != nil {
				log.Printf("unpack: %v", err)
				continue
			}
			for _, id := range ids {
				a.notify(id)
			}
		}
	}
}

// unpackStatus is the state of the unpacker of a local destination, nil
// when it does not extract.
func (a *app) unpackStatus(id int64) *unpack.Status {
	p := a.unpack
	p.mu.Lock()
	lu := p.byID[id]
	p.mu.Unlock()
	if lu == nil {
		return nil
	}
	return lu.u.Status()
}
