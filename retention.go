package main

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"time"
)

// The retention of the traces, set by the admin: how many days the finished
// jobs (the history) and the lines of the log are kept, 0 for ever (the
// default). Setting "retention" (JSON). The old ones go once a day, at
// purgeHour, never right after a change: an admin who chose a wrong value
// has until then to set it back. The admin can also clean now.

const (
	retentionSetting = "retention"
	// maxRetention bounds a retention, in days (100 years).
	maxRetention = 36500
	// purgeHour is the hour of the day (local time) of the purge.
	purgeHour = 4
)

type retention struct {
	HistoryDays int `json:"history_days"`
	LogDays     int `json:"log_days"`
	// Nightly: the purge runs every night (the default).
	Nightly bool `json:"nightly"`
}

// nextPurge is the time of the first purge after t.
func nextPurge(t time.Time) time.Time {
	p := time.Date(t.Year(), t.Month(), t.Day(), purgeHour, 0, 0, 0, t.Location())
	if !p.After(t) {
		p = p.AddDate(0, 0, 1)
	}
	return p
}

func (a *app) retention(ctx context.Context) (retention, error) {
	c := retention{Nightly: true}
	v, err := a.db.Setting(ctx, retentionSetting)
	if err != nil || v == "" {
		return c, err
	}
	err = json.Unmarshal([]byte(v), &c)
	return c, err
}

// purgeOld drops the traces older than their retention, once a day at
// purgeHour. Not at start: a restart right after a wrong change would apply
// it at once.
func (a *app) purgeOld(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Until(nextPurge(time.Now()))):
		}
		a.purgeOnce(ctx, time.Now())
	}
}

func (a *app) purgeOnce(ctx context.Context, now time.Time) {
	c, err := a.retention(ctx)
	if err != nil {
		log.Printf("retention: %v", err)
		return
	}
	if !c.Nightly {
		return
	}
	jobs, lines := a.purge(ctx, c, now)
	if jobs > 0 {
		log.Printf("retention: %d finished job(s) older than %d days removed from the history", jobs, c.HistoryDays)
	}
	if lines > 0 {
		log.Printf("retention: %d log line(s) older than %d days removed", lines, c.LogDays)
	}
}

// cutoff is the time before which a retention of n days drops what is
// older than now; zero for ever.
func cutoff(n int, now time.Time) time.Time {
	if n <= 0 {
		return time.Time{}
	}
	return now.AddDate(0, 0, -n)
}

// purge removes what c drops at now: finished jobs and log lines removed.
func (a *app) purge(ctx context.Context, c retention, now time.Time) (jobs, lines int64) {
	var err error
	if t := cutoff(c.HistoryDays, now); !t.IsZero() {
		if jobs, err = a.db.PurgeHistory(ctx, t); err != nil && ctx.Err() == nil {
			log.Printf("retention: purge of the history: %v", err)
		}
	}
	if t := cutoff(c.LogDays, now); !t.IsZero() {
		if lines, err = a.db.PurgeLog(ctx, t); err != nil && ctx.Err() == nil {
			log.Printf("retention: purge of the log: %v", err)
		}
	}
	return jobs, lines
}

// purgeCount is what a purge would remove, for the confirmation; At is the
// time it was counted at, which the purge then uses so as to remove those
// very ones.
type purgeCount struct {
	History int64 `json:"history"`
	Log     int64 `json:"log"`
	At      int64 `json:"at"`
}

// handleRetentionPreview counts what the saved retention removes now.
func (a *app) handleRetentionPreview(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	c, err := a.retention(ctx)
	if err != nil {
		serverError(w, err)
		return
	}
	now := time.Now()
	p := purgeCount{At: now.Unix()}
	if t := cutoff(c.HistoryDays, now); !t.IsZero() {
		if p.History, err = a.db.OldHistory(ctx, t); err != nil {
			serverError(w, err)
			return
		}
	}
	if t := cutoff(c.LogDays, now); !t.IsZero() {
		if p.Log, err = a.db.OldLog(ctx, t); err != nil {
			serverError(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, p)
}

// handleRetentionClean purges now with the saved durations, once the admin
// has seen the counts: body {"at"} from the preview. The nightly purge and
// the setting are left as they are.
func (a *app) handleRetentionClean(w http.ResponseWriter, r *http.Request) {
	var p purgeCount
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&p); err != nil ||
		p.At <= 0 || time.Since(time.Unix(p.At, 0)) > time.Hour {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"at"}, from api/retention/preview less than an hour ago`})
		return
	}
	ctx := r.Context()
	c, err := a.retention(ctx)
	if err != nil {
		serverError(w, err)
		return
	}
	p.History, p.Log = a.purge(ctx, c, time.Unix(p.At, 0))
	log.Printf("retention: cleanup run by %s (history %s, log %s): %d finished job(s) and %d log line(s) removed",
		me(r).Name, daysText(c.HistoryDays), daysText(c.LogDays), p.History, p.Log)
	writeJSON(w, http.StatusOK, p)
}

func (a *app) handleRetention(w http.ResponseWriter, r *http.Request) {
	c, err := a.retention(r.Context())
	if err != nil {
		serverError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, c.view())
}

// handleUpdateRetention saves {"history_days", "log_days", "nightly"}, 0
// days for ever.
func (a *app) handleUpdateRetention(w http.ResponseWriter, r *http.Request) {
	c := retention{Nightly: true}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&c); err != nil ||
		c.HistoryDays < 0 || c.HistoryDays > maxRetention || c.LogDays < 0 || c.LogDays > maxRetention {
		writeJSON(w, http.StatusBadRequest, apiError{`body must be {"history_days", "log_days", "nightly"}: 0 (for ever) to 36500 days`})
		return
	}
	b, _ := json.Marshal(c)
	if err := a.db.SetSetting(r.Context(), retentionSetting, string(b)); err != nil {
		serverError(w, err)
		return
	}
	log.Printf("retention: settings saved by %s (history %s, log %s, nightly cleanup %s)", me(r).Name,
		daysText(c.HistoryDays), daysText(c.LogDays), onOff(c.Nightly))
	writeJSON(w, http.StatusOK, c.view())
}

// retentionView is the setting as the page shows it, with the time of the
// next nightly purge (Unix seconds): the page gives its hour in the time of
// the browser.
type retentionView struct {
	retention
	NextPurge int64 `json:"next_purge"`
}

func (c retention) view() retentionView {
	return retentionView{c, nextPurge(time.Now()).Unix()}
}

func onOff(b bool) string {
	if b {
		return "on"
	}
	return "off"
}

func daysText(n int) string {
	if n == 0 {
		return "for ever"
	}
	return strconv.Itoa(n) + " days"
}
