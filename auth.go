package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/store"
)

const (
	sessionCookie = "wdd_session"
	// otherCookie keeps the other logins of the browser, for the account
	// selector: their tokens, separated by dots
	otherCookie = "wdd_other"
	sessionTTL  = 30 * 24 * time.Hour
	// a session in use is pushed back at most this often
	sessionTouch = time.Hour
)

type ctxKey int

const (
	ctxUser ctxKey = iota
	ctxSession
)

// me is the logged-in user of a request that went through authed.
func me(r *http.Request) *store.User {
	u, _ := r.Context().Value(ctxUser).(*store.User)
	return u
}

func sessionHash(r *http.Request) string {
	h, _ := r.Context().Value(ctxSession).(string)
	return h
}

func hashToken(tok string) string {
	sum := sha256.Sum256([]byte(tok))
	return hex.EncodeToString(sum[:])
}

// clientIP is the address of the browser, for the logs: the one given by the
// proxy in front of wdd, else the peer.
func clientIP(r *http.Request) string {
	if ip := r.Header.Get("X-Real-IP"); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// secure tells whether the browser reached wdd over HTTPS: directly, or
// through a proxy (a proxy that does not say so is assumed to serve HTTPS).
func secure(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	if p := r.Header.Get("X-Forwarded-Proto"); p != "" {
		return p == "https"
	}
	return r.Header.Get("X-Forwarded-For") != ""
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, tok string, expires time.Time) {
	setCookie(w, r, sessionCookie, tok, expires)
}

func setCookie(w http.ResponseWriter, r *http.Request, name, tok string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    tok,
		Path:     "/",
		Expires:  expires,
		MaxAge:   int(time.Until(expires).Seconds()),
		HttpOnly: true,
		Secure:   secure(r),
		SameSite: http.SameSiteLaxMode,
	})
}

func clearCookie(w http.ResponseWriter, r *http.Request, name string) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: secure(r), SameSite: http.SameSiteLaxMode})
}

// session returns the valid session of the request cookie, if any.
func (a *app) session(r *http.Request) (*store.Session, string, string) {
	return a.cookieSession(r, sessionCookie)
}

// cookieSession returns the valid session of a cookie, its token hash and
// its token.
func (a *app) cookieSession(r *http.Request, name string) (*store.Session, string, string) {
	c, err := r.Cookie(name)
	if err != nil || len(c.Value) < 20 || len(c.Value) > 100 {
		return nil, "", ""
	}
	h := hashToken(c.Value)
	s, err := a.db.SessionUser(r.Context(), h)
	if err != nil {
		if !errors.Is(err, store.ErrNotFound) {
			log.Printf("session: %v", err)
		}
		return nil, "", ""
	}
	return s, h, c.Value
}

// authed lets through the requests of a logged-in user (401 otherwise).
func (a *app) authed(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s, h, tok := a.session(r)
		if s == nil {
			writeJSON(w, http.StatusUnauthorized, apiError{"login required"})
			return
		}
		if time.Since(s.SeenAt) > sessionTouch {
			exp := time.Now().Add(sessionTTL)
			if err := a.db.TouchSession(r.Context(), h, exp); err == nil {
				setSessionCookie(w, r, tok, exp)
			}
		}
		ctx := context.WithValue(r.Context(), ctxUser, s.User)
		ctx = context.WithValue(ctx, ctxSession, h)
		next(w, r.WithContext(ctx))
	}
}

// adminOnly lets through the requests of the admin (403 for a user).
func (a *app) adminOnly(next http.HandlerFunc) http.HandlerFunc {
	return a.authed(func(w http.ResponseWriter, r *http.Request) {
		if !me(r).IsAdmin() {
			writeJSON(w, http.StatusForbidden, apiError{"admin only"})
			return
		}
		next(w, r)
	})
}

type meView struct {
	ID            int64  `json:"id"`
	Name          string `json:"name"`
	Role          string `json:"role"`
	DestinationID int64  `json:"destination_id"`
	OnExists      string `json:"on_exists"`
	// Prefs: the display preferences saved with the account
	Prefs map[string]string `json:"prefs"`
	// Torrents: the admin accepts torrents (set by /api/me only)
	Torrents bool `json:"torrents"`
	// Others are the other logins of the browser
	Others []otherView `json:"others"`
	// ShowAccounts: sees the state of the debrid accounts (the admin always)
	ShowAccounts bool `json:"show_accounts"`
	// Direct: the files go to the browser of the user, he has no token (set
	// by /api/me only)
	Direct bool `json:"direct"`
}

func viewMe(u *store.User) meView {
	return meView{ID: u.ID, Name: u.Name, Role: u.Role, DestinationID: u.DestinationID, OnExists: u.OnExists, Prefs: u.Prefs, Others: []otherView{},
		ShowAccounts: u.IsAdmin() || u.ShowAccounts}
}

