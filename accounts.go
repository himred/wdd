package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/store"
)

// accountView is an account with the last state its plugin reported (read
// in the background, see accountpoll.go). The credentials never leave the
// server; only which fields are set.
type accountView struct {
	*store.Account
	PluginName string              `json:"plugin_name,omitempty"`
	Set        []string            `json:"set"` // fields holding a value
	Ms         int64               `json:"ms,omitempty"`
	Info       *plugin.AccountInfo `json:"info,omitempty"`
	Error      *plugin.Error       `json:"error,omitempty"`
	CheckedAt  *time.Time          `json:"checked_at,omitempty"`
}

// accountView describes an account with its last reading; it never calls
// the debrid service.
func (a *app) accountView(acct *store.Account) accountView {
	v := accountView{Account: acct, Set: []string{}}
	for k, val := range acct.Credentials {
		if val != "" {
			v.Set = append(v.Set, k)
		}
	}
	p := a.plugins.Get(acct.Plugin)
	if p == nil {
		v.Error = &plugin.Error{Plugin: acct.Plugin, Kind: plugin.ErrInternal, Msg: "plugin not loaded"}
		return v
	}
	v.PluginName = p.Name
	if st, ok := a.accts.get(acct.ID); ok && acct.Enabled {
		v.Ms, v.Info, v.Error = st.Ms, st.Info, st.Error
		t := st.CheckedAt
		v.CheckedAt = &t
	}
	return v
}

// handleAccounts returns the accounts with their state: all for the admin,
// the lent ones for a user.
func (a *app) handleAccounts(w http.ResponseWriter, r *http.Request) {
	accts, err := a.db.Accounts(r.Context(), a.admin.ID, false)
	if err != nil {
		serverError(w, err)
		return
	}
	if u := me(r); !u.IsAdmin() {
		// without the state of the accounts, a user does not see them at all
		accts = slices.DeleteFunc(accts, func(x *store.Account) bool { return !u.ShowAccounts || !slices.Contains(u.Accounts, x.ID) })
	}
	out := make([]accountView, len(accts))
	for i, acct := range accts {
		out[i] = a.accountView(acct)
	}
	writeJSON(w, http.StatusOK, out)
}

type accountInput struct {
	Plugin      string            `json:"plugin"`
	Label       *string           `json:"label"`
	Enabled     *bool             `json:"enabled"`
	Cleanup     *bool             `json:"cleanup"`
	MaxJobs     *int              `json:"max_jobs"`
	Credentials map[string]string `json:"credentials"`
}

// maxAccountJobs bounds the limit of downloads at once of an account.
const maxAccountJobs = 100

// badMaxJobs tells whether the limit given is out of range.
func (in accountInput) badMaxJobs(w http.ResponseWriter) bool {
	if in.MaxJobs != nil && (*in.MaxJobs < 0 || *in.MaxJobs > maxAccountJobs) {
		writeJSON(w, http.StatusBadRequest, apiError{fmt.Sprintf("max_jobs: 0 (no limit) to %d", maxAccountJobs)})
		return true
	}
	return false
}

// credentials merges the input into the current credentials: only the fields
// of the plugin, an empty value keeps the current one. It names the first
// required field left empty.
func credentials(fields []plugin.Field, cur, in map[string]string) (map[string]string, bool, string) {
	out := map[string]string{}
	changed := false
	for _, f := range fields {
		v := cur[f.Key]
		if nv := strings.TrimSpace(in[f.Key]); nv != "" && nv != v {
			v, changed = nv, true
		}
		if v == "" && !f.Optional {
			return nil, false, f.Label
		}
		if v != "" {
			out[f.Key] = v
		}
	}
	return out, changed, ""
}

// checkAccount asks the plugin whether the credentials work, now (an admin
// change, not a page load). Refused credentials stop the change; other
// failures (service unreachable...) only show in the answer. The reading is
// returned to be kept once the account is saved.
func (a *app) checkAccount(w http.ResponseWriter, r *http.Request, acct *store.Account) (accountState, bool, bool) {
	st, ok := a.probeAccount(r.Context(), acct)
	if ok && st.Error != nil && st.Error.Kind == plugin.ErrAuth {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]string{"error": st.Error.Msg, "kind": string(st.Error.Kind)})
		return st, ok, false
	}
	return st, ok, true
}

