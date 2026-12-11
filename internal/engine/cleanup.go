package engine

import (
	"context"
	"log"
	"time"

	"github.com/himred/wdd/internal/plugin"
)

// After a download done with an account whose cleanup is on, the plugin
// removes what the debrid service keeps (history of the links, torrents).
// Not while a job may be using the account: its link would leave the
// history. The account is marked, and cleaned once idle: right away, or
// after its last running job. The torrents still needed stay.

// CleanupTimeout bounds one cleanup call.
const CleanupTimeout = 5 * time.Minute

// markCleanup records a download done with an account.
func (e *Engine) markCleanup(accountID int64) {
	if accountID == 0 || e.Debrid == nil {
		return
	}
	e.mu.Lock()
	e.dirty[accountID] = true
	e.mu.Unlock()
}

// accountBusy tells whether a running job uses the account, or may (its
// account is not known yet). e.mu is held.
func (e *Engine) accountBusy(id int64) bool {
	for _, r := range e.running {
		r.mu.Lock()
		acct := r.account
		r.mu.Unlock()
		if acct == 0 || acct == id {
			return true
		}
	}
	return false
}

// cleanups starts the cleanup of the marked accounts now idle.
func (e *Engine) cleanups(ctx context.Context) {
	e.mu.Lock()
	var ready []int64
	for id := range e.dirty {
		if e.cleaning[id] || e.accountBusy(id) {
			continue
		}
		delete(e.dirty, id)
		e.cleaning[id] = true
		ready = append(ready, id)
	}
	e.mu.Unlock()
	for _, id := range ready {
		e.wg.Add(1)
		go func() {
			defer e.wg.Done()
			e.cleanup(ctx, id)
			e.mu.Lock()
			delete(e.cleaning, id)
			e.mu.Unlock()
		}()
	}
}

func (e *Engine) cleanup(ctx context.Context, id int64) {
	acct, err := e.Debrid.Account(ctx, id)
	if err != nil || !acct.Cleanup {
		return
	}
	p := e.Debrid.Plugin(acct.Plugin)
	if p == nil || !p.HasCleanup() {
		return
	}
	keep, err := e.db.TorrentsInUse(ctx, id)
	if err != nil {
		log.Printf("cleanup %s: %v", acct.Plugin, err)
		return
	}
	ctx, cancel := context.WithTimeout(ctx, CleanupTimeout)
	defer cancel()
	t0 := time.Now()
	n, err := p.Cleanup(ctx, plugin.Account(acct.Credentials), keep)
	if err != nil {
		log.Printf("cleanup %s: %v", acct.Plugin, err)
		return
	}
	if n > 0 {
		log.Printf("cleanup %s: %d item(s) removed (%d ms)", acct.Plugin, n, time.Since(t0).Milliseconds())
	}
}
