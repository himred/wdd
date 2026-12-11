// Package plugin runs debrid service plugins written in JavaScript (goja).
//
// A plugin is one .js file in the plugins directory. It fills `exports`:
//
//	exports.name = "Display name";
//	exports.supports = function (url) { return true; };            // optional
//	exports.unrestrict = function (url, account) { return {...}; }; // required
//	exports.account = function (account) { return {...}; };        // optional
//	exports.torrentAdd, torrentInfo, torrentSelect, torrentDelete   // optional
//	                                  (torrentSelect: when files can be chosen)
//	exports.cleanup = function (account, keep) { return removed; }  // optional
//
// The runtime provides `http`, `err` (typed errors) and `log`.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/dop251/goja"
)

// Kind is the type of a plugin error. The core decides what to do with it:
// retry, switch to the next debrid service, or give up.
type Kind string

const (
	ErrAuth        Kind = "auth"        // credentials refused, account locked or not allowed
	ErrQuota       Kind = "quota"       // traffic or download limit reached
	ErrHostDown    Kind = "host_down"   // file host unavailable or in maintenance
	ErrNotFound    Kind = "not_found"   // file deleted, unavailable or refused
	ErrUnsupported Kind = "unsupported" // link not handled by this service
	ErrTemporary   Kind = "temporary"   // try again later
	ErrUnknown     Kind = "unknown"     // error the plugin could not classify
	ErrInternal    Kind = "internal"    // plugin bug or invalid result
)

var kinds = map[string]Kind{
	string(ErrAuth): ErrAuth, string(ErrQuota): ErrQuota, string(ErrHostDown): ErrHostDown,
	string(ErrNotFound): ErrNotFound, string(ErrUnsupported): ErrUnsupported,
	string(ErrTemporary): ErrTemporary, string(ErrUnknown): ErrUnknown,
}

// Error is a typed error returned by a plugin call.
type Error struct {
	Plugin string `json:"plugin"`
	Kind   Kind   `json:"kind"`
	Msg    string `json:"message"`
}

func (e *Error) Error() string { return fmt.Sprintf("%s: %s: %s", e.Plugin, e.Kind, e.Msg) }

// Field is a credential a plugin asks for (exports.fields).
type Field struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Help        string `json:"help,omitempty"`
	URL         string `json:"url,omitempty"` // where to find the value
	Placeholder string `json:"placeholder,omitempty"`
	Secret      bool   `json:"secret,omitempty"`
	Optional    bool   `json:"optional,omitempty"`
	// I18n: the texts in other languages, by language code ("fr"); label,
	// help and placeholder above are in English
	I18n map[string]FieldText `json:"i18n,omitempty"`
}

// FieldText is a field in another language.
type FieldText struct {
	Label       string `json:"label,omitempty"`
	Help        string `json:"help,omitempty"`
	Placeholder string `json:"placeholder,omitempty"`
}

// DefaultFields is asked for when a plugin declares no field.
var DefaultFields = []Field{{Key: "token", Label: "Token", Secret: true}}

// Account holds the credentials of one debrid account (token, login...).
type Account map[string]string

// Link is a direct download link returned by unrestrict.
type Link struct {
	URL     string            `json:"url"`
	Name    string            `json:"name"`
	Size    int64             `json:"size"`
	Headers map[string]string `json:"headers,omitempty"`
	// Path is the place of the file in its torrent (links of torrentInfo).
	Path string `json:"path,omitempty"`
}

// Quota is one limit of an account (traffic per host, links per day...).
type Quota struct {
	Label string  `json:"label"`
	Used  float64 `json:"used"`
	Limit float64 `json:"limit"`
	Unit  string  `json:"unit"`
	// Period the quota counts over: day, week or month ("" unknown)
	Period string `json:"period,omitempty"`
	// Reset: when it starts again from zero, when the service tells
	Reset *time.Time `json:"reset,omitempty"`
}

// Quota periods.
var quotaPeriods = map[string]bool{"day": true, "week": true, "month": true}

// AccountInfo is the state of a debrid account.
type AccountInfo struct {
	Premium bool       `json:"premium"`
	Plan    string     `json:"plan,omitempty"`
	Expires *time.Time `json:"expires,omitempty"`
	Quotas  []Quota    `json:"quotas,omitempty"`
}

