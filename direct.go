package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/store"
)

// Direct Download: a user whose destination is the built-in "Direct
// Download" gets his files in his browser. Their job waits for one of his
// pages to be open; once the link is unrestricted, the page asks for the
// file (GET /api/jobs/{id}/stream) and wdd streams it as it arrives from the
// debrid service, which still sees wdd only. Nothing is kept on the server.

// handleStreamJob gives the file of a direct download to the browser of
// its user. 409 when the job does not wait for a browser (not ready yet,
// or another page has it).
func (a *app) handleStreamJob(w http.ResponseWriter, r *http.Request) {
	j, ok := a.jobOf(w, r)
	if !ok {
		return
	}
	u := me(r)
	if j.UserID != u.ID {
		writeJSON(w, http.StatusNotFound, apiError{"no such job"})
		return
	}
	key := engine.TempName(j)
	// the page may ask just before the transfer is ready for it
	for i := 0; i < 20 && !dest.Directs.Waiting(key); i++ {
		time.Sleep(100 * time.Millisecond)
	}
	log.Printf("job %d: direct download asked by %s from %s", j.ID, u.Name, clientIP(r))
	started, err := dest.Directs.Attach(key, w, r)
	switch {
	case errors.Is(err, dest.ErrNotWaiting):
		writeJSON(w, http.StatusConflict, apiError{err.Error()})
	case err != nil && started:
		// a short file must not look complete: the connection is cut
		panic(http.ErrAbortHandler)
	case err != nil:
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
	}
}

// pageOpened wakes the direct downloads of a user waiting for his page.
func (a *app) pageOpened(userID int64) {
	ids, err := a.db.WakePostponedOf(context.Background(), "browser", userID)
	if err != nil {
		log.Printf("wake direct downloads: %v", err)
		return
	}
	for _, id := range ids {
		a.notify(id)
	}
	if len(ids) > 0 {
		a.engine.Wake()
	}
}

// directDestination makes sure the built-in destination exists.
func directDestination(ctx context.Context, db *store.Store, admin *store.User) error {
	return db.EnsureDirect(ctx, admin.ID, "Direct Download")
}
