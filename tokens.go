package main

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/store"
)

// A user may make one token to add downloads from elsewhere (a script, a
// phone): POST /api/jobs with "Authorization: Bearer <token>". The token
// does nothing else. wdd keeps its hash only: it is shown once, when made.

// tokenPrefix starts every token, to tell it from a password.
const tokenPrefix = "wdd_"

func newToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(b)
}

type tokenView struct {
	Active    bool       `json:"active"`
	CreatedAt *time.Time `json:"created_at,omitempty"`
	// Token is given once, in the answer that makes it
	Token string `json:"token,omitempty"`
}

func (a *app) handleToken(w http.ResponseWriter, r *http.Request) {
	at, err := a.db.APIToken(r.Context(), me(r).ID)
	if err != nil {
		serverError(w, err)
		return
	}
	v := tokenView{}
	if !at.IsZero() {
		v.Active, v.CreatedAt = true, &at
	}
	writeJSON(w, http.StatusOK, v)
}

// handleNewToken makes the token of the user. 409 when he has one: it must
// be deleted first.
func (a *app) handleNewToken(w http.ResponseWriter, r *http.Request) {
	if noDownload(w, r) {
		return
	}
	u := me(r)
	if a.directUser(r.Context(), u.ID) {
		writeJSON(w, http.StatusForbidden, apiError{"this account downloads with its browser: no token"})
		return
	}
	at, err := a.db.APIToken(r.Context(), u.ID)
	if err != nil {
		serverError(w, err)
		return
	}
	if !at.IsZero() {
		writeJSON(w, http.StatusConflict, apiError{"a token exists: delete it first"})
		return
	}
	tok := newToken()
	at, err = a.db.SetAPIToken(r.Context(), u.ID, hashToken(tok))
	if err != nil {
		serverError(w, err)
		return
	}
	log.Printf("token made by %s from %s", u.Name, clientIP(r))
	writeJSON(w, http.StatusCreated, tokenView{Active: true, CreatedAt: &at, Token: tok})
}

func (a *app) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	u := me(r)
	if err := a.db.DeleteAPIToken(r.Context(), u.ID); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("token deleted by %s from %s", u.Name, clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}

// tokenOrUser lets through a request with the token of a user, or else of
// a logged-in user.
func (a *app) tokenOrUser(next http.HandlerFunc) http.HandlerFunc {
	session := a.authed(next)
	return func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		if !strings.HasPrefix(h, "Bearer ") {
			session(w, r)
			return
		}
		tok := strings.TrimSpace(strings.TrimPrefix(h, "Bearer "))
		u, err := a.tokenUser(r.Context(), tok)
		if err != nil {
			if !errors.Is(err, store.ErrNotFound) {
				serverError(w, err)
				return
			}
			log.Printf("bad token from %s", clientIP(r))
			writeJSON(w, http.StatusUnauthorized, apiError{"invalid token"})
			return
		}
		// a download with the browser needs a page of the user: a link sent
		// from elsewhere would only wait for it
		if a.directUser(r.Context(), u.ID) {
			writeJSON(w, http.StatusForbidden, apiError{"this account downloads with its browser: no token"})
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), ctxUser, u)))
	}
}

// directUser tells whether the files of a user go to his browser (Direct
// Download): no token for him.
func (a *app) directUser(ctx context.Context, userID int64) bool {
	d, err := a.db.DestinationFor(ctx, userID)
	return err == nil && d.Kind == dest.KindDirect
}

func (a *app) tokenUser(ctx context.Context, tok string) (*store.User, error) {
	if !strings.HasPrefix(tok, tokenPrefix) || len(tok) > 100 {
		return nil, store.ErrNotFound
	}
	return a.db.UserByAPIToken(ctx, hashToken(tok))
}