// Plugin is one loaded plugin. A goja runtime is not goroutine safe: calls
// are serialized by mu.
type Plugin struct {
	ID       string
	Name     string
	Site     string  // home page of the service (exports.site)
	Fields   []Field // credentials of an account
	File     string
	ModTime  time.Time
	LoadedAt time.Time

	mu         sync.Mutex
	vm         *goja.Runtime
	ctx        context.Context // context of the running call, used by http
	supports   goja.Callable
	unrestrict goja.Callable
	account    goja.Callable

	torrentAdd    goja.Callable
	torrentInfo   goja.Callable
	torrentSelect goja.Callable
	torrentDelete goja.Callable // optional among the torrent functions

	cleanup goja.Callable
}

// DefaultTimeout bounds one plugin call when the context has no deadline.
const DefaultTimeout = 60 * time.Second

// call runs fn under the plugin lock, with ctx available to http and the
// script interrupted when ctx ends.
func (p *Plugin) call(ctx context.Context, fn goja.Callable, args ...any) (goja.Value, error) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, DefaultTimeout)
		defer cancel()
	}
	p.ctx = ctx
	defer func() { p.ctx = nil }()

	stop := context.AfterFunc(ctx, func() { p.vm.Interrupt(ctx.Err()) })
	defer func() {
		stop()
		p.vm.ClearInterrupt()
	}()

	vals := make([]goja.Value, len(args))
	for i, a := range args {
		vals[i] = p.vm.ToValue(a)
	}
	v, err := fn(goja.Undefined(), vals...)
	if err != nil {
		return nil, p.convertErr(err)
	}
	return v, nil
}

// convertErr turns a JS exception into a typed *Error.
func (p *Plugin) convertErr(err error) error {
	var intr *goja.InterruptedError
	if errors.As(err, &intr) {
		return &Error{Plugin: p.ID, Kind: ErrTemporary, Msg: fmt.Sprintf("interrupted: %v", intr.Value())}
	}
	var ex *goja.Exception
	if errors.As(err, &ex) {
		if obj, ok := ex.Value().(*goja.Object); ok {
			if kv := obj.Get("kind"); kv != nil {
				if k, ok := kinds[kv.String()]; ok {
					msg := ""
					if mv := obj.Get("message"); mv != nil {
						msg = mv.String()
					}
					return &Error{Plugin: p.ID, Kind: k, Msg: msg}
				}
			}
		}
		return &Error{Plugin: p.ID, Kind: ErrInternal, Msg: ex.Error()}
	}
	return &Error{Plugin: p.ID, Kind: ErrInternal, Msg: err.Error()}
}

func (p *Plugin) internal(format string, a ...any) error {
	return &Error{Plugin: p.ID, Kind: ErrInternal, Msg: fmt.Sprintf(format, a...)}
}

// HasAccount reports whether the plugin implements account().
func (p *Plugin) HasAccount() bool { return p.account != nil }

// Supports tells if the plugin handles the link. Without supports() in the
// plugin, every link is accepted and unrestrict() decides.
func (p *Plugin) Supports(ctx context.Context, link string) (bool, error) {
	if p.supports == nil {
		return true, nil
	}
	v, err := p.call(ctx, p.supports, link)
	if err != nil {
		return false, err
	}
	return v.ToBoolean(), nil
}

// Unrestrict turns a file host link into a direct link.
func (p *Plugin) Unrestrict(ctx context.Context, link string, acct Account) (*Link, error) {
	v, err := p.call(ctx, p.unrestrict, link, map[string]string(acct))
	if err != nil {
		return nil, err
	}
	m, ok := exportMap(v)
	if !ok {
		return nil, p.internal("unrestrict returned %v, want an object", v)
	}
	l := &Link{URL: str(m["url"]), Name: str(m["name"]), Size: int64(num(m["size"]))}
	u, err := url.Parse(l.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, p.internal("unrestrict returned an invalid url %q", l.URL)
	}
	if h, ok := m["headers"].(map[string]any); ok {
		l.Headers = make(map[string]string, len(h))
		for k, v := range h {
			l.Headers[k] = str(v)
		}
	}
	return l, nil
}