// handleUpdateMe saves the settings a user chooses for himself, one or the
// other: {"on_exists": "refuse" | "overwrite" | "rename", "prefs": {name: value}}.
// The prefs given replace those of the same name, the others are kept.
func (a *app) handleUpdateMe(w http.ResponseWriter, r *http.Request) {
	var in struct {
		OnExists *string           `json:"on_exists"`
		Prefs    map[string]string `json:"prefs"`
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
	if err != nil || (in.OnExists == nil && in.Prefs == nil) ||
		(in.OnExists != nil && !store.ValidOnExists(*in.OnExists)) || !store.ValidPrefs(in.Prefs) {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"on_exists": "refuse" | "overwrite" | "rename", "prefs": {"speed" | "bar" | "history" | "tracking" | "lang": value}}`})
		return
	}
	lang, setLang := in.Prefs["lang"]
	if setLang && lang != "auto" && a.i18n != nil && !a.i18n.has(lang) {
		writeJSON(w, http.StatusBadRequest, apiError{"unknown language"})
		return
	}
	u := me(r)
	if in.OnExists != nil {
		if err := a.db.SetOnExists(r.Context(), u.ID, *in.OnExists); err != nil {
			serverError(w, err)
			return
		}
		u.OnExists = *in.OnExists
	}
	if len(in.Prefs) > 0 {
		p, err := a.db.SetPrefs(r.Context(), u.ID, in.Prefs)
		if err != nil {
			serverError(w, err)
			return
		}
		u.Prefs = p
		if setLang {
			setLangCookie(w, r, lang)
		}
	}
	var ch []string
	if in.OnExists != nil {
		ch = append(ch, "file already there: "+*in.OnExists)
	}
	for _, k := range slices.Sorted(maps.Keys(in.Prefs)) {
		ch = append(ch, k+" "+in.Prefs[k])
	}
	log.Printf("settings of %s changed: %s", u.Name, strings.Join(ch, ", "))
	writeJSON(w, http.StatusOK, viewMe(u))
}

// a failed login waits, one at a time, to slow down password guessing
var loginMu sync.Mutex

// dummyHash is compared when the user does not exist, so that the answer
// takes the same time.
var dummyHash, _ = bcrypt.GenerateFromPassword([]byte("wdd"), bcrypt.DefaultCost)

func (a *app) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
		// Add keeps the current login as the second one of the browser
		Add bool `json:"add"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"name", "password", "add"}`})
		return
	}
	u, err := a.db.UserByName(r.Context(), strings.TrimSpace(in.Name))
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		serverError(w, err)
		return
	}
	hash := dummyHash
	if u != nil && u.PasswordHash() != "" {
		hash = []byte(u.PasswordHash())
	}
	match := bcrypt.CompareHashAndPassword(hash, []byte(in.Password)) == nil
	if u == nil || u.PasswordHash() == "" || !match || !u.Enabled {
		log.Printf("login refused for %q from %s", in.Name, clientIP(r))
		loginMu.Lock()
		time.Sleep(time.Second)
		loginMu.Unlock()
		writeJSON(w, http.StatusUnauthorized, apiError{"bad credentials"})
		return
	}
	b := make([]byte, 32)
	rand.Read(b)
	tok := base64.RawURLEncoding.EncodeToString(b)
	exp := time.Now().Add(sessionTTL)
	if err := a.db.CreateSession(r.Context(), hashToken(tok), u.ID, exp, clientIP(r), r.UserAgent()); err != nil {
		serverError(w, err)
		return
	}
	if in.Add {
		a.keepLogins(w, r, u)
	}
	setSessionCookie(w, r, tok, exp)
	log.Printf("login %s from %s", u.Name, clientIP(r))
	writeJSON(w, http.StatusOK, viewMe(u))
}

// pages serves the interface: the application to a logged-in user, the
// login page otherwise.
func (a *app) pages(static http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/", "/index.html":
			if s, _, _ := a.session(r); s == nil {
				http.Redirect(w, r, "login", http.StatusFound)
				return
			}
		case "/history", "/stats", "/status", "/files", "/log", "/fake":
			// views of the application: the same page shows them
			if s, _, _ := a.session(r); s == nil {
				http.Redirect(w, r, "login", http.StatusFound)
				return
			}
			r.URL.Path = "/"
		case "/history.html", "/stats.html", "/status.html", "/files.html", "/log.html":
			http.Redirect(w, r, strings.TrimSuffix(r.URL.Path[1:], ".html"), http.StatusFound)
			return
		case "/login":
			// ?add=1: login of a second account, the current one is kept
			if s, _, _ := a.session(r); s != nil && r.URL.Query().Get("add") != "1" {
				http.Redirect(w, r, "./", http.StatusFound)
				return
			}
			r.URL.Path = "/login.html"
		case "/login.html":
			http.Redirect(w, r, "login", http.StatusFound)
			return
		}
		// /fake/3: three pretend downloads, at the page /fake (its files
		// are relative to the root)
		if n, ok := strings.CutPrefix(r.URL.Path, "/fake/"); ok {
			if c, err := strconv.Atoi(n); err == nil && c >= 1 && c <= 10 {
				http.Redirect(w, r, "../fake?n="+n, http.StatusFound)
				return
			}
		}
		if a.i18n != nil {
			switch {
			case r.URL.Path == "/" || r.URL.Path == "/index.html":
				a.servePage(w, r, "index.html")
				return
			case r.URL.Path == "/login.html":
				a.servePage(w, r, "login.html")
				return
			case strings.HasPrefix(r.URL.Path, "/i18n/") && strings.HasSuffix(r.URL.Path, ".js"):
				a.handleLangScript(w, r)
				return
			}
		}
		static.ServeHTTP(w, r)
	})
}
