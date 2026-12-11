package main

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/himred/wdd/internal/store"
)

// Several logins in one browser, for the account selector: the current one
// in the session cookie, the others in otherCookie. Each login keeps its own
// rights: passing to another account is only a change of cookie.

// maxLogins bounds the other logins a browser keeps.
const maxLogins = 8

// login is a valid session of the browser with its token.
type login struct {
	s   *store.Session
	tok string
}

type otherView struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
	Role string `json:"role"`
}

func viewOthers(ls []login) []otherView {
	out := make([]otherView, len(ls))
	for i, l := range ls {
		out[i] = otherView{l.s.User.ID, l.s.User.Name, l.s.User.Role}
	}
	return out
}

// otherLogins returns the valid other logins of the browser, one per user,
// without those of user skip.
func (a *app) otherLogins(r *http.Request, skip int64) []login {
	c, err := r.Cookie(otherCookie)
	if err != nil {
		return nil
	}
	seen := map[int64]bool{skip: true}
	var out []login
	for _, tok := range strings.Split(c.Value, ".") {
		if len(tok) < 20 || len(tok) > 100 {
			continue
		}
		s, err := a.db.SessionUser(r.Context(), hashToken(tok))
		if err != nil || seen[s.User.ID] {
			continue
		}
		seen[s.User.ID] = true
		out = append(out, login{s, tok})
		if len(out) == maxLogins {
			break
		}
	}
	return out
}

// setOthers writes the other logins of the browser.
func setOthers(w http.ResponseWriter, r *http.Request, ls []login) {
	if len(ls) == 0 {
		clearCookie(w, r, otherCookie)
		return
	}
	toks := make([]string, len(ls))
	exp := time.Time{}
	for i, l := range ls {
		toks[i] = l.tok
		if l.s.Expires.After(exp) {
			exp = l.s.Expires
		}
	}
	setCookie(w, r, otherCookie, strings.Join(toks, "."), exp)
}

// without returns ls without the login of user id.
func without(ls []login, id int64) []login {
	return slices.DeleteFunc(slices.Clone(ls), func(l login) bool { return l.s.User.ID == id })
}

// keepLogins keeps the current login of the browser among the others when
// user u logs in on top of it ("add an account"). A previous login of u is
// replaced by the new one.
func (a *app) keepLogins(w http.ResponseWriter, r *http.Request, u *store.User) {
	cur, curHash, curTok := a.session(r)
	others := a.otherLogins(r, 0)
	for _, l := range others {
		if l.s.User.ID == u.ID {
			a.db.DeleteSession(r.Context(), hashToken(l.tok))
		}
	}
	others = without(others, u.ID)
	if cur != nil {
		if cur.User.ID == u.ID {
			a.db.DeleteSession(r.Context(), curHash)
		} else {
			others = append([]login{{cur, curTok}}, without(others, cur.User.ID)...)
		}
	}
	if len(others) > maxLogins {
		for _, l := range others[maxLogins:] {
			a.db.DeleteSession(r.Context(), hashToken(l.tok))
		}
		others = others[:maxLogins]
	}
	setOthers(w, r, others)
}

func (a *app) handleMe(w http.ResponseWriter, r *http.Request) {
	u := me(r)
	v := viewMe(u)
	v.Torrents = a.torrentsEnabled(r.Context())
	v.Others = viewOthers(a.otherLogins(r, u.ID))
	v.Direct = a.directUser(r.Context(), u.ID)
	writeJSON(w, http.StatusOK, v)
}

// handleSwitch passes to another login of the browser: {"user": id}. The
// current login joins the others. 409 when that login is gone (expired,
// ended): the interface then asks for a login.
func (a *app) handleSwitch(w http.ResponseWriter, r *http.Request) {
	cur, _, curTok := a.session(r)
	if cur == nil {
		writeJSON(w, http.StatusUnauthorized, apiError{"login required"})
		return
	}
	var in struct {
		User int64 `json:"user"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"user": id}`})
		return
	}
	others := a.otherLogins(r, cur.User.ID)
	i := slices.IndexFunc(others, func(l login) bool { return l.s.User.ID == in.User })
	if i < 0 {
		setOthers(w, r, others)
		writeJSON(w, http.StatusConflict, apiError{"this account is no longer logged in"})
		return
	}
	next := others[i]
	exp := time.Now().Add(sessionTTL)
	if err := a.db.TouchSession(r.Context(), hashToken(next.tok), exp); err != nil {
		serverError(w, err)
		return
	}
	rest := append([]login{{cur, curTok}}, without(others, next.s.User.ID)...)
	setSessionCookie(w, r, next.tok, exp)
	setOthers(w, r, rest)
	log.Printf("switch %s -> %s from %s", cur.User.Name, next.s.User.Name, clientIP(r))
	v := viewMe(next.s.User)
	v.Others = viewOthers(rest)
	writeJSON(w, http.StatusOK, v)
}

// handleLogout ends the current login, or every login of the browser with
// {"all": true}. When other logins remain, the first one becomes current and
// the answer is 200 with it; 204 when none is left.
func (a *app) handleLogout(w http.ResponseWriter, r *http.Request) {
	var in struct {
		All bool `json:"all"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be empty or {"all": true}`})
		return
	}
	var curID int64
	if cur, h, _ := a.session(r); cur != nil {
		curID = cur.User.ID
		log.Printf("logout %s from %s", cur.User.Name, clientIP(r))
		if err := a.db.DeleteSession(r.Context(), h); err != nil {
			log.Printf("logout: %v", err)
		}
	} else if c, err := r.Cookie(sessionCookie); err == nil {
		a.db.DeleteSession(r.Context(), hashToken(c.Value))
	}
	others := a.otherLogins(r, curID)
	if in.All || len(others) == 0 {
		for _, l := range others {
			a.db.DeleteSession(r.Context(), hashToken(l.tok))
		}
		clearCookie(w, r, sessionCookie)
		clearCookie(w, r, otherCookie)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	next := others[0]
	exp := time.Now().Add(sessionTTL)
	if err := a.db.TouchSession(r.Context(), hashToken(next.tok), exp); err != nil {
		serverError(w, err)
		return
	}
	setSessionCookie(w, r, next.tok, exp)
	setOthers(w, r, others[1:])
	v := viewMe(next.s.User)
	v.Others = viewOthers(others[1:])
	writeJSON(w, http.StatusOK, v)
}
