package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/store"
)

// userView is a user with what he downloaded today and this month.
type userView struct {
	*store.User
	UsageDay   int64 `json:"usage_day"`
	UsageMonth int64 `json:"usage_month"`
}

// userInput is the body of POST and PATCH /api/users: absent fields keep
// their value.
type userInput struct {
	Name          *string  `json:"name"`
	Password      *string  `json:"password"`
	Enabled       *bool    `json:"enabled"`
	DestinationID *int64   `json:"destination_id"`
	Accounts      *[]int64 `json:"accounts"`
	QuotaDay      *int64   `json:"quota_day"`
	QuotaMonth    *int64   `json:"quota_month"`
	RateLimit     *int64   `json:"rate_limit"`
	MaxJobs       *int     `json:"max_jobs"`
	ShowAccounts  *bool    `json:"show_accounts"`
}

var userNameRe = regexp.MustCompile(`^[\p{L}\p{N}][\p{L}\p{N}._ -]{0,31}$`)

// Password policy, checked when a password is set (login does not check it):
// 10 characters at least, a digit, an upper case letter and a sign (anything
// but a letter or a digit). 72 bytes at most: bcrypt ignores the rest.
const minPassword = 10

// errPassword is the message of every password refused by checkPassword.
const errPassword = "password: 10 characters at least, with a digit, an upper case letter and a sign (72 bytes at most)"

func checkPassword(pw string) error {
	var digit, upper, sign bool
	for _, r := range pw {
		switch {
		case unicode.IsDigit(r):
			digit = true
		case unicode.IsUpper(r):
			upper = true
		case !unicode.IsLetter(r):
			sign = true
		}
	}
	if utf8.RuneCountInString(pw) < minPassword || len(pw) > 72 || !digit || !upper || !sign {
		return inputError(errPassword)
	}
	return nil
}

// maxJobs bounds the jobs a user may run at once.
const maxJobs = 10

func (a *app) userView(ctx context.Context, u *store.User) userView {
	v := userView{User: u}
	var err error
	if v.UsageDay, v.UsageMonth, err = a.db.Usage(ctx, u.ID, time.Now()); err != nil {
		log.Printf("usage %d: %v", u.ID, err)
	}
	return v
}

// quotaView is what a user may download, and what he did: the quotas in
// bytes (0: none), when they start again, the rate limit in bytes/s (0:
// none) and the downloads at once.
type quotaView struct {
	QuotaDay   int64     `json:"quota_day"`
	QuotaMonth int64     `json:"quota_month"`
	UsageDay   int64     `json:"usage_day"`
	UsageMonth int64     `json:"usage_month"`
	ResetDay   time.Time `json:"reset_day"`
	ResetMonth time.Time `json:"reset_month"`
	RateLimit  int64     `json:"rate_limit"`
	MaxJobs    int       `json:"max_jobs"`
}

