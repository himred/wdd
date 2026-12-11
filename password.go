package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"time"

	"golang.org/x/crypto/bcrypt"
)

// handleMyPassword changes the password of the logged-in user, who gives
// the current one. His other sessions end; this one stays.
func (a *app) handleMyPassword(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Current  string `json:"current"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"current", "password"}`})
		return
	}
	u := me(r)
	hash := u.PasswordHash()
	if hash == "" || bcrypt.CompareHashAndPassword([]byte(hash), []byte(in.Current)) != nil {
		log.Printf("password change refused for %s from %s: wrong current password", u.Name, clientIP(r))
		// same delay as a failed login: no faster guessing from a session
		loginMu.Lock()
		time.Sleep(time.Second)
		loginMu.Unlock()
		writeJSON(w, http.StatusForbidden, apiError{"wrong current password"})
		return
	}
	if err := checkPassword(in.Password); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{err.Error()})
		return
	}
	if in.Password == in.Current {
		writeJSON(w, http.StatusBadRequest, apiError{"same password"})
		return
	}
	h, err := bcrypt.GenerateFromPassword([]byte(in.Password), bcrypt.DefaultCost)
	if err == nil {
		err = a.db.ChangePassword(r.Context(), u.ID, string(h), sessionHash(r))
	}
	if err != nil {
		serverError(w, errors.Join(errors.New("password change"), err))
		return
	}
	log.Printf("password of %s changed from %s", u.Name, clientIP(r))
	w.WriteHeader(http.StatusNoContent)
}
