package main

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/himred/wdd/internal/store"
)

// Favorites are links a user keeps at hand, grouped, shown above his
// downloads. He writes them one per line: GROUP:NAME:URL, as "DL:ZT:https://
// zt.example". The group and the name are short labels, the rest of the line
// is the address (it may hold colons).

const (
	maxFavorites   = 200
	maxFavLabel    = 24
	maxFavText     = 64 << 10
	maxFavURL      = 2048
	favoriteFormat = "GROUP:NAME:URL"
)

type favLink struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

type favGroup struct {
	Name  string    `json:"name"`
	Links []favLink `json:"links"`
}

// favError tells which line is wrong and why.
type favError struct {
	Line int    // from 1, 0 for the whole text
	Kind string // format, label, url, too_many, too_long
	Msg  string
}

func (e *favError) Error() string {
	if e.Line == 0 {
		return e.Msg
	}
	return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
}

func favLabel(s string) bool {
	if s == "" || utf8.RuneCountInString(s) > maxFavLabel {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// parseFavorites reads the favorites of a user. Empty lines and lines
// starting with # are kept as written but give nothing. It returns the
// groups in the order of their first favorite, and the text to keep.
func parseFavorites(text string) ([]favGroup, string, *favError) {
	if len(text) > maxFavText {
		return nil, "", &favError{Kind: "too_long", Msg: "text too long"}
	}
	groups := []favGroup{}
	index := map[string]int{}
	var keep []string
	n := 0
	for i, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		keep = append(keep, line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.SplitN(line, ":", 3)
		// "ZT:https://..." lacks its group
		if len(parts) != 3 || strings.EqualFold(parts[1], "http") || strings.EqualFold(parts[1], "https") {
			return nil, "", &favError{i + 1, "format", "expected " + favoriteFormat}
		}
		group, name, link := strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), strings.TrimSpace(parts[2])
		if !favLabel(group) || !favLabel(name) {
			return nil, "", &favError{i + 1, "label", fmt.Sprintf("group and name: 1 to %d characters", maxFavLabel)}
		}
		u, err := url.Parse(link)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || len(link) > maxFavURL {
			return nil, "", &favError{i + 1, "url", "expected an http or https address"}
		}
		if n++; n > maxFavorites {
			return nil, "", &favError{Kind: "too_many", Msg: fmt.Sprintf("at most %d favorites", maxFavorites)}
		}
		k := strings.ToLower(group)
		g, ok := index[k]
		if !ok {
			g = len(groups)
			index[k] = g
			groups = append(groups, favGroup{Name: group})
		}
		groups[g].Links = append(groups[g].Links, favLink{name, u.String()})
	}
	return groups, strings.TrimSpace(strings.Join(keep, "\n")), nil
}

type favView struct {
	// Text: the user's own favorites
	Text string `json:"text"`
	// Groups: those of the admin, shown to everyone, then the user's
	Groups []favGroup `json:"groups"`
	// Shared: the admin's favorites are shown too
	Shared bool `json:"shared"`
}

// savedFavorites reads the favorites of a user; a wrong line (rules changed
// since) gives none.
func (a *app) savedFavorites(r *http.Request, userID int64) (string, []favGroup, error) {
	text, err := a.db.Favorites(r.Context(), userID)
	if err != nil {
		return "", nil, err
	}
	groups, _, fe := parseFavorites(text)
	if fe != nil {
		groups = []favGroup{}
	}
	return text, groups, nil
}

// mergeFavorites puts the user's favorites after those of the admin: a group
// of the same name gets them at its end, an address already there is not
// shown twice.
func mergeFavorites(shared, own []favGroup) []favGroup {
	out := make([]favGroup, 0, len(shared)+len(own))
	index := map[string]int{}
	seen := map[string]bool{}
	for _, list := range [][]favGroup{shared, own} {
		for _, g := range list {
			k := strings.ToLower(g.Name)
			i, ok := index[k]
			if !ok {
				i = len(out)
				index[k] = i
				out = append(out, favGroup{Name: g.Name, Links: []favLink{}})
			}
			for _, l := range g.Links {
				if seen[l.URL] {
					continue
				}
				seen[l.URL] = true
				out[i].Links = append(out[i].Links, l)
			}
		}
	}
	return slices.DeleteFunc(out, func(g favGroup) bool { return len(g.Links) == 0 })
}

// favView adds the admin's favorites to those of user u.
func (a *app) favView(r *http.Request, u *store.User, text string, own []favGroup) (favView, error) {
	if u.ID == a.admin.ID {
		return favView{text, own, false}, nil
	}
	_, shared, err := a.savedFavorites(r, a.admin.ID)
	if err != nil {
		return favView{}, err
	}
	return favView{text, mergeFavorites(shared, own), len(shared) > 0}, nil
}

func (a *app) handleFavorites(w http.ResponseWriter, r *http.Request) {
	u := me(r)
	text, own, err := a.savedFavorites(r, u.ID)
	if err == nil {
		var v favView
		if v, err = a.favView(r, u, text, own); err == nil {
			writeJSON(w, http.StatusOK, v)
			return
		}
	}
	serverError(w, err)
}

// handleSetFavorites saves the favorites of the user: {"text": "..."}. A
// wrong line gives 400 with its number and the kind of the error.
func (a *app) handleSetFavorites(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxFavText+4096)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"text": "..."}`})
		return
	}
	groups, text, fe := parseFavorites(in.Text)
	if fe != nil {
		writeJSON(w, http.StatusBadRequest, struct {
			Error string `json:"error"`
			Kind  string `json:"kind"`
			Line  int    `json:"line,omitempty"`
		}{fe.Error(), fe.Kind, fe.Line})
		return
	}
	u := me(r)
	if err := a.db.SetFavorites(r.Context(), u.ID, text); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("favorites of %s saved: %d group(s)", u.Name, len(groups))
	v, err := a.favView(r, u, text, groups)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
