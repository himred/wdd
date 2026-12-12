// wdd - Web Direct Downloader.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata" // the browser's time zone, whatever the host has

	"golang.org/x/crypto/bcrypt"

	"github.com/himred/wdd/internal/dest"
	"github.com/himred/wdd/internal/engine"
	"github.com/himred/wdd/internal/plugin"
	"github.com/himred/wdd/internal/rename"
	"github.com/himred/wdd/internal/store"
)

const (
	version    = "1.1.1"
	apiVersion = 1
)

func main() {
	listen := flag.String("listen", envOr("WDD_LISTEN", ":8080"), "listen address")
	webDir := flag.String("web", envOr("WDD_WEB", "./web"), "web interface directory")
	stateDir := flag.String("state", envOr("WDD_STATE", "./state"), "state directory")
	pluginDir := flag.String("plugins", envOr("WDD_PLUGINS", "./plugins"), "plugins directory")
	skinsDir := flag.String("skins", envOr("WDD_SKINS", "./skins"), "skins directory (themes)")
	extDir := flag.String("extension", envOr("WDD_EXTENSION", "./extension"), "Chrome extension directory")
	flag.Parse()

	// every line of the logger goes to stderr and to the table log, once
	// the database is open
	sink := newLogSink()
	log.SetOutput(io.MultiWriter(os.Stderr, sink))

	// state files (database, key) are readable by wdd only
	syscall.Umask(0o077)
	if err := os.MkdirAll(*stateDir, 0o700); err != nil {
		log.Fatalf("state dir: %v", err)
	}
	plugin.SetUserAgent(defaultUserAgent())

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plugins := plugin.NewManager(*pluginDir)
	plugins.Reload()
	go plugins.Watch(ctx, 2*time.Second)

	key, err := store.LoadKey(os.Getenv("WDD_SECRET"), filepath.Join(*stateDir, "secret.key"))
	if err != nil {
		log.Fatalf("secret key: %v", err)
	}
	sealer, err := store.NewSealer(key)
	if err != nil {
		log.Fatalf("secret key: %v", err)
	}
	db, err := store.Open(filepath.Join(*stateDir, "wdd.db"), sealer)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()
	sink.start(db)
	defer sink.close()

	admin, err := db.EnsureAdmin(ctx, "admin")
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	if err := directDestination(ctx, db, admin); err != nil {
		log.Fatalf("database: %v", err)
	}
	if flag.Arg(0) == "passwd" {
		if err := passwd(ctx, db, flag.Arg(1)); err != nil {
			log.Fatalf("passwd: %v", err)
		}
		return
	}
	if err := importAccountsFile(ctx, db, admin.ID, filepath.Join(*stateDir, "accounts.json")); err != nil {
		log.Printf("accounts.json: %v", err)
	}
	if n, err := db.ResetInterrupted(ctx); err != nil {
		log.Fatalf("database: %v", err)
	} else if n > 0 {
		log.Printf("%d interrupted job(s) back in the queue", n)
	}

	agentKey, err := loadAgentKey(filepath.Join(*stateDir, "agent_ed25519"))
	if err != nil {
		log.Fatalf("agent key: %v", err)
	}
	a := &app{db: db, plugins: plugins, admin: admin, events: newHub(), tidier: newTidier(), alerts: newAlertBook(), agentKey: agentKey,
		accts: loadAccountStates(ctx, db, filepath.Join(*stateDir, "accounts_status.json")), renamer: rename.New(),
		skinsDir: *skinsDir, unpack: newUnpackers(*stateDir)}
	a.loadUserAgent(ctx)
	// off: no regular readings (a second server on the same accounts); an
	// admin change still reads the account
	pollEvery := defaultAccountPoll
	if v := os.Getenv("WDD_ACCOUNT_POLL"); v == "off" {
		pollEvery = 0
		log.Printf("accounts: no regular readings (WDD_ACCOUNT_POLL=off)")
	} else if v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < 5*time.Minute {
			log.Fatalf("WDD_ACCOUNT_POLL: off, or a duration of 5m at least, e.g. 30m")
		}
		pollEvery = d
	}
	if pollEvery > 0 {
		go a.pollAccounts(ctx, pollEvery)
	}
	dest.Agents.OnChange = a.agentChanged
	dest.Agents.OnRequest = a.agentRequest
	// each user runs his max_jobs; WDD_PARALLEL may bound them all together
	parallel, _ := strconv.Atoi(envOr("WDD_PARALLEL", "0"))
	a.engine = engine.New(db, a.unrestrict, parallel)
	a.engine.OnChange = a.notify
	a.engine.OnDone = a.tidyAfter
	a.engine.OnWritten = a.unpackWritten
	a.engine.BrowserOnline = a.events.online
	a.events.opened = a.pageOpened
	a.engine.Rename = a.renameFile
	a.engine.Debrid = debrid{a}
	a.engine.TorrentConfig = a.torrentSettings
	if v := os.Getenv("WDD_RATE_LIMIT"); v != "" {
		n, err := parseRate(v)
		if err != nil {
			log.Fatalf("WDD_RATE_LIMIT: %v", err)
		}
		a.engine.RateLimit = n
		log.Printf("rate limit: %d bytes/s per transfer", n)
	}
	go a.publishProgress(ctx)
	go a.recordUnpack(ctx)
	a.syncUnpack(ctx)
	go a.purgeOld(ctx)
	engineDone := make(chan struct{})
	go func() {
		a.engine.Run(ctx)
		close(engineDone)
	}()
	// WDD_MESSAGE: a short text shown in the top bar, e.g. DEV to tell a
	// second server from the production one
	message := strings.TrimSpace(os.Getenv("WDD_MESSAGE"))
	if r := []rune(message); len(r) > 40 {
		message = string(r[:40])
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/version", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"name": "wdd", "version": version, "api": apiVersion,
			"client_image": envOr("WDD_CLIENT_IMAGE", "wdd-client"), "message": message})
	})
	a.routes(mux)
	mux.HandleFunc("GET /wdd-chrome.zip", a.authed(extensionHandler(*extDir)))
	a.i18n = newI18n(*webDir)
	mux.Handle("/", a.pages(staticHandler(*webDir)))

	srv := &http.Server{
		Addr: *listen,
		// the cookie is also sent by the other sites of the same domain
		// (SameSite=Lax): refuse the requests a page of another origin makes
		Handler:           crossOrigin(mux),
		ReadHeaderTimeout: 10 * time.Second,
		// requests end with the daemon (event streams would hold the shutdown)
		BaseContext: func(net.Listener) context.Context { return ctx },
	}

	go func() {
		log.Printf("wdd %s listening on %s (web %s, state %s)", version, *listen, *webDir, *stateDir)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("listen: %v", err)
		}
	}()

	<-ctx.Done()
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(shut); err != nil {
		log.Printf("shutdown: %v", err)
	}
	dest.Agents.CloseAll()
	<-engineDone
	a.stopUnpack()
	log.Print("stopped")
}

