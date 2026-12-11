package main

import (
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
	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/tidy"
)

// Cleanup of a destination ("Nettoyage"): a user whose destination holds
// files (not Direct Download) has rules for the files there for more than
// some days: deleted, or moved into a folder. They run after each file the
// user receives, and on demand. They apply to every file of the
// destination, whoever downloaded it.

// tidyTimeout bounds one run.
const tidyTimeout = 5 * time.Minute

// tidier runs the rules of a user once at a time; a run asked for during
// another is done after it, once.
type tidier struct {
	mu      sync.Mutex
	running map[int64]bool
	again   map[int64]bool
}

func newTidier() *tidier {
	return &tidier{running: map[int64]bool{}, again: map[int64]bool{}}
}

// tidyView is the body of GET and PUT /api/tidy.
type tidyView struct {
	Rules []tidy.Rule `json:"rules"`
	// Available: the destination of the user can be cleaned
	Available bool `json:"available"`
}

// tidyTree opens the destination of a user for the cleanup. nil, nil when
// it cannot be cleaned (none, or Direct Download).
func (a *app) tidyTree(ctx context.Context, userID int64) (*store.Destination, dest.TreeOpener, error) {
	d, err := a.db.DestinationFor(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	dst, err := dest.New(d.Kind, d.Config)
	if err != nil {
		return nil, nil, err
	}
	o, ok := dst.(dest.TreeOpener)
	if !ok {
		return nil, nil, nil
	}
	return d, o, nil
}

func (a *app) tidyRules(ctx context.Context, userID int64) ([]tidy.Rule, error) {
	raw, err := a.db.TidyRules(ctx, userID)
	if err != nil {
		return nil, err
	}
	rules := []tidy.Rule{}
	if err := json.Unmarshal(raw, &rules); err != nil {
		return nil, err
	}
	return rules, nil
}

func (a *app) handleTidy(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	u := me(r)
	rules, err := a.tidyRules(r.Context(), u.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	_, o, err := a.tidyTree(r.Context(), u.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tidyView{Rules: rules, Available: o != nil})
}

func (a *app) handleSetTidy(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	var in tidyView
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil || in.Rules == nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"rules": [{"from", "days", "action", "folder"}]}`})
		return
	}
	rules, err := tidy.Check(in.Rules)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	b, _ := json.Marshal(rules)
	u := me(r)
	if err := a.db.SetTidyRules(r.Context(), u.ID, b); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("cleanup rules of user %d saved by %s: %s", u.ID, u.Name, rulesText(rules))
	_, o, err := a.tidyTree(r.Context(), u.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, tidyView{Rules: rules, Available: o != nil})
}

// rulesText sums up cleanup rules for the log.
func rulesText(rules []tidy.Rule) string {
	if len(rules) == 0 {
		return "none"
	}
	out := make([]string, len(rules))
	for i, r := range rules {
		out[i] = fmt.Sprintf("/%s after %d day(s): %s", r.From, r.Days, r.Action)
		if r.Folder != "" {
			out[i] += " to /" + r.Folder
		}
	}
	return strings.Join(out, "; ")
}

// handleRunTidy runs the rules of the user now and tells what was done.
func (a *app) handleRunTidy(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	u := me(r)
	log.Printf("cleanup of user %d run by %s", u.ID, u.Name)
	res, err := a.runTidy(r.Context(), u.ID)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, apiError{err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, res)
}

// errNoTidy: the destination of the user cannot be cleaned.
var errNoTidy = errors.New("this destination has no files to clean")

// runTidy applies the rules of a user to his destination, once at a time.
func (a *app) runTidy(ctx context.Context, userID int64) (tidy.Result, error) {
	t := a.tidier
	for {
		t.mu.Lock()
		if !t.running[userID] {
			t.running[userID] = true
			t.mu.Unlock()
			break
		}
		t.mu.Unlock()
		select {
		case <-ctx.Done():
			return tidy.Result{}, ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
	defer func() {
		t.mu.Lock()
		delete(t.running, userID)
		t.mu.Unlock()
	}()
	return a.tidyOnce(ctx, userID)
}

func (a *app) tidyOnce(ctx context.Context, userID int64) (tidy.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, tidyTimeout)
	defer cancel()
	rules, err := a.tidyRules(ctx, userID)
	if err != nil {
		return tidy.Result{}, err
	}
	d, o, err := a.tidyTree(ctx, userID)
	if err != nil {
		return tidy.Result{}, err
	}
	if o == nil {
		return tidy.Result{}, errNoTidy
	}
	if len(rules) == 0 {
		return tidy.Result{Errors: []string{}}, nil
	}
	tr, err := o.OpenTree(ctx)
	if err != nil {
		return tidy.Result{}, err
	}
	defer tr.Close()
	// the session ends with the run: a stuck server does not hold it
	stop := context.AfterFunc(ctx, func() { tr.Close() })
	defer stop()
	res := tidy.Run(tr, rules, time.Now())
	if res.Deleted+res.Moved > 0 || len(res.Errors) > 0 {
		log.Printf("cleanup of %q for user %d: %d deleted (%d bytes), %d moved, %d error(s)",
			d.Name, userID, res.Deleted, res.Freed, res.Moved, len(res.Errors))
		for _, f := range res.Files {
			if f.To == "" {
				log.Printf("cleanup of %q for user %d: deleted /%s (%d bytes)", d.Name, userID, f.From, f.Size)
			} else {
				log.Printf("cleanup of %q for user %d: moved /%s to /%s", d.Name, userID, f.From, f.To)
			}
		}
		for _, e := range res.Errors {
			log.Printf("cleanup of %q: %s", d.Name, e)
		}
		a.events.publish("destinations", map[string]int64{"id": d.ID})
	}
	return res, nil
}

// tidyAfter runs the rules of a user after a file reached his destination,
// in the background; a run under way is followed by one more.
func (a *app) tidyAfter(userID int64) {
	t := a.tidier
	t.mu.Lock()
	if t.running[userID] {
		t.again[userID] = true
		t.mu.Unlock()
		return
	}
	t.running[userID] = true
	t.mu.Unlock()
	go func() {
		for {
			if _, err := a.tidyOnce(context.Background(), userID); err != nil && !errors.Is(err, errNoTidy) {
				log.Printf("cleanup for user %d: %v", userID, err)
			}
			// the sizes once cleaned
			a.alertsAfter(userID)
			t.mu.Lock()
			if !t.again[userID] {
				delete(t.running, userID)
				t.mu.Unlock()
				return
			}
			delete(t.again, userID)
			t.mu.Unlock()
		}
	}()
}
