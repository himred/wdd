package dest

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// KindWebDAV is a WebDAV server: Nextcloud, ownCloud, a NAS, Apache...
// WebDAV cannot write in the middle of a file: a plain server takes the
// file in one PUT, started again after a cut. Nextcloud takes it in chunks
// (its chunked upload), which resumes.
const KindWebDAV = "webdav"

// WebDAVConfig is the JSON config of a WebDAV destination.
type WebDAVConfig struct {
	// URL is the root of the account, e.g.
	// https://cloud.example.com/remote.php/dav/files/alice/
	URL  string `json:"url"`
	User string `json:"user"`
	// Password is a secret: sealed in the database, never sent to the pages
	Password string `json:"password,omitempty"`
	// Dir is a directory under URL, "" for URL itself
	Dir string `json:"dir,omitempty"`
	// TLSFingerprint pins a certificate the system does not trust
	// (self-signed NAS): SHA-256 of the certificate, hex.
	TLSFingerprint string `json:"tls_fingerprint,omitempty"`
}

// ErrWebDAVURL: the URL is not an http(s) URL.
var ErrWebDAVURL = errors.New("webdav: url must start with https:// or http://")

// CertError: the server certificate is not trusted; Fingerprint is the one
// to confirm.
type CertError struct {
	Fingerprint string
	Err         error
}

func (e *CertError) Error() string { return "webdav: untrusted certificate " + e.Fingerprint }

// Clean gives the config as stored.
func (c WebDAVConfig) Clean() WebDAVConfig {
	c.URL = strings.TrimSpace(c.URL)
	if c.URL != "" && !strings.HasSuffix(c.URL, "/") {
		c.URL += "/"
	}
	if r := rel(c.Dir); r != "." {
		c.Dir = r
	} else {
		c.Dir = ""
	}
	c.TLSFingerprint = strings.ToLower(strings.ReplaceAll(strings.TrimSpace(c.TLSFingerprint), ":", ""))
	return c
}

func (c *WebDAVConfig) check() error {
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return ErrWebDAVURL
	}
	if c.User == "" {
		return errors.New("webdav: user missing")
	}
	return nil
}

// Public is the config without its password, for the pages.
func (c WebDAVConfig) Public() WebDAVConfig {
	c.Password = ""
	return c
}

// WebDAV writes in a directory of a WebDAV server.
type WebDAV struct {
	cfg  WebDAVConfig
	base *url.URL // URL + Dir, ends with /
	// uploads is the chunked upload root of Nextcloud, nil elsewhere
	uploads *url.URL
	client  *http.Client
}

var ncFiles = regexp.MustCompile(`^(.*/remote\.php/dav/)files/([^/]+)/`)

// ChunkSize is the size of the chunks sent to Nextcloud.
var ChunkSize int64 = 64 << 20

func newWebDAV(c WebDAVConfig) (*WebDAV, error) {
	c = c.Clean()
	if err := c.check(); err != nil {
		return nil, err
	}
	base, _ := url.Parse(c.URL)
	if c.Dir != "" {
		base = base.JoinPath(strings.Split(c.Dir, "/")...)
		base.Path += "/"
	}
	w := &WebDAV{cfg: c, base: base, client: webdavClient(c.TLSFingerprint)}
	root, _ := url.Parse(c.URL)
	if m := ncFiles.FindStringSubmatch(root.Path); m != nil {
		u := *root
		u.Path, u.RawPath = m[1]+"uploads/"+m[2]+"/", ""
		w.uploads = &u
	}
	return w, nil
}

