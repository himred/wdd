package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// The public address of wdd, as a site of the internet sees it: the state
// page shows it, to check that the downloads leave through the VPN.

// publicIPURL answers the address alone, as text.
var publicIPURL = "https://ifconfig.me/ip"

// publicIPFresh: how long an answer is shown before the next reading.
const publicIPFresh = time.Minute

type publicIPView struct {
	IP    string    `json:"ip,omitempty"`
	Error string    `json:"error,omitempty"`
	At    time.Time `json:"at"`
	Ms    int64     `json:"ms"`
}

var publicIP struct {
	sync.Mutex
	last publicIPView
}

var publicIPClient = &http.Client{Timeout: 10 * time.Second}

// readPublicIP asks the address, by the same route as the downloads.
func readPublicIP(ctx context.Context) publicIPView {
	start := time.Now()
	v := publicIPView{At: start}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, publicIPURL, nil)
	if err == nil {
		// the text answer, not the page for a browser
		req.Header.Set("User-Agent", "curl/8")
		var resp *http.Response
		resp, err = publicIPClient.Do(req)
		if err == nil {
			defer resp.Body.Close()
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
			s := strings.TrimSpace(string(b))
			switch {
			case resp.StatusCode != http.StatusOK:
				v.Error = "answer " + resp.Status
			case net.ParseIP(s) == nil:
				v.Error = "unreadable answer"
			default:
				v.IP = s
			}
		}
	}
	if err != nil {
		v.Error = err.Error()
	}
	v.Ms = time.Since(start).Milliseconds()
	return v
}

// handlePublicIP answers the public address, read again past a minute, to
// who sees the state page.
func (a *app) handlePublicIP(w http.ResponseWriter, r *http.Request) {
	if u := me(r); u != nil && !u.IsAdmin() && !u.ShowAccounts {
		writeJSON(w, http.StatusForbidden, apiError{"the state page is not open to this account"})
		return
	}
	publicIP.Lock()
	defer publicIP.Unlock()
	if publicIP.last.At.IsZero() || time.Since(publicIP.last.At) > publicIPFresh {
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		publicIP.last = readPublicIP(ctx)
		cancel()
	}
	writeJSON(w, http.StatusOK, publicIP.last)
}
