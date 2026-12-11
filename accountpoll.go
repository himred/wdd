package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

// The state of the debrid accounts (plan, expiry, quotas) is read by a
// background task, never on a page load: a user reloading in a loop must not
// make wdd hammer the debrid services. The pages read the last reading.

const (
	// defaultAccountPoll is the interval of the readings (WDD_ACCOUNT_POLL).
	defaultAccountPoll = 30 * time.Minute
	// accountMinGap is the least time between two readings of one account,
	// whatever asks for it (admin change, restart of the daemon).
	accountMinGap = time.Minute
)

// accountState is the last reading of an account.
type accountState struct {
	Info      *plugin.AccountInfo `json:"info,omitempty"`
	Error     *plugin.Error       `json:"error,omitempty"`
	Ms        int64               `json:"ms,omitempty"`
	CheckedAt time.Time           `json:"checked_at"`
}

// accountStates keeps the readings in memory and in the database (table
// account_state), so that a restart does not read every account again.
type accountStates struct {
	mu sync.Mutex
	m  map[int64]accountState
	db *store.Store
}

// loadAccountStates reads the saved readings. The readings of an older
// version, in a file of the state directory (legacy, may be ""), move into
// the database once, then the file goes.
func loadAccountStates(ctx context.Context, db *store.Store, legacy string) *accountStates {
	s := &accountStates{m: map[int64]accountState{}, db: db}
	saved, err := db.AccountStates(ctx)
	if err != nil {
		log.Printf("accounts: state not loaded: %v", err)
	}
	for id, v := range saved {
		var st accountState
		if err := json.Unmarshal([]byte(v), &st); err == nil {
			s.m[id] = st
		}
	}
	if legacy == "" {
		return s
	}
	b, err := os.ReadFile(legacy)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	old := map[int64]accountState{}
	if err == nil {
		err = json.Unmarshal(b, &old)
	}
	if err != nil {
		log.Printf("accounts: state file %s: %v", legacy, err)
		return s
	}
	n := 0
	for id, st := range old {
		if _, ok := s.m[id]; ok {
			continue
		}
		// a reading of an account deleted since: dropped
		if s.save(ctx, id, st) == nil {
			s.m[id] = st
			n++
		}
	}
	if err := os.Remove(legacy); err != nil {
		log.Printf("accounts: state file %s: %v", legacy, err)
	} else {
		log.Printf("accounts: state file %s moved into the database (%d reading(s))", legacy, n)
	}
	return s
}

func (s *accountStates) get(id int64) (accountState, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.m[id]
	return st, ok
}

func (s *accountStates) set(id int64, st accountState) {
	s.mu.Lock()
	s.m[id] = st
	s.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.save(ctx, id, st); err != nil {
		log.Printf("accounts: state not saved for account %d: %v", id, err)
	}
}

func (s *accountStates) save(ctx context.Context, id int64, st accountState) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.db.SetAccountState(ctx, id, string(b))
}

// keep forgets the accounts that are not in ids (deleted); the database
// drops their readings with them.
func (s *accountStates) keep(ids map[int64]bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id := range s.m {
		if !ids[id] {
			delete(s.m, id)
		}
	}
}

// readAccount asks the plugin for the state of an account and keeps the
// answer, unless the account was read less than accountMinGap ago. It
// returns the reading kept.
func (a *app) readAccount(ctx context.Context, acct *store.Account) accountState {
	a.acctMu.Lock()
	defer a.acctMu.Unlock()
	if st, ok := a.accts.get(acct.ID); ok && time.Since(st.CheckedAt) < accountMinGap {
		return st
	}
	st, ok := a.probeAccount(ctx, acct)
	if ok {
		a.accts.set(acct.ID, st)
	}
	return st
}

// probeAccount asks the plugin for the state of an account, now; false when
// the plugin cannot tell (not loaded, no account()).
func (a *app) probeAccount(ctx context.Context, acct *store.Account) (accountState, bool) {
	p := a.plugins.Get(acct.Plugin)
	if p == nil || !p.HasAccount() {
		return accountState{}, false
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	t0 := time.Now()
	info, err := p.Account(ctx, plugin.Account(acct.Credentials))
	st := accountState{Info: info, Ms: time.Since(t0).Milliseconds(), CheckedAt: time.Now()}
	if err != nil {
		st.Info, st.Error = nil, asPluginErr(acct.Plugin, err)
		log.Printf("account %s: read failed in %d ms: %s: %s", accountName(acct), st.Ms, st.Error.Kind, st.Error.Msg)
	} else {
		log.Printf("account %s: read in %d ms: %s", accountName(acct), st.Ms, infoText(info))
	}
	return st, true
}

// accountName names an account in the log: its plugin, and its label when
// it has one.
func accountName(acct *store.Account) string {
	if acct.Label != "" {
		return acct.Plugin + " (" + acct.Label + ")"
	}
	return acct.Plugin
}

// infoText sums up a reading for the log.
func infoText(info *plugin.AccountInfo) string {
	if info == nil {
		return "nothing told"
	}
	parts := []string{"free"}
	if info.Premium {
		parts[0] = "premium"
	}
	if info.Plan != "" {
		parts = append(parts, "plan "+info.Plan)
	}
	if info.Expires != nil {
		parts = append(parts, "until "+info.Expires.Format("2006-01-02"))
	}
	for _, q := range info.Quotas {
		t := q.Label + " " + strconv.FormatFloat(q.Used, 'f', -1, 64)
		if q.Limit > 0 {
			t += "/" + strconv.FormatFloat(q.Limit, 'f', -1, 64)
		}
		if q.Unit != "" {
			t += " " + q.Unit
		}
		if q.Period != "" {
			t += " per " + q.Period
		}
		parts = append(parts, t)
	}
	return strings.Join(parts, ", ")
}

// pollAccounts reads the enabled accounts every interval. The first round
// comes one interval after the last reading kept, not at each start.
func (a *app) pollAccounts(ctx context.Context, every time.Duration) {
	for {
		wait := time.Duration(0)
		if last := a.lastAccountReading(); !last.IsZero() {
			wait = time.Until(last.Add(every))
		}
		// never more than one round a minute, whatever the readings say
		wait = max(wait, time.Minute)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		a.readAccounts(ctx)
	}
}

// lastAccountReading is the oldest reading of the enabled accounts, zero
// when one has never been read.
func (a *app) lastAccountReading() time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	accts, err := a.db.Accounts(ctx, a.admin.ID, false)
	if err != nil {
		return time.Time{}
	}
	var oldest time.Time
	for _, acct := range accts {
		p := a.plugins.Get(acct.Plugin)
		if !acct.Enabled || p == nil || !p.HasAccount() {
			continue
		}
		st, ok := a.accts.get(acct.ID)
		if !ok {
			return time.Time{}
		}
		if oldest.IsZero() || st.CheckedAt.Before(oldest) {
			oldest = st.CheckedAt
		}
	}
	if oldest.IsZero() {
		// nothing to read: look again in an interval
		return time.Now()
	}
	return oldest
}

// readAccounts reads every enabled account once, one after the other.
func (a *app) readAccounts(ctx context.Context) {
	accts, err := a.db.Accounts(ctx, a.admin.ID, false)
	if err != nil {
		log.Printf("accounts: read failed: %v", err)
		return
	}
	ids := map[int64]bool{}
	for _, acct := range accts {
		ids[acct.ID] = true
		if !acct.Enabled || ctx.Err() != nil {
			continue
		}
		a.readAccount(ctx, acct)
	}
	a.accts.keep(ids)
	a.events.publish("accounts", map[string]int64{})
}
