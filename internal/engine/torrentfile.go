package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/himred/wdd/internal/store"
	"github.com/himred/wdd/internal/torrent"
)

// A link to a .torrent file (a torrent site gives one) is read by wdd, then
// the job goes on with the magnet link of the file: no debrid service takes
// such a link as a file host link.

// torrentFetchTimeout bounds the reading of a .torrent file.
const torrentFetchTimeout = 30 * time.Second

// torrentFileLink tells whether a web link may give a .torrent file: its
// path names a torrent.
func torrentFileLink(s string) bool {
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return false
	}
	return strings.Contains(strings.ToLower(u.Path), "torrent")
}

// publicOnly refuses the connections to the addresses of the local networks:
// the link comes from a user.
var publicOnly = func(network, address string, _ syscall.RawConn) error {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return err
	}
	ip := net.ParseIP(host)
	if ip == nil || ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() || ip.IsMulticast() {
		return fmt.Errorf("address %s refused", host)
	}
	return nil
}

var torrentClient = &http.Client{
	Timeout: torrentFetchTimeout,
	Transport: &http.Transport{
		Proxy:               http.ProxyFromEnvironment,
		DialContext:         (&net.Dialer{Timeout: 10 * time.Second, Control: func(n, a string, c syscall.RawConn) error { return publicOnly(n, a, c) }}).DialContext,
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        4,
		IdleConnTimeout:     30 * time.Second,
	},
	CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		return nil
	},
}

// errNotTorrent: the link gives something else than a .torrent file.
var errNotTorrent = errors.New("not a torrent file")

// fetchTorrent reads a .torrent file behind a web link.
func fetchTorrent(ctx context.Context, link string) (*torrent.Magnet, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return nil, errNotTorrent
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0 Safari/537.36")
	req.Header.Set("Accept", "application/x-bittorrent, */*;q=0.8")
	resp, err := torrentClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, torrent.MaxFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || data[0] != 'd' {
		return nil, errNotTorrent
	}
	m, err := torrent.FromFile(data)
	if err != nil {
		return nil, errNotTorrent
	}
	return m, nil
}

// torrentFromLink turns the job of a link to a .torrent file into the job of
// its magnet link. A link that gives something else stays a file host link;
// a link that cannot be read is tried again later.
func (e *Engine) torrentFromLink(ctx context.Context, j *store.Job) *jobError {
	m, err := fetchTorrent(ctx, j.URL)
	if errors.Is(err, errNotTorrent) {
		return nil
	}
	if err != nil {
		if ctx.Err() != nil {
			return retryable("internal", "%v", ctx.Err())
		}
		return retryable("torrent", "torrent file: %v", err)
	}
	magnet := m.String()
	if err := e.db.SetURL(ctx, j.ID, magnet); err != nil {
		return retryable("internal", "job: %v", err)
	}
	if j.Name == "" && m.Name != "" {
		if err := e.db.SetMeta(ctx, j.ID, m.Name, j.Size); err == nil {
			j.Name = m.Name
		}
	}
	log.Printf("job %d: torrent file %s -> %s", j.ID, m.Name, m.Hash)
	j.URL = magnet
	return nil
}