// handleMyQuota: GET /api/me/quota, the limits of the user himself; the
// admin has none.
func (a *app) handleMyQuota(w http.ResponseWriter, r *http.Request) {
	u := me(r)
	now := time.Now()
	y, m, d := now.Date()
	v := quotaView{
		ResetDay:   time.Date(y, m, d+1, 0, 0, 0, 0, now.Location()),
		ResetMonth: time.Date(y, m+1, 1, 0, 0, 0, 0, now.Location()),
	}
	if !u.IsAdmin() {
		v.QuotaDay, v.QuotaMonth, v.RateLimit, v.MaxJobs = u.QuotaDay, u.QuotaMonth, u.RateLimit, u.MaxJobs
		var err error
		if v.UsageDay, v.UsageMonth, err = a.db.Usage(r.Context(), u.ID, now); err != nil {
			serverError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, v)
}

func (a *app) handleUsers(w http.ResponseWriter, r *http.Request) {
	users, err := a.db.Users(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	out := make([]userView, len(users))
	for i, u := range users {
		out[i] = a.userView(r.Context(), u)
	}
	writeJSON(w, http.StatusOK, out)
}

// apply checks the input and copies it into u. It returns the new password
// hash ("" when the password does not change).
func (a *app) apply(ctx context.Context, u *store.User, in *userInput) (string, error) {
	bad := func(msg string) (string, error) { return "", inputError(msg) }
	if in.Name != nil {
		name := strings.TrimSpace(*in.Name)
		if !userNameRe.MatchString(name) {
			return bad("name: 1 to 32 letters, digits, spaces, dots, dashes or underscores")
		}
		u.Name = name
	}
	admin := u.IsAdmin()
	if admin && ((in.Enabled != nil && !*in.Enabled) || in.Accounts != nil ||
		in.QuotaDay != nil || in.QuotaMonth != nil || in.RateLimit != nil ||
		in.MaxJobs != nil || in.ShowAccounts != nil || (in.DestinationID != nil && *in.DestinationID != 0)) {
		return bad("the admin configures: no destination, no download, no limits")
	}
	if in.Enabled != nil {
		u.Enabled = *in.Enabled
	}
	if in.ShowAccounts != nil {
		u.ShowAccounts = *in.ShowAccounts
	}
	if in.MaxJobs != nil {
		if *in.MaxJobs < 1 || *in.MaxJobs > maxJobs {
			return bad(fmt.Sprintf("max_jobs: 1 to %d", maxJobs))
		}
		u.MaxJobs = *in.MaxJobs
	}
	for _, n := range []*int64{in.QuotaDay, in.QuotaMonth, in.RateLimit} {
		if n != nil && *n < 0 {
			return bad("quotas and rate limit must be positive (0: none)")
		}
	}
	if in.QuotaDay != nil {
		u.QuotaDay = *in.QuotaDay
	}
	if in.QuotaMonth != nil {
		u.QuotaMonth = *in.QuotaMonth
	}
	if in.RateLimit != nil {
		u.RateLimit = *in.RateLimit
	}
	if in.DestinationID != nil {
		if id := *in.DestinationID; id != 0 {
			d, err := a.db.Destination(ctx, id)
			if errors.Is(err, store.ErrNotFound) || (err == nil && d.UserID != a.admin.ID) {
				return bad("unknown destination")
			}
			if err != nil {
				return "", err
			}
		}
		u.DestinationID = *in.DestinationID
	}
	if in.Accounts != nil {
		mine, err := a.db.Accounts(ctx, a.admin.ID, false)
		if err != nil {
			return "", err
		}
		ids := []int64{}
		for _, id := range *in.Accounts {
			if !slices.ContainsFunc(mine, func(x *store.Account) bool { return x.ID == id }) {
				return bad("unknown account " + strconv.FormatInt(id, 10))
			}
			if !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
		u.Accounts = ids
	}
	if in.Password == nil || *in.Password == "" {
		return "", nil
	}
	pw := *in.Password
	if err := checkPassword(pw); err != nil {
		return "", err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	return string(h), err
}

type inputError string

func (e inputError) Error() string { return string(e) }

// writeUserError answers an error of apply or of the store.
func writeUserError(w http.ResponseWriter, err error) {
	var ie inputError
	switch {
	case errors.As(err, &ie):
		writeJSON(w, http.StatusBadRequest, apiError{ie.Error()})
	case errors.Is(err, store.ErrNameTaken):
		writeJSON(w, http.StatusConflict, apiError{"name already used"})
	case errors.Is(err, store.ErrNotFound):
		writeJSON(w, http.StatusNotFound, apiError{"no such user"})
	default:
		serverError(w, err)
	}
}

func readUserInput(w http.ResponseWriter, r *http.Request) *userInput {
	in := &userInput{}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"name", "password", "enabled", "destination_id", "accounts", "quota_day", "quota_month", "rate_limit", "max_jobs", "show_accounts"}`})
		return nil
	}
	return in
}

func sortedIDs(ids []int64) []int64 {
	return slices.Sorted(slices.Values(ids))
}

// limitText writes a quota or a rate for the log, in binary units as the
// pages show them; 0 is no limit.
func limitText(n int64, per string) string {
	if n <= 0 {
		return "unlimited"
	}
	v, i := float64(n), 0
	units := []string{"bytes", "KB", "MB", "GB", "TB"}
	for v >= 1024 && i < len(units)-1 {
		v /= 1024
		i++
	}
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64) + " " + units[i] + per
}

// userChanges lists for the log what an admin change set, never the
// password itself.
func userChanges(old, cur *store.User, password bool) string {
	var out []string
	add := func(changed bool, format string, v any) {
		if changed {
			out = append(out, fmt.Sprintf(format, v))
		}
	}
	add(old.Name != "" && old.Name != cur.Name, "name %q", cur.Name)
	add(old.Enabled != cur.Enabled, "enabled %v", cur.Enabled)
	add(old.DestinationID != cur.DestinationID, "destination %d", cur.DestinationID)
	// the page sends the accounts in its own order: only the set counts
	add(!slices.Equal(sortedIDs(old.Accounts), sortedIDs(cur.Accounts)), "accounts %v", sortedIDs(cur.Accounts))
	add(old.QuotaDay != cur.QuotaDay, "quota per day %s", limitText(cur.QuotaDay, ""))
	add(old.QuotaMonth != cur.QuotaMonth, "quota per month %s", limitText(cur.QuotaMonth, ""))
	add(old.RateLimit != cur.RateLimit, "rate limit %s", limitText(cur.RateLimit, "/s"))
	add(old.MaxJobs != cur.MaxJobs, "max jobs %d", cur.MaxJobs)
	add(old.ShowAccounts != cur.ShowAccounts, "sees his accounts %v", cur.ShowAccounts)
	if password {
		out = append(out, "password")
	}
	return strings.Join(out, ", ")
}

func (a *app) handleAddUser(w http.ResponseWriter, r *http.Request) {
	in := readUserInput(w, r)
	if in == nil {
		return
	}
	if in.Name == nil || in.Password == nil || *in.Password == "" {
		writeJSON(w, http.StatusBadRequest, apiError{"name and password are required"})
		return
	}
	u := &store.User{Role: "user", Enabled: true, Accounts: []int64{}}
	hash, err := a.apply(r.Context(), u, in)
	if err == nil {
		err = a.db.AddUser(r.Context(), u, hash)
	}
	if err != nil {
		writeUserError(w, err)
		return
	}
	log.Printf("user %q added by %s: %s", u.Name, me(r).Name, userChanges(&store.User{}, u, false))
	a.events.publish("users", map[string]int64{"id": u.ID})
	writeJSON(w, http.StatusCreated, a.userView(r.Context(), u))
}

func (a *app) userParam(w http.ResponseWriter, r *http.Request) *store.User {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{"bad id"})
		return nil
	}
	u, err := a.db.User(r.Context(), id)
	if err != nil {
		writeUserError(w, err)
		return nil
	}
	return u
}

func (a *app) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	u := a.userParam(w, r)
	if u == nil {
		return
	}
	in := readUserInput(w, r)
	if in == nil {
		return
	}
	before := *u
	hash, err := a.apply(r.Context(), u, in)
	if err == nil {
		err = a.db.UpdateUser(r.Context(), u, hash)
	}
	if err != nil {
		writeUserError(w, err)
		return
	}
	u.HasPassword = u.HasPassword || hash != ""
	if ch := userChanges(&before, u, hash != ""); ch != "" {
		log.Printf("user %q changed by %s: %s", before.Name, me(r).Name, ch)
	}
	if u.ID == a.admin.ID {
		a.admin.Name = u.Name
	}
	// a new password or a disabled user ends his other logins
	if hash != "" || !u.Enabled {
		keep := ""
		if u.ID == me(r).ID {
			keep = sessionHash(r)
		}
		if err := a.db.DeleteUserSessions(r.Context(), u.ID, keep); err != nil {
			log.Printf("sessions of %d: %v", u.ID, err)
		}
	}
	// new limits apply to the running transfers and the waiting jobs
	a.engine.SetUserRate(u.ID, u.RateLimit)
	a.engine.Wake() // more jobs at once may start now
	woken := false
	for _, kind := range []string{"user_quota", "user_disabled"} {
		ids, err := a.db.WakePostponed(r.Context(), kind)
		if err != nil {
			log.Printf("wake %s: %v", kind, err)
		}
		for _, id := range ids {
			a.notify(id)
			woken = true
		}
	}
	if woken {
		a.engine.Wake()
	}
	a.events.publish("users", map[string]int64{"id": u.ID})
	writeJSON(w, http.StatusOK, a.userView(r.Context(), u))
}

func (a *app) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	u := a.userParam(w, r)
	if u == nil {
		return
	}
	if u.IsAdmin() {
		writeJSON(w, http.StatusBadRequest, apiError{"the admin cannot be deleted"})
		return
	}
	// his jobs go with him: the unfinished ones are canceled first, and
	// what they leave behind (partial files, torrents at the debrid
	// service) is removed once their runs have ended
	jobs, err := a.db.UserJobs(r.Context(), u.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	var runs []<-chan struct{}
	var stopped []*store.Job
	var temps []*tempFile
	for _, j := range jobs {
		switch j.State {
		case store.StateDone:
			continue
		case store.StateFailed, store.StateCanceled:
		default:
			if err := a.db.Cancel(r.Context(), j.ID); err == nil {
				runs = append(runs, a.engine.Cancel(j.ID))
				stopped = append(stopped, j)
			}
		}
		// the destination is read now: it may go with the user
		if t := a.tempOf(r.Context(), j); t != nil {
			temps = append(temps, t)
		}
	}
	if err := a.db.DeleteUser(r.Context(), u.ID); err != nil {
		writeUserError(w, err)
		return
	}
	log.Printf("user %q deleted by %s with %d job(s), %d unfinished canceled", u.Name, me(r).Name, len(jobs), len(stopped))
	for _, j := range jobs {
		a.events.publish("removed", map[string]int64{"id": j.ID})
	}
	go func() {
		for _, done := range runs {
			<-done
		}
		for _, j := range stopped {
			a.engine.DropTorrent(j)
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		for _, t := range temps {
			a.dropTemp(ctx, t)
		}
	}()
	a.events.publish("users", map[string]int64{"id": u.ID})
	w.WriteHeader(http.StatusNoContent)
}