func webdavClient(pin string) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = (&net.Dialer{Timeout: 20 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	tr.TLSHandshakeTimeout = 20 * time.Second
	if pin != "" {
		tr.TLSClientConfig = &tls.Config{
			// the certificate is checked below, against the pinned one
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
				if len(raw) > 0 && certFingerprint(raw[0]) == pin {
					return nil
				}
				fp := ""
				if len(raw) > 0 {
					fp = certFingerprint(raw[0])
				}
				return &CertError{Fingerprint: fp}
			},
		}
	}
	return &http.Client{
		Transport: tr,
		// a redirect would send the password elsewhere
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func certFingerprint(der []byte) string {
	h := sha256.Sum256(der)
	return hex.EncodeToString(h[:])
}

// Place is where the files go.
func (w *WebDAV) Place() string { return strings.TrimSuffix(w.base.String(), "/") }

// at is the URL of name, relative to the directory.
func (w *WebDAV) at(name string) *url.URL {
	r := rel(name)
	if r == "." {
		u := *w.base
		return &u
	}
	return w.base.JoinPath(strings.Split(r, "/")...)
}

// statusError is an answer of the server that is not a success.
type statusError struct {
	method string
	code   int
	status string
}

func (e *statusError) Error() string { return fmt.Sprintf("webdav %s: %s", e.method, e.status) }

func (e *statusError) Is(target error) bool {
	switch target {
	case fs.ErrNotExist:
		return e.code == http.StatusNotFound
	case fs.ErrExist:
		return e.code == http.StatusPreconditionFailed
	case fs.ErrPermission:
		return e.code == http.StatusForbidden
	}
	return false
}

// do sends a request; the body of the answer is read and closed.
func (w *WebDAV) do(ctx context.Context, method string, u *url.URL, hdr map[string]string, body io.Reader, ok ...int) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(w.cfg.User, w.cfg.Password)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	resp, err := w.client.Do(req)
	if err != nil {
		return nil, wrapTLS(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	for _, c := range ok {
		if resp.StatusCode == c {
			return b, nil
		}
	}
	return nil, &statusError{method: strings.ToLower(method), code: resp.StatusCode, status: resp.Status}
}

// wrapTLS gives a certificate the system refuses as a CertError.
func wrapTLS(err error) error {
	var ce *CertError
	if errors.As(err, &ce) {
		return ce
	}
	var ue x509.UnknownAuthorityError
	var he x509.HostnameError
	var ie x509.CertificateInvalidError
	var cv *tls.CertificateVerificationError
	switch {
	case errors.As(err, &cv) && len(cv.UnverifiedCertificates) > 0:
		return &CertError{Fingerprint: certFingerprint(cv.UnverifiedCertificates[0].Raw), Err: err}
	case errors.As(err, &ue) && ue.Cert != nil:
		return &CertError{Fingerprint: certFingerprint(ue.Cert.Raw), Err: err}
	case errors.As(err, &he) && he.Certificate != nil:
		return &CertError{Fingerprint: certFingerprint(he.Certificate.Raw), Err: err}
	case errors.As(err, &ie) && ie.Cert != nil:
		return &CertError{Fingerprint: certFingerprint(ie.Cert.Raw), Err: err}
	}
	return fmt.Errorf("webdav connect: %w", err)
}

/* -- PROPFIND ---------------------------------------------------------------- */

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>
<d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getlastmodified/><d:quota-available-bytes/><d:quota-used-bytes/></d:prop></d:propfind>`

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string        `xml:"href"`
	Propstat []davPropstat `xml:"propstat"`
}

type davPropstat struct {
	Status string `xml:"status"`
	Prop   struct {
		Collection *struct{} `xml:"resourcetype>collection"`
		Length     string    `xml:"getcontentlength"`
		Modified   string    `xml:"getlastmodified"`
		Available  string    `xml:"quota-available-bytes"`
		Used       string    `xml:"quota-used-bytes"`
	} `xml:"prop"`
}

// davEntry is one answer of a PROPFIND.
type davEntry struct {
	path            string // unescaped path of the href
	dir             bool
	size, mtime     int64
	available, used int64 // -1: unknown
}

func (w *WebDAV) propfind(ctx context.Context, u *url.URL, depth string) ([]davEntry, error) {
	b, err := w.do(ctx, "PROPFIND", u, map[string]string{"Depth": depth, "Content-Type": "application/xml"},
		strings.NewReader(propfindBody), http.StatusMultiStatus)
	if err != nil {
		return nil, err
	}
	var ms davMultistatus
	if err := xml.Unmarshal(b, &ms); err != nil {
		return nil, fmt.Errorf("webdav propfind: %w", err)
	}
	out := make([]davEntry, 0, len(ms.Responses))
	for _, r := range ms.Responses {
		e := davEntry{available: -1, used: -1}
		hu, err := url.Parse(strings.TrimSpace(r.Href))
		if err != nil {
			continue
		}
		e.path = hu.Path
		for _, ps := range r.Propstat {
			if !strings.Contains(ps.Status, " 200") {
				continue
			}
			p := ps.Prop
			if p.Collection != nil {
				e.dir = true
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(p.Length), 10, 64); err == nil {
				e.size = n
			}
			if t, err := http.ParseTime(strings.TrimSpace(p.Modified)); err == nil {
				e.mtime = t.Unix()
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(p.Available), 10, 64); err == nil {
				e.available = n
			}
			if n, err := strconv.ParseInt(strings.TrimSpace(p.Used), 10, 64); err == nil {
				e.used = n
			}
		}
		out = append(out, e)
	}
	return out, nil
}

func samePath(a, b string) bool { return strings.TrimSuffix(a, "/") == strings.TrimSuffix(b, "/") }

/* -- Browser, Stater, Tree --------------------------------------------------- */

// mkdirAll creates u and its parents under the root of the account.
func (w *WebDAV) mkdirAll(ctx context.Context, u *url.URL) error {
	root, _ := url.Parse(w.cfg.URL)
	rest := strings.TrimPrefix(strings.TrimSuffix(u.Path, "/"), strings.TrimSuffix(root.Path, "/"))
	cur := root
	for _, seg := range strings.Split(strings.Trim(rest, "/"), "/") {
		if seg == "" {
			continue
		}
		cur = cur.JoinPath(seg)
		cur.Path += "/"
		// 405: already there
		if _, err := w.do(ctx, "MKCOL", cur, nil, nil, http.StatusCreated, http.StatusMethodNotAllowed); err != nil {
			return fmt.Errorf("webdav mkdir %s: %w", seg, err)
		}
	}
	return nil
}

func (w *WebDAV) Status(ctx context.Context) Status {
	if err := w.mkdirAll(ctx, w.base); err != nil {
		return Status{Error: err.Error()}
	}
	es, err := w.propfind(ctx, w.base, "0")
	if err != nil {
		return Status{Error: err.Error()}
	}
	st := Status{Online: true}
	if len(es) > 0 && es[0].available >= 0 {
		st.Free = es[0].available
		if es[0].used >= 0 {
			st.Total = es[0].available + es[0].used
		}
	}
	return st
}

func (w *WebDAV) Stat(ctx context.Context, name string) (Entry, error) {
	es, err := w.propfind(ctx, w.at(name), "0")
	if err != nil {
		return Entry{}, err
	}
	if len(es) == 0 {
		return Entry{}, fs.ErrNotExist
	}
	e := es[0]
	return Entry{Name: path.Base(rel(name)), Size: e.size, Dir: e.dir, Mtime: e.mtime}, nil
}

func (w *WebDAV) List(ctx context.Context, dir string) ([]Entry, error) {
	u := w.at(dir)
	if !strings.HasSuffix(u.Path, "/") {
		u.Path += "/"
	}
	es, err := w.propfind(ctx, u, "1")
	if err != nil {
		return nil, err
	}
	out := []Entry{}
	for _, e := range es {
		if samePath(e.path, u.Path) {
			continue
		}
		out = append(out, Entry{Name: path.Base(strings.TrimSuffix(e.path, "/")), Size: e.size, Dir: e.dir, Mtime: e.mtime})
	}
	return out, nil
}

func (w *WebDAV) Remove(ctx context.Context, name string) error {
	if rel(name) == "." {
		return ErrRoot
	}
	_, err := w.do(ctx, "DELETE", w.at(name), nil, nil, http.StatusNoContent, http.StatusOK)
	return err
}

// move renames from to to: with overwrite unset, a taken name answers
// fs.ErrExist.
func (w *WebDAV) move(ctx context.Context, from, to *url.URL, overwrite bool) error {
	ow := "F"
	if overwrite {
		ow = "T"
	}
	_, err := w.do(ctx, "MOVE", from, map[string]string{"Destination": to.String(), "Overwrite": ow}, nil,
		http.StatusCreated, http.StatusNoContent)
	return err
}

func (w *WebDAV) OpenTree(ctx context.Context) (Tree, error) {
	if err := w.mkdirAll(ctx, w.base); err != nil {
		return nil, err
	}
	return &webdavTree{w: w, ctx: ctx}, nil
}

type webdavTree struct {
	w   *WebDAV
	ctx context.Context
}

func (t *webdavTree) List(dir string) ([]Entry, error) { return t.w.List(t.ctx, dir) }

func (t *webdavTree) Remove(name string) error { return t.w.Remove(t.ctx, name) }

func (t *webdavTree) Move(from, to string) error {
	if rel(from) == "." || rel(to) == "." {
		return ErrRoot
	}
	return t.w.move(t.ctx, t.w.at(from), t.w.at(to), false)
}

func (t *webdavTree) MkdirAll(dir string) error {
	u := t.w.at(dir)
	u.Path += "/"
	return t.w.mkdirAll(t.ctx, u)
}

func (t *webdavTree) Close() error { return nil }

/* -- Uploads ------------------------------------------------------------------- */

// put streams one PUT: the data written goes to the request body.
type put struct {
	pw   *io.PipeWriter
	done chan error
}

// startPut sends a PUT whose body is fed by the returned put; n is the
// length when known, -1 otherwise.
func (w *WebDAV) startPut(ctx context.Context, u *url.URL, n int64) *put {
	pr, pw := io.Pipe()
	p := &put{pw: pw, done: make(chan error, 1)}
	go func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), pr)
		if err != nil {
			pr.CloseWithError(err)
			p.done <- err
			return
		}
		req.ContentLength = n
		req.SetBasicAuth(w.cfg.User, w.cfg.Password)
		req.Header.Set("Content-Type", "application/octet-stream")
		resp, err := w.client.Do(req)
		if err != nil {
			err = wrapTLS(err)
			pr.CloseWithError(err)
			p.done <- err
			return
		}
		io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusOK {
			err = &statusError{method: "put", code: resp.StatusCode, status: resp.Status}
			pr.CloseWithError(err)
			p.done <- err
			return
		}
		pr.Close()
		p.done <- nil
	}()
	return p
}

// end closes the body and waits for the answer of the server.
func (p *put) end() error {
	p.pw.Close()
	return <-p.done
}

// cancel stops the request.
func (p *put) cancel() {
	p.pw.CloseWithError(errors.New("upload canceled"))
	<-p.done
}

func (w *WebDAV) Begin(ctx context.Context, name, tmp string) (Upload, error) {
	if err := w.mkdirAll(ctx, w.base); err != nil {
		return nil, err
	}
	u := &webdavUpload{w: w, ctx: ctx, name: rel(name), part: w.at(tmp), size: -1}
	if w.uploads == nil {
		return u, nil
	}
	// Nextcloud: the chunks of the file wait in an upload folder, named
	// after the temporary file; those complete are kept for a resume
	u.chunks = w.uploads.JoinPath(path.Base(rel(tmp)))
	u.chunks.Path += "/"
	es, err := w.propfind(ctx, u.chunks, "1")
	if errors.Is(err, fs.ErrNotExist) {
		if _, err := w.do(ctx, "MKCOL", u.chunks, nil, nil, http.StatusCreated); err != nil {
			return nil, fmt.Errorf("webdav upload folder: %w", err)
		}
		return u, nil
	}
	if err != nil {
		return nil, err
	}
	have := map[int]int64{}
	for _, e := range es {
		if samePath(e.path, u.chunks.Path) || e.dir {
			continue
		}
		if n, err := strconv.Atoi(path.Base(e.path)); err == nil {
			have[n] = e.size
		}
	}
	for n := 1; have[n] == ChunkSize; n++ {
		u.offset += ChunkSize
		delete(have, n)
	}
	// the chunks after a gap or cut short are sent again
	for n := range have {
		w.do(ctx, "DELETE", u.chunks.JoinPath(chunkName(n)), nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	}
	u.written = u.offset
	return u, nil
}

func chunkName(n int) string { return fmt.Sprintf("%06d", n) }

type webdavUpload struct {
	w    *WebDAV
	ctx  context.Context
	name string
	part *url.URL
	// chunks is the Nextcloud upload folder, nil for a plain PUT
	chunks  *url.URL
	offset  int64
	written int64
	size    int64 // -1: unknown
	cur     *put
	curEnd  int64 // where the current request ends (chunk), -1: open
}

func (u *webdavUpload) Offset() int64 { return u.offset }

func (u *webdavUpload) SetSize(n int64) { u.size = n }

// WriteAt takes the data in order: WebDAV streams, it cannot go back.
func (u *webdavUpload) WriteAt(p []byte, off int64) (int, error) {
	if off != u.written {
		return 0, fmt.Errorf("webdav: write at %d, expected %d", off, u.written)
	}
	n := 0
	for len(p) > 0 {
		if u.cur == nil {
			u.open()
		}
		b := p
		if u.curEnd >= 0 && int64(len(b)) > u.curEnd-u.written {
			b = b[:u.curEnd-u.written]
		}
		k, err := u.cur.pw.Write(b)
		n += k
		u.written += int64(k)
		p = p[k:]
		if err != nil {
			u.cur.cancel()
			u.cur = nil
			return n, err
		}
		if u.curEnd >= 0 && u.written == u.curEnd {
			err := u.cur.end()
			u.cur = nil
			if err != nil {
				return n, err
			}
		}
	}
	return n, nil
}

// open starts the request that takes the data from u.written.
func (u *webdavUpload) open() {
	if u.chunks == nil {
		n := int64(-1)
		if u.size >= 0 {
			n = u.size - u.written
		}
		u.cur, u.curEnd = u.w.startPut(u.ctx, u.part, n), -1
		return
	}
	idx := int(u.written/ChunkSize) + 1
	u.curEnd = u.written + ChunkSize
	n := ChunkSize
	if u.size >= 0 && u.size < u.curEnd {
		u.curEnd, n = u.size, u.size-u.written
	}
	if u.size < 0 {
		// unknown size: the chunk is cut at ChunkSize, its length unknown
		n = -1
	}
	u.cur = u.w.startPut(u.ctx, u.chunks.JoinPath(chunkName(idx)), n)
}

func (u *webdavUpload) Truncate(size int64) error {
	if size != 0 {
		return errors.New("webdav: cannot truncate")
	}
	if u.cur != nil {
		u.cur.cancel()
		u.cur = nil
	}
	if u.chunks != nil && u.written > 0 {
		u.w.do(u.ctx, "DELETE", u.chunks, nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
		if _, err := u.w.do(u.ctx, "MKCOL", u.chunks, nil, nil, http.StatusCreated); err != nil {
			return err
		}
	}
	u.offset, u.written = 0, 0
	return nil
}

func (u *webdavUpload) Finish(ctx context.Context, overwrite bool) (string, error) {
	if u.cur != nil {
		err := u.cur.end()
		u.cur = nil
		if err != nil {
			return "", err
		}
	}
	w := u.w
	if u.chunks != nil {
		if u.written == 0 {
			// an empty file: no chunk to assemble
			p := w.startPut(ctx, u.part, 0)
			if err := p.end(); err != nil {
				return "", err
			}
		} else if err := w.move(ctx, u.chunks.JoinPath(".file"), u.part, true); err != nil {
			return "", fmt.Errorf("webdav assemble: %w", err)
		}
		w.do(ctx, "DELETE", u.chunks, nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	} else if u.written == 0 {
		p := w.startPut(ctx, u.part, 0)
		if err := p.end(); err != nil {
			return "", err
		}
	}
	if overwrite {
		final := w.at(u.name)
		if e, err := w.Stat(ctx, u.name); err == nil && e.Dir {
			return "", fmt.Errorf("webdav: %s is a directory", u.name)
		}
		if err := w.move(ctx, u.part, final, true); err != nil {
			return "", err
		}
		return w.Place() + "/" + u.name, nil
	}
	for _, n := range candidates(u.name, 100) {
		err := w.move(ctx, u.part, w.at(n), false)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return w.Place() + "/" + n, nil
	}
	return "", fmt.Errorf("webdav: no free name for %s", u.name)
}

func (u *webdavUpload) Abort() error {
	if u.cur != nil {
		u.cur.cancel()
		u.cur = nil
	}
	return nil
}

func (u *webdavUpload) Remove() error {
	u.Abort()
	// the job may be canceled already: a context of its own
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if u.chunks != nil {
		u.w.do(ctx, "DELETE", u.chunks, nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	}
	_, err := u.w.do(ctx, "DELETE", u.part, nil, nil, http.StatusNoContent, http.StatusOK, http.StatusNotFound)
	return err
}

// WebDAVCheck logs in with c and makes sure its directory takes files: it is
// created if missing, then a test file is written and removed. A
// certificate the system does not trust answers a CertError.
func WebDAVCheck(ctx context.Context, c WebDAVConfig) error {
	w, err := newWebDAV(c)
	if err != nil {
		return err
	}
	if err := w.mkdirAll(ctx, w.base); err != nil {
		return err
	}
	test := w.at(".wdd-test-" + strconv.FormatInt(time.Now().UnixNano(), 36))
	p := w.startPut(ctx, test, 3)
	p.pw.Write([]byte("wdd"))
	if err := p.end(); err != nil {
		return fmt.Errorf("webdav: cannot write in %s: %w", w.Place(), err)
	}
	if _, err := w.do(ctx, "DELETE", test, nil, nil, http.StatusNoContent, http.StatusOK); err != nil {
		return fmt.Errorf("webdav: cannot delete in %s: %w", w.Place(), err)
	}
	return nil
}
