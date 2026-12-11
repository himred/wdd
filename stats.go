package main

import (
	"cmp"
	"context"
	"log"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/himred/wdd/internal/store"
)

// History search and statistics of the finished jobs, hidden ones included.

func (a *app) handleHistory(w http.ResponseWriter, r *http.Request) {
	uid, ok := viewedUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	loc := clientZone(q.Get("tz"))
	f := store.HistoryFilter{
		UserID: uid,
		Query:  q.Get("q"),
		State:  q.Get("state"),
		Plugin: q.Get("plugin"),
		Sort:   q.Get("sort"),
		Desc:   q.Get("dir") != "asc",
		// the history shows when the jobs started
		ByStart: true,
	}
	switch q.Get("hidden") {
	case "visible":
		f.Hidden = 1
	case "hidden":
		f.Hidden = 2
	}
	if d, err := time.ParseInLocation(time.DateOnly, q.Get("from"), loc); err == nil {
		f.From = d
	}
	if d, err := time.ParseInLocation(time.DateOnly, q.Get("to"), loc); err == nil {
		f.To = d.AddDate(0, 0, 1)
	}
	f.Limit, _ = strconv.Atoi(q.Get("limit"))
	f.Offset, _ = strconv.Atoi(q.Get("offset"))
	page, err := a.db.History(r.Context(), f)
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"jobs":  a.view(page.Jobs...),
		"total": page.Total,
		"bytes": page.Bytes,
		"names": a.pluginNames(),
		"short": a.pluginShortNames(r.Context()),
	})
}

// pluginNames maps the debrid plugin ids to their names; "none" is a job that
// was never unrestricted.
func (a *app) pluginNames() map[string]string {
	names := map[string]string{"none": "Not unrestricted"}
	for _, in := range a.plugins.Infos() {
		names[in.ID] = cmp.Or(in.Name, in.ID)
	}
	return names
}

// pluginShortNames maps the debrid plugin ids to the name given to their
// account (RD, DL...), shorter than the service name. A plugin whose accounts
// have no name, or different ones, has none.
func (a *app) pluginShortNames(ctx context.Context) map[string]string {
	short := map[string]string{}
	accts, err := a.db.Accounts(ctx, a.admin.ID, false)
	if err != nil {
		log.Printf("history: accounts: %v", err)
		return short
	}
	seen := map[string]bool{}
	for _, ac := range accts {
		l := strings.TrimSpace(ac.Label)
		if v, ok := short[ac.Plugin]; seen[ac.Plugin] && (!ok || v != l) {
			delete(short, ac.Plugin)
			continue
		}
		if !seen[ac.Plugin] && l != "" {
			short[ac.Plugin] = l
		}
		seen[ac.Plugin] = true
	}
	return short
}

// clientZone is the time zone the browser gave, the server's otherwise.
func clientZone(name string) *time.Location {
	if name != "" {
		if loc, err := time.LoadLocation(name); err == nil {
			return loc
		}
	}
	return time.Local
}

// siteOf groups a link by site: its domain without the subdomains
// (a-12.1fichier.com -> 1fichier.com, example.co.uk stays whole).
func siteOf(link string) string {
	u, err := url.Parse(link)
	if err != nil || u.Hostname() == "" {
		return "?"
	}
	h := strings.ToLower(u.Hostname())
	parts := strings.Split(h, ".")
	n := 2
	if len(parts) >= 3 && len(parts[len(parts)-1]) == 2 && len(parts[len(parts)-2]) <= 3 {
		n = 3
	}
	if len(parts) > n {
		parts = parts[len(parts)-n:]
	}
	return strings.Join(parts, ".")
}

type statBucket struct {
	Start int64            `json:"start"` // Unix time the bucket begins
	Bytes map[string]int64 `json:"bytes"` // done volume by debrid plugin
	Done  int              `json:"done"`
	Fail  int              `json:"failed"`
	Rate  float64          `json:"rate"` // bytes/s over the done transfers
	secs  float64
	moved int64
}

type statRow struct {
	Key   string  `json:"key"`
	Bytes int64   `json:"bytes"`
	Count int     `json:"count"`
	Rate  float64 `json:"rate,omitempty"`
	secs  float64
	moved int64
}

type statTable map[string]*statRow

func (t statTable) add(key string, bytes int64, secs float64) *statRow {
	r := t[key]
	if r == nil {
		r = &statRow{Key: key}
		t[key] = r
	}
	r.Count++
	r.Bytes += bytes
	if secs > 0 {
		r.secs += secs
		r.moved += bytes
	}
	return r
}