// Account returns the state of a debrid account.
func (p *Plugin) Account(ctx context.Context, acct Account) (*AccountInfo, error) {
	if p.account == nil {
		return nil, p.internal("account() not implemented")
	}
	v, err := p.call(ctx, p.account, map[string]string(acct))
	if err != nil {
		return nil, err
	}
	m, ok := exportMap(v)
	if !ok {
		return nil, p.internal("account returned %v, want an object", v)
	}
	info := &AccountInfo{Plan: str(m["plan"])}
	if b, ok := m["premium"].(bool); ok {
		info.Premium = b
	}
	info.Expires = when(m["expires"])
	if q, ok := m["quotas"].([]any); ok {
		for _, it := range q {
			if qm, ok := it.(map[string]any); ok {
				q := Quota{
					Label: str(qm["label"]), Used: num(qm["used"]),
					Limit: num(qm["limit"]), Unit: str(qm["unit"]),
					Reset: when(qm["reset"]),
				}
				if p := str(qm["period"]); quotaPeriods[p] {
					q.Period = p
				}
				info.Quotas = append(info.Quotas, q)
			}
		}
	}
	return info, nil
}

// when reads a time given by a plugin: an ISO 8601 string or Unix seconds;
// nil when absent or unreadable.
func when(v any) *time.Time {
	switch e := v.(type) {
	case string:
		if t, err := time.Parse(time.RFC3339, e); err == nil {
			return &t
		}
	case int64, float64:
		if s := num(e); s > 0 {
			t := time.Unix(int64(s), 0)
			return &t
		}
	}
	return nil
}

func exportMap(v goja.Value) (map[string]any, bool) {
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return nil, false
	}
	m, ok := v.Export().(map[string]any)
	return m, ok
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return strings.TrimSpace(fmt.Sprint(v))
}

