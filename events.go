package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"
)

// hub fans out server-sent events to the connected clients, each with the
// user whose jobs it follows, or allUsers for an admin who follows them all.
type hub struct {
	mu   sync.Mutex
	subs map[chan []byte]int64
	// pages counts the open pages of each user (not the admin's), for the
	// direct downloads
	pages map[int64]int
	// opened is called when a user opens his first page (may be nil)
	opened func(userID int64)
}

// allUsers is the subscription of an admin who follows the jobs of everyone.
const allUsers int64 = -1

func newHub() *hub { return &hub{subs: map[chan []byte]int64{}, pages: map[int64]int{}} }

// online tells whether a page of the user is open.
func (h *hub) online(userID int64) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.pages[userID] > 0
}

// arrive counts a page of a user; leave, its end.
func (h *hub) arrive(userID int64) {
	h.mu.Lock()
	h.pages[userID]++
	first := h.pages[userID] == 1
	h.mu.Unlock()
	if first && h.opened != nil {
		go h.opened(userID)
	}
}

func (h *hub) leave(userID int64) {
	h.mu.Lock()
	if h.pages[userID]--; h.pages[userID] <= 0 {
		delete(h.pages, userID)
	}
	h.mu.Unlock()
}

// publish sends an event to every client.
func (h *hub) publish(event string, v any) { h.send(0, event, v) }

// publishTo sends an event to the clients that follow the jobs of one user,
// the admins following everyone included.
func (h *hub) publishTo(userID int64, event string, v any) {
	if userID != 0 {
		h.send(userID, event, v)
	}
}

// publishSub sends an event to the clients of one subscription only.
func (h *hub) publishSub(sub int64, event string, v any) { h.deliver(sub, true, event, v) }

func (h *hub) send(userID int64, event string, v any) { h.deliver(userID, false, event, v) }

// deliver sends to the clients of subscription sub (0: all clients); unless
// exact, the clients following every user get it too. A client too slow to
// keep up is dropped: it reconnects and reloads the state.
func (h *hub) deliver(sub int64, exact bool, event string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("events: %v", err)
		return
	}
	msg := []byte(fmt.Sprintf("event: %s\ndata: %s\n\n", event, data))
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch, uid := range h.subs {
		if sub != 0 && uid != sub && (exact || uid != allUsers) {
			continue
		}
		select {
		case ch <- msg:
		default:
			delete(h.subs, ch)
			close(ch)
		}
	}
}

func (h *hub) subscribe(userID int64) chan []byte {
	ch := make(chan []byte, 64)
	h.mu.Lock()
	h.subs[ch] = userID
	h.mu.Unlock()
	return ch
}

func (h *hub) unsubscribe(ch chan []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.subs[ch]; ok {
		delete(h.subs, ch)
		close(ch)
	}
}

// serveEvents is the SSE endpoint. Events:
//
//	job       a job changed (full job, as in /api/jobs)
//	removed   {"id": n}, a job was deleted
//	progress  {"<id>": {state, bytes_done, size, speed}} every second while jobs run
//
// A client receives the jobs of its user only; an admin may follow another
// user (?user=<id>) or every user (?user=all). On (re)connection it reloads
// /api/jobs with the same parameter.
func (a *app) handleEvents(w http.ResponseWriter, r *http.Request) {
	uid, ok := viewedUser(w, r)
	if !ok {
		return
	}
	if uid == 0 {
		uid = allUsers
	}
	if u := me(r); !u.IsAdmin() {
		a.events.arrive(u.ID)
		defer a.events.leave(u.ID)
	}
	a.events.serve(w, r, uid)
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request, userID int64) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")
	ch := h.subscribe(userID)
	defer h.unsubscribe(ch)

	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case msg, ok := <-ch:
			if !ok {
				return
			}
			if _, err := w.Write(msg); err != nil {
				return
			}
			fl.Flush()
		case <-ping.C:
			if _, err := fmt.Fprint(w, ": ping\n\n"); err != nil {
				return
			}
			fl.Flush()
		}
	}
}