// sorted lists the rows, largest volume first (or most frequent when no
// row has a volume).
func (t statTable) sorted() []*statRow {
	out := make([]*statRow, 0, len(t))
	for _, r := range t {
		if r.secs > 0 {
			r.Rate = float64(r.moved) / r.secs
		}
		out = append(out, r)
	}
	slices.SortFunc(out, func(a, b *statRow) int {
		if c := cmp.Compare(b.Bytes, a.Bytes); c != 0 {
			return c
		}
		if c := cmp.Compare(b.Count, a.Count); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return out
}

// handleStats aggregates the finished jobs of the last ?days= days (0 = since
// the first one), by day or, past three months, by month. ?back= moves the
// period that many days into the past; a single day goes by hour.
func (a *app) handleStats(w http.ResponseWriter, r *http.Request) {
	uid, ok := viewedUser(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	loc := clientZone(q.Get("tz"))
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	days, _ := strconv.Atoi(q.Get("days"))
	if back, _ := strconv.Atoi(q.Get("back")); back > 0 && days > 0 {
		today = today.AddDate(0, 0, -back)
	}
	from := today.AddDate(0, 0, -max(days, 1)+1)
	if days <= 0 {
		first, err := a.db.FirstFinished(r.Context(), uid)
		if err != nil {
			serverError(w, err)
			return
		}
		from = today
		if !first.IsZero() {
			first = first.In(loc)
			from = time.Date(first.Year(), first.Month(), first.Day(), 0, 0, 0, 0, loc)
		}
	}
	// days the period covers; the first month may start before it
	span := int(math.Round(today.Sub(from).Hours()/24)) + 1
	monthly := span > 92
	hourly := span == 1
	first := from
	if monthly {
		first = time.Date(from.Year(), from.Month(), 1, 0, 0, 0, 0, loc)
	}
	// end is the start of the day after the period, excluded
	end := today.AddDate(0, 0, 1)
	next := func(t time.Time) time.Time {
		switch {
		case monthly:
			return t.AddDate(0, 1, 0)
		case hourly:
			// absolute hours: a day of a clock change has 23 or 25
			return t.Add(time.Hour)
		}
		return t.AddDate(0, 0, 1)
	}

	jobs, err := a.db.Finished(r.Context(), uid, from)
	if err != nil {
		serverError(w, err)
		return
	}

	buckets := []*statBucket{}
	starts := []time.Time{}
	for t := first; t.Before(end); t = next(t) {
		buckets = append(buckets, &statBucket{Start: t.Unix(), Bytes: map[string]int64{}})
		starts = append(starts, t)
	}
	bucketOf := func(t time.Time) *statBucket {
		i, found := slices.BinarySearchFunc(starts, t, func(s, t time.Time) int { return s.Compare(t) })
		if !found {
			i--
		}
		if i < 0 || i >= len(buckets) || !t.Before(end) {
			return nil
		}
		return buckets[i]
	}

	type totals struct {
		Bytes    int64   `json:"bytes"`
		Done     int     `json:"done"`
		Failed   int     `json:"failed"`
		Canceled int     `json:"canceled"`
		Hidden   int     `json:"hidden"`
		Rate     float64 `json:"rate"`
		secs     float64
		moved    int64
	}
	var tot totals
	sites, plugins, users, errs := statTable{}, statTable{}, statTable{}, statTable{}
	userName := map[int64]string{}
	if uid == 0 {
		list, err := a.db.Users(r.Context())
		if err != nil {
			serverError(w, err)
			return
		}
		for _, u := range list {
			userName[u.ID] = u.Name
		}
	}

	for _, j := range jobs {
		end := j.UpdatedAt
		if j.FinishedAt != nil {
			end = *j.FinishedAt
		}
		b := bucketOf(end.In(loc))
		if b == nil {
			continue
		}
		if j.Hidden {
			tot.Hidden++
		}
		switch j.State {
		case store.StateFailed:
			tot.Failed++
			b.Fail++
			errs.add(cmp.Or(j.ErrorKind, "unknown"), 0, 0)
			continue
		case store.StateCanceled:
			tot.Canceled++
			continue
		}
		size := j.Size
		if size <= 0 {
			size = j.BytesDone
		}
		secs := 0.0
		if j.StartedAt != nil {
			secs = end.Sub(*j.StartedAt).Seconds()
		}
		plugin := cmp.Or(j.Plugin, "none")
		tot.Done++
		tot.Bytes += size
		b.Done++
		b.Bytes[plugin] += size
		if secs > 0 {
			tot.secs += secs
			tot.moved += size
			b.secs += secs
			b.moved += size
		}
		sites.add(siteOf(j.URL), size, secs)
		plugins.add(plugin, size, secs)
		if uid == 0 {
			users.add(cmp.Or(userName[j.UserID], "#"+strconv.FormatInt(j.UserID, 10)), size, secs)
		}
	}
	for _, b := range buckets {
		if b.secs > 0 {
			b.Rate = float64(b.moved) / b.secs
		}
	}
	if tot.secs > 0 {
		tot.Rate = float64(tot.moved) / tot.secs
	}

	unit := "day"
	switch {
	case monthly:
		unit = "month"
	case hourly:
		unit = "hour"
	}
	// hours the period covers so far, for the hourly mean
	hours := len(buckets)
	if hourly && now.Before(end) {
		hours = 0
		for _, t := range starts {
			if !t.After(now) {
				hours++
			}
		}
	}
	out := map[string]any{
		"from":    from.Unix(),
		"days":    span,
		"hours":   hours,
		"to":      end.Unix(),
		"unit":    unit,
		"buckets": buckets,
		"totals":  tot,
		"sites":   sites.sorted(),
		"plugins": plugins.sorted(),
		"errors":  errs.sorted(),
		"names":   a.pluginNames(),
	}
	if uid == 0 {
		out["users"] = users.sorted()
	}
	writeJSON(w, http.StatusOK, out)
}