// passwd sets the password of a user, read on the standard input (first
// line): "wdd passwd admin" when the admin password is lost.
func passwd(ctx context.Context, db *store.Store, name string) error {
	if name == "" {
		return errors.New("usage: wdd passwd <user>")
	}
	u, err := db.UserByName(ctx, name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if term, _ := os.Stdin.Stat(); term != nil && term.Mode()&os.ModeCharDevice != 0 {
		fmt.Fprintf(os.Stderr, "new password for %s: ", u.Name)
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return err
	}
	pw := strings.TrimRight(line, "\r\n")
	if err := checkPassword(pw); err != nil {
		return err
	}
	h, err := bcrypt.GenerateFromPassword([]byte(pw), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	if err := db.SetPassword(ctx, u.ID, string(h)); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "password of %s changed, sessions ended\n", u.Name)
	return nil
}

// staticHandler serves the interface files from disk. HTML is always
// revalidated; other files rely on ?v= in their URL.
func staticHandler(dir string) http.Handler {
	fs := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch filepath.Ext(p) {
		case ".html":
			w.Header().Set("Cache-Control", "no-cache")
		case ".js", ".css":
			w.Header().Set("Content-Type", staticTypes[filepath.Ext(p)])
		}
		if strings.HasSuffix(p, "/") {
			w.Header().Set("Cache-Control", "no-cache")
		}
		fs.ServeHTTP(w, r)
	})
}

// staticTypes: the types of the scripts and styles, without a charset (they
// are ASCII): the proxy in front decides how long browsers keep a file from
// the exact type.
var staticTypes = map[string]string{".js": "application/javascript", ".css": "text/css"}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("json: %v", err)
	}
}

// parseRate reads a rate in bytes per second: "500K", "20M", "1G" (powers of 1024) or a number.
func parseRate(v string) (int64, error) {
	v = strings.TrimSpace(strings.ToUpper(v))
	mul := int64(1)
	switch {
	case strings.HasSuffix(v, "K"):
		mul, v = 1<<10, strings.TrimSuffix(v, "K")
	case strings.HasSuffix(v, "M"):
		mul, v = 1<<20, strings.TrimSuffix(v, "M")
	case strings.HasSuffix(v, "G"):
		mul, v = 1<<30, strings.TrimSuffix(v, "G")
	}
	n, err := strconv.ParseFloat(v, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("bad rate %q", v)
	}
	return int64(n * float64(mul)), nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
