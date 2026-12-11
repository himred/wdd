package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"

	"github.com/himred/wdd/internal/plugin"
)

// The User-Agent the debrid services see: on the requests of the plugins
// (unless a plugin sets its own) and on the download of the direct links.
// Setting "user_agent", empty for the default.

const userAgentSetting = "user_agent"

// maxUserAgent bounds the setting.
const maxUserAgent = 300

func defaultUserAgent() string { return "wdd/" + version }

// validUserAgent: printable ASCII, a header value.
func validUserAgent(s string) bool {
	if len(s) > maxUserAgent {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// loadUserAgent applies the saved setting, at start.
func (a *app) loadUserAgent(ctx context.Context) {
	v, err := a.db.Setting(ctx, userAgentSetting)
	if err != nil {
		log.Printf("user agent: %v", err)
		return
	}
	if v != "" && validUserAgent(v) {
		plugin.SetUserAgent(v)
	}
}

type userAgentView struct {
	// UserAgent: the one set, "" for the default
	UserAgent string `json:"user_agent"`
	Default   string `json:"default"`
}

func (a *app) handleUserAgent(w http.ResponseWriter, r *http.Request) {
	v, err := a.db.Setting(r.Context(), userAgentSetting)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, userAgentView{v, defaultUserAgent()})
}

// handleUpdateUserAgent saves {"user_agent"}: "" goes back to the default.
func (a *app) handleUpdateUserAgent(w http.ResponseWriter, r *http.Request) {
	var in struct {
		UserAgent string `json:"user_agent"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"user_agent"}`})
		return
	}
	ua := strings.TrimSpace(in.UserAgent)
	if !validUserAgent(ua) {
		writeJSON(w, http.StatusBadRequest, apiError{"user_agent: printable ASCII, 300 characters at most"})
		return
	}
	if err := a.db.SetSetting(r.Context(), userAgentSetting, ua); err != nil {
		serverError(w, err)
		return
	}
	if ua == "" {
		plugin.SetUserAgent(defaultUserAgent())
	} else {
		plugin.SetUserAgent(ua)
	}
	log.Printf("user agent: %q", plugin.UserAgent())
	writeJSON(w, http.StatusOK, userAgentView{ua, defaultUserAgent()})
}
