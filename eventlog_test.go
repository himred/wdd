package main

import (
	"testing"

	"github.com/himred/wdd/internal/store"
)

// The lines as wdd writes them: a change of a log.Printf that breaks one
// shows here.
func TestClassifyLine(t *testing.T) {
	for _, c := range []struct {
		msg   string
		want  store.LogLine
		level string
	}{
		{`agent "HomeNAS" connected from 203.0.113.7`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogInfo},
		{`agent "HomeNAS" disconnected: failed to get reader: failed to read frame header: EOF`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogWarn},
		{`agent "Doudou" paired (SHA256:abc)`, store.LogLine{Kind: logDest, DestName: "Doudou"}, store.LogInfo},
		{`agent "Doudou" paired again`, store.LogLine{Kind: logDest, DestName: "Doudou"}, store.LogInfo},
		{`pairing 3 deleted`, store.LogLine{Kind: logDest}, store.LogInfo},
		{`destination "HomeNAS": max_jobs 3, rate_limit 0`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogInfo},
		{`speed test of "HomeNAS": 1000 bytes in 1.0 s, 1000 B/s`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogInfo},
		{`speed test of "HomeNAS" (file): timeout`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogWarn},
		{`carol deleted /Toy.Story.5.2026.Multi.mp4 on "HomeNAS"`, store.LogLine{Kind: logFile, UserName: "carol", DestName: "HomeNAS"}, store.LogInfo},
		{`carol moved /A trier/x.mkv to /Films/x_1.mkv on "HomeNAS"`, store.LogLine{Kind: logFile, UserName: "carol", DestName: "HomeNAS"}, store.LogInfo},
		{`carol queued /A trier/x.mkv for /Stock-Bob on "HomeNAS"`, store.LogLine{Kind: logFile, UserName: "carol", DestName: "HomeNAS"}, store.LogInfo},
		{`archive on "HomeNAS" by user 4: refused A trier/y.mkv: queue full`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogWarn},
		{`cleanup of "HomeNAS" for user 4: deleted /Films/x.mkv (10 bytes)`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogInfo},
		{`cleanup of "HomeNAS" for user 4: moved /A/x.mkv to /B/x.mkv`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogInfo},
		{`archive on "HomeNAS" by user 4: 2 file(s) from /A to /B, 2 moved, 0 queued, 0 refused`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogInfo},
		{`archive on "HomeNAS" by user 4: 2 file(s) from /A to /B, 1 moved, 0 queued, 1 refused`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogWarn},
		{`cleanup of "HomeNAS" for user 4: 1 deleted (10 bytes), 0 moved, 0 error(s)`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogInfo},
		{`cleanup of "HomeNAS" for user 4: 1 deleted (10 bytes), 0 moved, 2 error(s)`, store.LogLine{Kind: logFile, UserID: 4, DestName: "HomeNAS"}, store.LogWarn},
		{`cleanup of "HomeNAS": /x: denied`, store.LogLine{Kind: logFile, DestName: "HomeNAS"}, store.LogWarn},
		{`alert of user 2 on "HomeAlice": /Films holds 10 bytes, over 5`, store.LogLine{Kind: logFile, UserID: 2, DestName: "HomeAlice"}, store.LogWarn},
		{`job 12: done, 100 bytes -> /a.mp4`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: failed (link dead)`, store.LogLine{Kind: logJob, JobID: 12}, store.LogError},
		{`job 12: attempt 2 failed (timeout), retry at 10:00:00`, store.LogLine{Kind: logJob, JobID: 12}, store.LogWarn},
		{`job 12: requeue: database is locked`, store.LogLine{Kind: logJob, JobID: 12}, store.LogError},
		{`job 12: temporary file /.a.part kept on "HomeNAS": gone`, store.LogLine{Kind: logJob, JobID: 12}, store.LogWarn},
		{`job 12: alldebrid refused: unsupported: link not supported`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: realdebrid (RD 2) busy, at its limit of downloads`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: onefichier accepted: a.mkv (100 bytes)`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: AI rename a.WEB.mkv -> a.mkv (500 ms)`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: AI rename failed for a.mkv: timeout`, store.LogLine{Kind: logJob, JobID: 12}, store.LogWarn},
		{`carol deleted /Films/a b.mkv on "HomeNAS"`, store.LogLine{Kind: logFile, UserName: "carol", DestName: "HomeNAS"}, store.LogInfo},
		{`job 12: added by carol: https://1fichier.com/?abc`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: paused by carol`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: canceled by admin`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: transfer of a.mkv (100 bytes) from realdebrid to "HomeNAS"`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: waiting (offline: HomeNAS), next try at 10:00:00`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`job 12: direct download asked by carol from 1.2.3.4`, store.LogLine{Kind: logJob, JobID: 12}, store.LogInfo},
		{`login carol from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "carol"}, store.LogInfo},
		{`login refused for "ca rol" from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "ca rol"}, store.LogWarn},
		{`password of carol changed from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "carol"}, store.LogInfo},
		{`token made by carol from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "carol"}, store.LogInfo},
		{`switch admin -> carol from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "carol"}, store.LogInfo},
		{`bad token from 1.2.3.4`, store.LogLine{Kind: logAuth}, store.LogWarn},
		{`plugin realdebrid: loaded (Real-Debrid)`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`plugin realdebrid: load failed: syntax`, store.LogLine{Kind: logAccount}, store.LogError},
		{`cleanup realdebrid: 3 item(s) removed (120 ms)`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`cleanup realdebrid: 503`, store.LogLine{Kind: logAccount}, store.LogError},
		{`account realdebrid (RD 2): read failed in 300 ms: auth: bad token`, store.LogLine{Kind: logAccount}, store.LogWarn},
		{`account realdebrid (RD 2): read in 300 ms: premium, until 2027-01-02, traffic 10/100 GB`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`account onefichier added by admin (enabled true, max jobs 0, cleanup false)`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`account onefichier changed by admin: enabled false, credentials`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`account onefichier given to all users by admin: 2 added`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`accounts reordered by admin`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`accounts: read failed: database is locked`, store.LogLine{Kind: logAccount}, store.LogError},
		{`user "ca rol" added by admin: enabled true, destination 4`, store.LogLine{Kind: logUser, UserName: "ca rol"}, store.LogInfo},
		{`user "carol" deleted by admin with 3 job(s), 1 unfinished canceled`, store.LogLine{Kind: logUser, UserName: "carol"}, store.LogInfo},
		{`settings of ca rol changed: speed bits`, store.LogLine{Kind: logUser, UserName: "ca rol"}, store.LogInfo},
		{`favorites of carol saved: 2 group(s)`, store.LogLine{Kind: logUser, UserName: "carol"}, store.LogInfo},
		{`logout ca rol from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "ca rol"}, store.LogInfo},
		{`login ca rol from 1.2.3.4`, store.LogLine{Kind: logAuth, UserName: "ca rol"}, store.LogInfo},
		{`destination "HomeNAS" added by admin (agent)`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogInfo},
		{`destination "HomeNAS" deleted by admin`, store.LogLine{Kind: logDest, DestName: "HomeNAS"}, store.LogInfo},
		{`pairing 3 made by admin for "Doudou"`, store.LogLine{Kind: logDest, DestName: "Doudou"}, store.LogInfo},
		{`cleanup rules of user 4 saved by carol: /A after 30 day(s): delete`, store.LogLine{Kind: logFile, UserID: 4, UserDest: true}, store.LogInfo},
		{`cleanup of user 4 run by carol`, store.LogLine{Kind: logFile, UserID: 4, UserDest: true}, store.LogInfo},
		{`alert rules of user 4 saved by carol: /Films over 10 bytes`, store.LogLine{Kind: logFile, UserID: 4, UserDest: true}, store.LogInfo},
		{`alerts of user 4: unreachable`, store.LogLine{Kind: logFile, UserID: 4, UserDest: true}, store.LogError},
		{`ca rol deleted /x.mkv on "HomeNAS"`, store.LogLine{Kind: logFile, UserName: "ca rol", DestName: "HomeNAS"}, store.LogInfo},
		{`torrents: settings saved (enabled true, x, delete when done false)`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`api: database is locked`, store.LogLine{Kind: logServer}, store.LogError},
		{`engine: wake account_busy: database is locked`, store.LogLine{Kind: logServer}, store.LogError},
		{`session: database is locked`, store.LogLine{Kind: logServer}, store.LogError},
		{`accounts: state file /state/accounts_status.json: permission denied`, store.LogLine{Kind: logAccount}, store.LogError},
		{`accounts: state not saved for account 3: database is locked`, store.LogLine{Kind: logAccount}, store.LogError},
		{`accounts: state file /state/accounts_status.json moved into the database (7 reading(s))`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`plugins: bad pattern`, store.LogLine{Kind: logAccount}, store.LogError},
		{`torrents: database is locked`, store.LogLine{Kind: logAccount}, store.LogError},
		{`user agent: database is locked`, store.LogLine{Kind: logAccount}, store.LogError},
		{`user agent: "wdd/1.0"`, store.LogLine{Kind: logAccount}, store.LogInfo},
		{`job 12: no resume support, restarting from 0`, store.LogLine{Kind: logJob, JobID: 12}, store.LogWarn},
		{`rename: settings saved (enabled true, ready true)`, store.LogLine{Kind: logServer}, store.LogInfo},
		{`retention: 12 log line(s) older than 365 days removed`, store.LogLine{Kind: logServer}, store.LogInfo},
		{`retention: 3 finished job(s) older than 30 days removed from the history`, store.LogLine{Kind: logServer}, store.LogInfo},
		{`retention: settings saved by admin (history for ever, log 365 days, nightly cleanup off)`, store.LogLine{Kind: logServer}, store.LogInfo},
		{`retention: cleanup run by admin (history for ever, log 30 days): 0 finished job(s) and 120 log line(s) removed`, store.LogLine{Kind: logServer}, store.LogInfo},
		{`retention: purge of the log: database is locked`, store.LogLine{Kind: logServer}, store.LogError},
		{`wdd 1.0.7 listening on :8080 (web /srv/wdd/web, state /state)`, store.LogLine{Kind: logServer}, store.LogInfo},
	} {
		got := classifyLine(c.msg)
		c.want.Message, c.want.Level = c.msg, c.level
		if got != c.want {
			t.Errorf("%s:\n got  %+v\n want %+v", c.msg, got, c.want)
		}
	}
}

func TestLogSink(t *testing.T) {
	s := newLogSink()
	s.Write([]byte("2026/12/09 06:24:27 agent \"A\" connected from 1.2.3.4\n"))
	l := <-s.ch
	if l.Message != `agent "A" connected from 1.2.3.4` || l.DestName != "A" || l.At.IsZero() {
		t.Fatalf("%+v", l)
	}
	close(s.done)
	s.close()
	// after close: nothing queued, no panic
	s.Write([]byte("x\n"))
}