func num(v any) float64 {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case int:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

// Torrent states, as a plugin reports them (torrentInfo).
const (
	TorrentMetadata    = "metadata"    // the service gets the metadata of a magnet link
	TorrentSelect      = "select"      // waiting for the choice of the files
	TorrentQueued      = "queued"      // waiting for a slot at the service
	TorrentDownloading = "downloading" // the service downloads (or packs) the files
	TorrentDone        = "done"        // the links are ready
	TorrentError       = "error"       // refused, dead, virus...
)

var torrentStates = map[string]bool{TorrentMetadata: true, TorrentSelect: true, TorrentQueued: true,
	TorrentDownloading: true, TorrentDone: true, TorrentError: true}

// TorrentFile is a file of a torrent at a debrid service.
type TorrentFile struct {
	ID       string `json:"id"`
	Path     string `json:"path"`
	Size     int64  `json:"size"`
	Selected bool   `json:"selected,omitempty"`
}

// Torrent is the state of a torrent at a debrid service.
type Torrent struct {
	Status   string        `json:"status"`
	Message  string        `json:"message,omitempty"` // why, for an error
	Name     string        `json:"name,omitempty"`
	Size     int64         `json:"size,omitempty"`
	Progress float64       `json:"progress"` // 0 to 100
	Speed    int64         `json:"speed,omitempty"`
	Seeders  int           `json:"seeders,omitempty"`
	Files    []TorrentFile `json:"files,omitempty"`
	// Links are the files to download once done: links to unrestrict with
	// the same account.
	Links []Link `json:"links,omitempty"`
}

// HasTorrents reports whether the plugin takes torrents (torrentAdd and
// torrentInfo).
func (p *Plugin) HasTorrents() bool {
	return p.torrentAdd != nil && p.torrentInfo != nil
}

// CanSelect reports whether the service lets choose the files of a torrent
// (torrentSelect). Otherwise it downloads them all, and the choice is made
// among the links once done.
func (p *Plugin) CanSelect() bool { return p.torrentSelect != nil }

// TorrentAdd gives a magnet link to the service and returns the id of the
// torrent there.
func (p *Plugin) TorrentAdd(ctx context.Context, magnet string, acct Account) (string, error) {
	if !p.HasTorrents() {
		return "", &Error{Plugin: p.ID, Kind: ErrUnsupported, Msg: "torrents not supported"}
	}
	v, err := p.call(ctx, p.torrentAdd, magnet, map[string]string(acct))
	if err != nil {
		return "", err
	}
	id := ""
	if v != nil && !goja.IsUndefined(v) && !goja.IsNull(v) {
		id = str(v.Export())
	}
	if id == "" {
		return "", p.internal("torrentAdd returned no id")
	}
	return id, nil
}

// TorrentInfo returns the state of a torrent at the service.
func (p *Plugin) TorrentInfo(ctx context.Context, id string, acct Account) (*Torrent, error) {
	if !p.HasTorrents() {
		return nil, &Error{Plugin: p.ID, Kind: ErrUnsupported, Msg: "torrents not supported"}
	}
	v, err := p.call(ctx, p.torrentInfo, id, map[string]string(acct))
	if err != nil {
		return nil, err
	}
	m, ok := exportMap(v)
	if !ok {
		return nil, p.internal("torrentInfo returned %v, want an object", v)
	}
	t := &Torrent{Status: str(m["status"]), Message: str(m["message"]), Name: str(m["name"]),
		Size: int64(num(m["size"])), Progress: min(max(num(m["progress"]), 0), 100),
		Speed: int64(num(m["speed"])), Seeders: int(num(m["seeders"]))}
	if !torrentStates[t.Status] {
		return nil, p.internal("torrentInfo returned an unknown status %q", t.Status)
	}
	if t.Status == TorrentSelect && !p.CanSelect() {
		return nil, p.internal("torrentInfo returned select without torrentSelect")
	}
	if l, ok := m["files"].([]any); ok {
		for _, it := range l {
			if f, ok := it.(map[string]any); ok {
				t.Files = append(t.Files, TorrentFile{ID: str(f["id"]), Path: str(f["path"]),
					Size: int64(num(f["size"])), Selected: f["selected"] == true})
			}
		}
	}
	if l, ok := m["links"].([]any); ok {
		for _, it := range l {
			f, ok := it.(map[string]any)
			if !ok {
				continue
			}
			link := Link{URL: str(f["url"]), Name: str(f["name"]), Size: int64(num(f["size"])), Path: str(f["path"])}
			u, err := url.Parse(link.URL)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				return nil, p.internal("torrentInfo returned an invalid link %q", link.URL)
			}
			t.Links = append(t.Links, link)
		}
	}
	if t.Status == TorrentDone && len(t.Links) == 0 {
		return nil, p.internal("torrentInfo: done without links")
	}
	return t, nil
}

// TorrentSelect chooses the files of a torrent to download (ids of Files).
func (p *Plugin) TorrentSelect(ctx context.Context, id string, files []string, acct Account) error {
	if !p.HasTorrents() || !p.CanSelect() {
		return &Error{Plugin: p.ID, Kind: ErrUnsupported, Msg: "torrents not supported"}
	}
	_, err := p.call(ctx, p.torrentSelect, id, files, map[string]string(acct))
	return err
}

// TorrentDelete removes a torrent from the service, when the plugin can.
func (p *Plugin) TorrentDelete(ctx context.Context, id string, acct Account) error {
	if p.torrentDelete == nil {
		return nil
	}
	_, err := p.call(ctx, p.torrentDelete, id, map[string]string(acct))
	return err
}

// HasCleanup reports whether the plugin can remove what the service keeps.
func (p *Plugin) HasCleanup() bool { return p.cleanup != nil }

// Cleanup removes what the service keeps for the account (history of the
// links, torrents), the torrents of keep aside. It returns how many items
// went.
func (p *Plugin) Cleanup(ctx context.Context, acct Account, keep []string) (int, error) {
	if p.cleanup == nil {
		return 0, &Error{Plugin: p.ID, Kind: ErrUnsupported, Msg: "cleanup not supported"}
	}
	if keep == nil {
		keep = []string{}
	}
	v, err := p.call(ctx, p.cleanup, map[string]string(acct), map[string]any{"torrents": keep})
	if err != nil {
		return 0, err
	}
	if v == nil || goja.IsUndefined(v) || goja.IsNull(v) {
		return 0, nil
	}
	return int(num(v.Export())), nil
}
