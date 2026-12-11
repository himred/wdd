package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/tidy"
)

// Size alerts: a user whose destination holds files is warned, in a red box
// of his page, when a folder there grows over a size. The folders are
// measured after each file he receives, when his page opens and every 30
// minutes while it is open, and on demand. The last results are kept in
// memory.

// alertState is the last measure of the alerts of a user.
type alertState struct {
	Hits      []tidy.Hit `json:"hits"`
	Errors    []string   `json:"errors"`
	CheckedAt *time.Time `json:"checked_at,omitempty"`
}

type alertBook struct {
	mu    sync.Mutex
	state map[int64]alertState
	busy  map[int64]*sync.Mutex // one measure at a time per user
}

func newAlertBook() *alertBook {
	return &alertBook{state: map[int64]alertState{}, busy: map[int64]*sync.Mutex{}}
}

func (b *alertBook) get(userID int64) alertState {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.state[userID]
	if s.Hits == nil {
		s.Hits = []tidy.Hit{}
	}
	if s.Errors == nil {
		s.Errors = []string{}
	}
	return s
}

func (b *alertBook) lock(userID int64) *sync.Mutex {
	b.mu.Lock()
	defer b.mu.Unlock()
	m := b.busy[userID]
	if m == nil {
		m = &sync.Mutex{}
		b.busy[userID] = m
	}
	return m
}

// alertView is the body of the /api/alerts answers and of the "alerts"
// event.
type alertView struct {
	Alerts    []tidy.Alert `json:"alerts"`
	Available bool         `json:"available"`
	alertState
}

func (a *app) alertRules(ctx context.Context, userID int64) ([]tidy.Alert, error) {
	raw, err := a.db.AlertRules(ctx, userID)
	if err != nil {
		return nil, err
	}
	out := []tidy.Alert{}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func (a *app) alertView(ctx context.Context, userID int64) (alertView, error) {
	rules, err := a.alertRules(ctx, userID)
	if err != nil {
		return alertView{}, err
	}
	_, o, err := a.tidyTree(ctx, userID)
	if err != nil {
		return alertView{}, err
	}
	return alertView{Alerts: rules, Available: o != nil, alertState: a.alerts.get(userID)}, nil
}

// checkAlerts measures the folders of the alerts of a user, keeps the
// result and sends it to his pages.
func (a *app) checkAlerts(ctx context.Context, userID int64) (alertView, error) {
	m := a.alerts.lock(userID)
	m.Lock()
	defer m.Unlock()
	ctx, cancel := context.WithTimeout(ctx, tidyTimeout)
	defer cancel()
	rules, err := a.alertRules(ctx, userID)
	if err != nil {
		return alertView{}, err
	}
	d, o, err := a.tidyTree(ctx, userID)
	if err != nil {
		return alertView{}, err
	}
	now := time.Now()
	st := alertState{Hits: []tidy.Hit{}, Errors: []string{}, CheckedAt: &now}
	if o != nil && len(rules) > 0 {
		tr, err := o.OpenTree(ctx)
		if err != nil {
			// destination offline: the last result stays
			return alertView{}, err
		}
		// the archives of a wdd-client are on other disks: not in the
		// size of the whole destination
		var skip []string
		if ar, ok := o.(dest.Archiver); ok {
			if as, err := ar.ArchiveStatus(ctx); err == nil {
				skip = as.Archives
			}
		}
		stop := context.AfterFunc(ctx, func() { tr.Close() })
		st.Hits, st.Errors = tidy.Watch(tr, rules, skip)
		stop()
		tr.Close()
		for _, h := range st.Hits {
			log.Printf("alert of user %d on %q: /%s holds %d bytes, over %d", userID, d.Name, h.Folder, h.Size, h.Limit)
		}
	}
	a.alerts.mu.Lock()
	a.alerts.state[userID] = st
	a.alerts.mu.Unlock()
	v := alertView{Alerts: rules, Available: o != nil, alertState: st}
	a.events.publishTo(userID, "alerts", v)
	return v, nil
}

func (a *app) handleAlerts(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	v, err := a.alertView(r.Context(), me(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleSetAlerts saves the alerts, then measures them.
func (a *app) handleSetAlerts(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	var in struct {
		Alerts []tidy.Alert `json:"alerts"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.Alerts == nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"alerts": [{"folder", "limit"}]}`})
		return
	}
	alerts, err := tidy.CheckAlerts(in.Alerts)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	b, _ := json.Marshal(alerts)
	u := me(r)
	if err := a.db.SetAlertRules(r.Context(), u.ID, b); err != nil {
		serverError(w, err)
		return
	}
	parts := []string{}
	for _, al := range alerts {
		parts = append(parts, fmt.Sprintf("/%s over %d bytes", al.Folder, al.Limit))
	}
	log.Printf("alert rules of user %d saved by %s: %s", u.ID, u.Name, cmp.Or(strings.Join(parts, "; "), "none"))
	a.handleCheckAlerts(w, r)
}

// handleCheckAlerts measures the alerts of the user now. A destination that
// cannot be reached gives the last result with the error.
func (a *app) handleCheckAlerts(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	u := me(r)
	v, err := a.checkAlerts(r.Context(), u.ID)
	if err != nil {
		v2, err2 := a.alertView(r.Context(), u.ID)
		if err2 != nil {
			serverError(w, err2)
			return
		}
		v2.Errors = append([]string{err.Error()}, v2.Errors...)
		v = v2
	}
	writeJSON(w, http.StatusOK, v)
}

// alertsAfter measures the alerts of a user after a file reached his
// destination (and its cleanup).
func (a *app) alertsAfter(userID int64) {
	if _, err := a.checkAlerts(context.Background(), userID); err != nil && !errors.Is(err, context.Canceled) {
		log.Printf("alerts of user %d: %v", userID, err)
	}
}