func (a *app) handleAddAccount(w http.ResponseWriter, r *http.Request) {
	var in accountInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"plugin", "label", "enabled", "credentials"}`})
		return
	}
	if in.badMaxJobs(w) {
		return
	}
	p := a.plugins.Get(in.Plugin)
	if p == nil {
		writeJSON(w, http.StatusBadRequest, apiError{"unknown plugin"})
		return
	}
	accts, err := a.db.Accounts(r.Context(), a.admin.ID, false)
	if err != nil {
		serverError(w, err)
		return
	}
	for _, x := range accts {
		if x.Plugin == in.Plugin {
			writeJSON(w, http.StatusConflict, apiError{"this service already has an account: edit or enable it"})
			return
		}
	}
	creds, _, missing := credentials(p.Fields, nil, in.Credentials)
	if missing != "" {
		writeJSON(w, http.StatusBadRequest, apiError{"missing: " + missing})
		return
	}
	acct := &store.Account{UserID: a.admin.ID, Plugin: in.Plugin, Enabled: in.Enabled == nil || *in.Enabled,
		Cleanup: in.Cleanup != nil && *in.Cleanup && p.HasCleanup(), Credentials: creds}
	if in.Label != nil {
		acct.Label = strings.TrimSpace(*in.Label)
	}
	if in.MaxJobs != nil {
		acct.MaxJobs = *in.MaxJobs
	}
	st, read, valid := a.checkAccount(w, r, acct)
	if !valid {
		return
	}
	prio, err := a.db.NextPriority(r.Context(), a.admin.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	acct.Priority = prio
	if err := a.db.AddAccount(r.Context(), acct); err != nil {
		serverError(w, err)
		return
	}
	if read {
		a.accts.set(acct.ID, st)
	}
	log.Printf("account %s added by %s (enabled %v, max jobs %d, cleanup %v)", accountName(acct), me(r).Name, acct.Enabled, acct.MaxJobs, acct.Cleanup)
	a.events.publish("accounts", map[string]int64{"id": acct.ID})
	writeJSON(w, http.StatusCreated, a.accountView(acct))
}

func (a *app) accountParam(w http.ResponseWriter, r *http.Request) *store.Account {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return nil
	}
	acct, err := a.db.Account(r.Context(), a.admin.ID, id)
	if errors.Is(err, store.ErrNotFound) {
		writeJSON(w, http.StatusNotFound, apiError{"no such account"})
		return nil
	}
	if err != nil {
		serverError(w, err)
		return nil
	}
	return acct
}

// handleUpdateAccount changes the label, the state or the credentials.
func (a *app) handleUpdateAccount(w http.ResponseWriter, r *http.Request) {
	acct := a.accountParam(w, r)
	if acct == nil {
		return
	}
	var in accountInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"label", "enabled", "credentials"}`})
		return
	}
	before := *acct
	if in.Label != nil {
		acct.Label = strings.TrimSpace(*in.Label)
	}
	wasEnabled := acct.Enabled
	if in.Enabled != nil {
		acct.Enabled = *in.Enabled
	}
	if in.Cleanup != nil {
		acct.Cleanup = *in.Cleanup
	}
	if in.badMaxJobs(w) {
		return
	}
	limitChanged := in.MaxJobs != nil && *in.MaxJobs != acct.MaxJobs
	if in.MaxJobs != nil {
		acct.MaxJobs = *in.MaxJobs
	}
	var st accountState
	read := false
	if in.Credentials != nil {
		p := a.plugins.Get(acct.Plugin)
		if p == nil {
			writeJSON(w, http.StatusConflict, apiError{"plugin not loaded"})
			return
		}
		creds, changed, missing := credentials(p.Fields, acct.Credentials, in.Credentials)
		if missing != "" {
			writeJSON(w, http.StatusBadRequest, apiError{"missing: " + missing})
			return
		}
		acct.Credentials = creds
		if changed {
			var valid bool
			if st, read, valid = a.checkAccount(w, r, acct); !valid {
				return
			}
		}
	}
	if err := a.db.UpdateAccount(r.Context(), acct); err != nil {
		serverError(w, err)
		return
	}
	switch {
	case read:
		a.accts.set(acct.ID, st)
	case acct.Enabled && !wasEnabled:
		// enabled again: one reading, unless a recent one is kept
		a.readAccount(r.Context(), acct)
	}
	if limitChanged {
		// a higher limit lets the waiting jobs start
		a.engine.AccountLimitChanged()
	}
	if ch := accountChanges(&before, acct); ch != "" {
		log.Printf("account %s changed by %s: %s", accountName(&before), me(r).Name, ch)
	}
	a.events.publish("accounts", map[string]int64{"id": acct.ID})
	writeJSON(w, http.StatusOK, a.accountView(acct))
}

// accountChanges lists for the log what an update changed, never the
// credentials themselves.
func accountChanges(old, cur *store.Account) string {
	var out []string
	if old.Label != cur.Label {
		out = append(out, fmt.Sprintf("label %q", cur.Label))
	}
	if old.Enabled != cur.Enabled {
		out = append(out, fmt.Sprintf("enabled %v", cur.Enabled))
	}
	if old.Cleanup != cur.Cleanup {
		out = append(out, fmt.Sprintf("cleanup %v", cur.Cleanup))
	}
	if old.MaxJobs != cur.MaxJobs {
		out = append(out, fmt.Sprintf("max jobs %d", cur.MaxJobs))
	}
	if !maps.Equal(old.Credentials, cur.Credentials) {
		out = append(out, "credentials")
	}
	return strings.Join(out, ", ")
}

func (a *app) handleDeleteAccount(w http.ResponseWriter, r *http.Request) {
	acct := a.accountParam(w, r)
	if acct == nil {
		return
	}
	if err := a.db.DeleteAccount(r.Context(), a.admin.ID, acct.ID); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("account %s deleted by %s", accountName(acct), me(r).Name)
	a.events.publish("accounts", map[string]int64{"id": acct.ID})
	w.WriteHeader(http.StatusNoContent)
}

// handleGiveAccountToAll gives an account to every user.
func (a *app) handleGiveAccountToAll(w http.ResponseWriter, r *http.Request) {
	acct := a.accountParam(w, r)
	if acct == nil {
		return
	}
	n, err := a.db.GiveAccountToAll(r.Context(), acct.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("account %s given to all users by %s: %d added", accountName(acct), me(r).Name, n)
	if n > 0 {
		a.events.publish("users", map[string]int64{})
	}
	writeJSON(w, http.StatusOK, map[string]int64{"added": n})
}

// handleOrderAccounts sets the order the accounts are tried in.
func (a *app) handleOrderAccounts(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []int64 `json:"ids"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"ids": [...]}`})
		return
	}
	if err := a.db.OrderAccounts(r.Context(), a.admin.ID, in.IDs); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("accounts reordered by %s", me(r).Name)
	a.events.publish("accounts", map[string]int64{})
	w.WriteHeader(http.StatusNoContent)
}
